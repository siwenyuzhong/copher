package codemode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"

	"copher/internal/sandbox"
)

// A script runs out of a directory of its own, and the run needs three streams.
// Both of those are on whichever side of the boundary the script is on, which is
// why they are reached through the helpers here rather than through os directly: a
// host path is not a container path, and the difference surfaces as a wrong answer
// rather than as an error.

// scratchDir is the directory the three generated files land in.
func scratchDir(ctx context.Context, box sandbox.Box) (string, error) {
	if box == nil {
		dir, err := os.MkdirTemp("", "copher-codemode-")
		if err != nil {
			return "", err
		}
		// The source and whatever the script writes belong to this run only, so
		// nobody else on a shared machine can read a half-written file out of it.
		// mktemp already made it private; this is the part that survives a umask
		// somebody set somewhere else.
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
		return dir, nil
	}
	// Inside a machine the same promise is the image's: mktemp -d is mode 700, and
	// the directory is on the container's own /tmp, which no other session shares.
	return box.TempDir(ctx)
}

// removeDir deletes the scratch again. A container's /tmp dies with the machine,
// but a run is not the machine, and a model that executes a hundred times in one
// session would leave a hundred script directories behind.
func removeDir(ctx context.Context, box sandbox.Box, dir string) error {
	if box == nil {
		return os.RemoveAll(dir)
	}
	return box.RemoveAll(ctx, dir)
}

// scratchJoin names a file inside the scratch directory in the dialect of the side
// that is going to open it.
func scratchJoin(box sandbox.Box, dir, name string) string {
	if box == nil {
		return filepath.Join(dir, name)
	}
	// A machine's paths are POSIX even when the harness that reaches into it is
	// not, and filepath spells its separator after the host running it.
	return path.Join(dir, name)
}

// writeFile puts one generated file where the script will find it.
func writeFile(ctx context.Context, box sandbox.Box, p string, data []byte, mode os.FileMode) error {
	if box == nil {
		return os.WriteFile(p, data, mode)
	}
	return box.WriteFile(ctx, p, data, mode)
}

// interpreter is the node that will run the script, found on whichever side the
// script runs. A configured path is taken at face value here and looked up by name
// in there, because a host path has no meaning on the far side of the boundary.
func interpreter(ctx context.Context, cfg Config) (string, error) {
	if cfg.Box == nil {
		if cfg.Node != "" {
			return cfg.Node, nil
		}
		found, ok := Available()
		if !ok {
			return "", errors.New("codemode: node is not installed, so this tool is unavailable")
		}
		return found, nil
	}
	name := cfg.Node
	if name == "" {
		name = "node"
	}
	if p, ok := cfg.Box.LookPath(ctx, name); ok {
		return p, nil
	}
	// The image is what has to change, and saying so is the difference between a
	// model that writes a different script and a person who wonders why nothing is
	// installed on the machine they can see.
	return "", fmt.Errorf("codemode: node is not in the container image, so this tool is unavailable")
}

// machineEnv is what a script inside a machine is told. It is the same allowlist
// every other command in there gets, plus the two promises a host run makes: that it
// is Code Mode, and that NODE_OPTIONS says nothing — an inherited NODE_OPTIONS with a
// --require in it would be loaded by the shim before the model's code ran.
//
// Nothing here is copied from this process's environment on purpose: what `docker
// exec` inherits when it is given no -e is the *container's*, and the point of the
// boundary is that the host's PATH and provider keys stop at it.
func machineEnv(scope string) []string {
	return append(sandbox.CommandEnv(scope), "CODEMODE=1", "NODE_OPTIONS=")
}

// startProcess launches the interpreter and hands back its process and the three
// streams, on either side of the boundary.
//
// The descriptors are made here rather than taken from exec.Cmd's pipe helpers
// because a process reached through a machine has to be given plain file
// descriptors: a stream of any other kind would make the harness the thing that
// keeps the pipe open, and the reader would never be told the program had
// finished.
func startProcess(ctx context.Context, cfg Config, node string, args []string, dir string) (*process, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return nil, err
	}

	// Either side ends with the same object: a started command whose streams are
	// descriptors the caller holds. The container path produces the docker client
	// that carries them, and nothing below this function knows which it got.
	box := cfg.Box
	var cmd *exec.Cmd
	if box == nil {
		cmd = exec.CommandContext(ctx, node, args...)
		cmd.Dir = dir
		cmd.Env = childEnv()
		cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
		err = cmd.Start()
	} else {
		cmd, err = box.Start(ctx, node, args, sandbox.ProcOptions{
			Dir: dir,
			Env: machineEnv(cfg.Scope),
			// The deadline is asked for in there as well as here. The cancellation on
			// this side does reach the script now — KillPeer follows the client
			// across the boundary — but it gets there by asking the daemon for a
			// second exec, and a daemon that is slow or already gone turns that into
			// a no-op. `timeout` inside the image is the layer that needs nobody's
			// cooperation.
			Timeout: cfg.Timeout,
			Stdin:   inR,
			Stdout:  outW,
			Stderr:  errW,
		})
	}
	if err != nil {
		closeAll(inR, inW, outR, outW, errR, errW)
		return nil, err
	}
	// The ends the process owns are closed here as soon as it has them. Keeping a
	// copy open on this side would mean the writer never finishes and the reader
	// never sees the end of the output.
	closeAll(inR, outW, errW)
	return &process{cmd: cmd, stdin: inW, stdout: outR, stderr: errR}, nil
}

// process is a script's process together with the streams the harness speaks on.
type process struct {
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	stderr *os.File
}

// wait reaps the process and releases the last of the descriptors. The readers are
// done before this is called: on the host the wait would otherwise close the pipes
// and lose the final console line, and in a machine it would close the client while
// the bytes it was carrying were still unread.
func (p *process) wait() error {
	err := p.cmd.Wait()
	closeAll(p.stdin, p.stdout, p.stderr)
	return err
}

func closeAll(fs ...*os.File) {
	for _, f := range fs {
		if f != nil {
			_ = f.Close()
		}
	}
}
