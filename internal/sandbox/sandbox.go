// Package sandbox runs the commands a model asks for inside a container instead
// of on the host.
//
// It is deliberately not a general-purpose container SDK. Copher needs four
// things from a sandbox: run a command with its output, keep a shell alive,
// attach a pseudo-terminal, and let Code Mode write a few files before it runs
// node. Everything else — image building, network policy, resource limits — is
// configuration handed to Docker.
//
// A sandbox that cannot be created is an error, never a quiet fallback to the
// host. The same rule the process sandbox follows applies here: a command that
// was supposed to be isolated must not run unisolated because a dependency was
// missing.
package sandbox

import (
	"context"
	"io"
	"os"
	"os/exec"
	"time"
)

// Options is the container policy. It is filled from config and never guessed
// here, so two copies of a default cannot drift.
type Options struct {
	Enabled bool
	// Image is the container image that holds the toolchains commands may use.
	Image string
	// Docker is the docker binary; empty means "docker" from PATH.
	Docker string
	// Network is passed to --network. "none" is the default and the only value
	// that keeps a model-written command from reaching the host or the internet.
	Network string
	// Memory, CPUs and PidsLimit become --memory, --cpus and --pids-limit.
	Memory    string
	CPUs      float64
	PidsLimit int
	// User is --user. Empty means the caller's uid:gid on unix, which keeps
	// files created in the bind-mounted workspace owned by the person running
	// copher rather than by root.
	User string
	// ReadOnly makes the container root filesystem read-only. /tmp and the
	// workspace stay writable; images that need to write elsewhere need this off.
	ReadOnly bool
	// Env is passed to the container as -e KEY=VALUE.
	Env []string
	// ExtraArgs are appended before the image name, for policies this struct
	// does not model (seccomp profiles, devices, additional mounts).
	ExtraArgs []string
}

// RunOptions is one command's place in the container.
type RunOptions struct {
	// Dir is the working directory inside the container. The workspace is
	// mounted at the same absolute path it has on the host, so a cwd obtained
	// from a file tool is directly usable here.
	Dir string
	// Env is passed as -e KEY=VALUE for this command only.
	Env []string
	// Interactive keeps stdin open, which a persistent shell needs.
	Interactive bool
	// TTY allocates a pseudo-terminal inside the container.
	TTY bool
	// Timeout, when positive, wraps the command in coreutils timeout so a
	// command that ignores the host's cancellation still dies inside the
	// container. Zero leaves the command unbounded.
	Timeout time.Duration
}

// ProcOptions configures a process whose streams the caller owns. Code Mode
// needs this: it speaks JSON-RPC over the process's stdin and stdout.
type ProcOptions struct {
	Dir string
	Env []string
	// Stdin, Stdout and Stderr are the caller's ends of streams already made. A
	// file descriptor is handed straight to the process, which is what both the
	// local and the container path want: nothing in between has to keep reading
	// for the writer to be able to finish.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Timeout, when positive, is enforced inside the machine as well as by the
	// caller's context, so a process that ignores the cancellation still dies.
	Timeout time.Duration
}

// Machine is one running container. It is what the shell, terminal, Code Mode
// and browser-terminal code talk to; none of them needs to know Docker exists.
type Machine interface {
	// ID is the container ID, useful in logs and error messages.
	ID() string
	// Workspace is the host directory mounted into the container at the same
	// absolute path. A command asked to stand somewhere else is a command that
	// would run outside the isolation, so callers refuse it.
	Workspace() string
	// Contains reports whether a host path is inside the mounted workspace, and so
	// is a directory the commands inside the container can actually reach. The
	// check is on the cleaned absolute path: a mounted tree whose own name reaches
	// into the mount is a directory the container sees, not a way out of it.
	Contains(path string) bool
	// Wrap turns a host argv into the argv that runs it in the container.
	Wrap(exe string, args []string, opt RunOptions) (string, []string)
	// Start runs a process whose streams the caller owns.
	Start(ctx context.Context, exe string, args []string, opt ProcOptions) (*exec.Cmd, error)
	// TempDir creates a directory inside the container.
	TempDir(ctx context.Context) (string, error)
	// WriteFile writes bytes inside the container.
	WriteFile(ctx context.Context, path string, data []byte, mode os.FileMode) error
	// RemoveAll deletes a path inside the container.
	RemoveAll(ctx context.Context, path string) error
	// LookPath resolves a program inside the container.
	LookPath(ctx context.Context, name string) (string, bool)
	// Close stops and removes the container.
	Close(ctx context.Context) error
}

// Box is the subset Code Mode needs. Machine satisfies it; tests can supply a
// local implementation without starting Docker.
type Box interface {
	TempDir(ctx context.Context) (string, error)
	WriteFile(ctx context.Context, path string, data []byte, mode os.FileMode) error
	RemoveAll(ctx context.Context, path string) error
	Start(ctx context.Context, exe string, args []string, opt ProcOptions) (*exec.Cmd, error)
	LookPath(ctx context.Context, name string) (string, bool)
}
