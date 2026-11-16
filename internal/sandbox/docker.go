package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Docker is one container created by Manager. It is the only type that knows
// the docker command line; everything above it speaks Machine.
type Docker struct {
	bin       string
	id        string
	workspace string
	// hasTimeout records that the image carries coreutils `timeout`, which is the
	// only way a deadline can be enforced on the far side of the boundary. Without
	// it a command that ignores the harness's cancellation outlives the request
	// that started it, and nothing says so but this field.
	hasTimeout bool
}

// ID returns the container ID.
func (d *Docker) ID() string { return d.id }

// Workspace is the host directory this container was created for.
func (d *Docker) Workspace() string { return d.workspace }

// Contains reports whether a host path is inside the mounted workspace.
func (d *Docker) Contains(p string) bool { return contains(d.workspace, p) }

// contains reports whether path lies at or below root, on cleaned absolute paths.
// Cleaning first is what makes a mounted directory whose own name reaches into the
// mount — /srv/app holding /srv/app/data — a directory inside rather than a way out.
func contains(root, path string) bool {
	if root == "" || path == "" {
		return false
	}
	mount, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	mount, p = filepath.Clean(mount), filepath.Clean(p)
	if p == mount {
		return true
	}
	return strings.HasPrefix(p, mount+string(filepath.Separator))
}

// Wrap turns a host argv into `docker exec ... <argv>`. The workspace is mounted
// at the same absolute path inside the container, so a path a file tool returned
// is usable unchanged; the container's -w is that same path.
func (d *Docker) Wrap(exe string, args []string, opt RunOptions) (string, []string) {
	argv := []string{"exec"}
	switch {
	case opt.TTY:
		// -it together: a terminal you cannot type into is a display, and every
		// caller that asks for one intends to send keys to it.
		argv = append(argv, "-it")
	case opt.Interactive:
		argv = append(argv, "-i")
	}
	if opt.Dir != "" {
		argv = append(argv, "-w", opt.Dir)
	}
	for _, kv := range opt.Env {
		argv = append(argv, "-e", kv)
	}
	// The kill marker is added here rather than in CommandEnv because it is not part
	// of the environment a command is *configured* to have: CommandEnv is the
	// allowlist, a promise about what a command may learn, and this is the harness's
	// own label on the process it started. See peer.go for why a label is needed at
	// all — killing the client below does not kill the command above.
	flag, marker := d.execMarker()
	argv = append(argv, flag, marker)
	argv = append(argv, d.id)
	argv = d.bounded(argv, opt.Timeout)
	argv = append(argv, exe)
	argv = append(argv, args...)
	return d.bin, argv
}

// bounded puts coreutils timeout in front of the command when the caller named a
// deadline and the image can supply the program. It kills the whole group it
// creates, so a command that ignores the harness still dies at its own deadline,
// asked for of the kernel rather than of the daemon: the cancellation on this side
// does follow the command across the boundary now (see peer.go), but it does that by
// requesting a second `docker exec`, and a request is not a guarantee.
//
// An image without it is not a command without a boundary. The harness still
// cancels the client, and the machine is torn down with the session, so what is
// lost is the guarantee and not the wall — and the manager logged that when it
// looked, rather than leaving it to be discovered here.
func (d *Docker) bounded(argv []string, timeout time.Duration) []string {
	if timeout <= 0 || !d.hasTimeout {
		return argv
	}
	secs := int(timeout / time.Second)
	if secs < 1 {
		secs = 1
	}
	return append(argv, "timeout", "-k", "5s", strconv.Itoa(secs))
}

// Start runs a command whose streams the caller owns. It always requests -i so
// Code Mode can speak JSON-RPC over stdin; a caller with no stdin still gets an
// open pipe that closes when it closes its end.
func (d *Docker) Start(ctx context.Context, exe string, args []string, opt ProcOptions) (*exec.Cmd, error) {
	argv := []string{"exec", "-i"}
	if opt.Dir != "" {
		argv = append(argv, "-w", opt.Dir)
	}
	for _, kv := range opt.Env {
		argv = append(argv, "-e", kv)
	}
	// Same marker as Wrap, for the same reason: the context cancellation below kills
	// this client and would otherwise leave the script running in there.
	flag, marker := d.execMarker()
	argv = append(argv, flag, marker)
	argv = append(argv, d.id)
	argv = d.bounded(argv, opt.Timeout)
	argv = append(argv, exe)
	argv = append(argv, args...)

	cmd := exec.CommandContext(ctx, d.bin, argv...)
	// The client that carries the streams is a host process, so it gets the host's
	// environment: that is where DOCKER_HOST and the socket it authenticated to
	// live. What the program inside is given is opt.Env and nothing else, which is
	// the difference between handing a command a pipe and handing it a session.
	cmd.Env = os.Environ()
	// The default cancellation signals this client and nothing else. Asked here, it
	// kills the command on the far side first and then the client that was carrying
	// it, so a script that timed out or was interrupted does not go on running — and
	// burning the container's CPU and its pids-limit — after the harness has already
	// reported it as stopped.
	cmd.Cancel = func() error {
		KillPeer(cmd)
		return cmd.Process.Kill()
	}
	cmd.Stdin = opt.Stdin
	cmd.Stdout = opt.Stdout
	cmd.Stderr = opt.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("container start %s: %w", exe, err)
	}
	return cmd, nil
}

// TempDir creates a directory inside the container.
func (d *Docker) TempDir(ctx context.Context) (string, error) {
	out, err := d.output(ctx, "mktemp", "-d", "/tmp/copher-XXXXXX")
	if err != nil {
		return "", err
	}
	dir := strings.TrimSpace(out)
	if dir == "" {
		return "", fmt.Errorf("container mktemp returned no path")
	}
	return dir, nil
}

// WriteFile writes bytes inside the container. The path is passed as an
// argument rather than interpolated into a shell word, so a name with spaces or
// quotes is not a second command.
func (d *Docker) WriteFile(ctx context.Context, path string, data []byte, mode os.FileMode) error {
	argv := []string{"exec", "-i", d.id, "sh", "-c",
		`mkdir -p "$(dirname "$1")" && cat > "$1" && chmod "$2" "$1"`, "sh",
		path, fmt.Sprintf("%04o", mode.Perm())}
	cmd := exec.CommandContext(ctx, d.bin, argv...)
	cmd.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("container write %s: %w: %s", path, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// RemoveAll deletes a path inside the container.
func (d *Docker) RemoveAll(ctx context.Context, path string) error {
	if path == "" || path == "/" {
		return fmt.Errorf("refusing to remove %q inside the container", path)
	}
	_, err := d.output(ctx, "rm", "-rf", "--", path)
	return err
}

// LookPath resolves a program inside the container, not on the host.
func (d *Docker) LookPath(ctx context.Context, name string) (string, bool) {
	out, err := d.output(ctx, "sh", "-c", `command -v "$1"`, "sh", name)
	if err != nil {
		return "", false
	}
	path := strings.TrimSpace(out)
	return path, path != ""
}

// output runs one docker exec and returns its stdout.
func (d *Docker) output(ctx context.Context, argv ...string) (string, error) {
	full := append([]string{"exec", d.id}, argv...)
	cmd := exec.CommandContext(ctx, d.bin, full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("container exec %s: %w: %s",
			strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// Close stops and removes the container. A container that has already gone is
// not an error: --rm makes that the normal case.
func (d *Docker) Close(ctx context.Context) error {
	stop := exec.CommandContext(ctx, d.bin, "stop", "-t", "2", d.id)
	_ = stop.Run()
	rm := exec.CommandContext(ctx, d.bin, "rm", "-f", d.id)
	if err := rm.Run(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("container remove %s: %w", d.id, err)
	}
	return nil
}
