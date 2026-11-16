//go:build !unix && !windows

package shell

import (
	"context"
	"errors"
	"time"
)

// ErrUnsupported means this platform has no pseudo-terminal implementation here.
// The tool reports it to the model instead of pretending the program is running.
var ErrUnsupported = errors.New("pseudo-terminals are not supported on this platform")

// Terminal keeps the same shape as the working implementation so every caller
// compiles here too.
type Terminal struct {
	ID    string
	Scope string
	// Host names the machine this terminal is a live connection to. See pty_unix.go.
	Host string
	// RemoteSession names the far-side tmux session. See pty_unix.go.
	RemoteSession string
}

// SpawnTerminal always fails: this platform has no implementation to run on.
func SpawnTerminal(ctx context.Context, scope, exe string, args []string, cwd string, cols, rows int, _ ...string) (*Terminal, error) {
	return nil, ErrUnsupported
}

// State reports what the program is doing.
func (t *Terminal) State() State { return StateExited }

// Pid is the program's process ID.
func (t *Terminal) Pid() int { return 0 }

// Send writes keystrokes.
func (t *Terminal) Send(text string) error { return ErrUnsupported }

// Resize changes the window the program sees.
func (t *Terminal) Resize(cols, rows int) error { return ErrUnsupported }

// Size is what the program believes its window is.
func (t *Terminal) Size() (cols, rows int) { return 80, 24 }

// Wait blocks until the program exits or timeout passes.
func (t *Terminal) Wait(ctx context.Context, timeout time.Duration) error { return ErrUnsupported }

// Snapshot renders what the program last printed.
func (t *Terminal) Snapshot(maxBytes int) string { return "" }

// End is the offset the next byte would be given; there is no stream to count.
func (t *Terminal) End() int64 { return 0 }

// Settle reports where the stream has got to; there is no stream to wait on.
func (t *Terminal) Settle(_ context.Context, from int64, _ time.Duration) int64 { return from }

// Read delivers raw pty bytes from cursor onward.
func (t *Terminal) Read(cursor int64, max int) (text string, next int64, dropped int64, state State) {
	return "", 0, 0, StateExited
}

// Kill terminates the program.
func (t *Terminal) Kill() {}
