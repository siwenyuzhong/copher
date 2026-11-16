//go:build unix

package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

// Terminal is a program attached to a real pseudo-terminal, for the ones that
// behave differently without one: they check isatty, colour their output, or read
// keystrokes instead of lines.
type Terminal struct {
	ID    string
	Scope string
	// Host names the machine this terminal is a live connection to, empty when it
	// is a program on this one. It is what tells a watcher — and the permission
	// engine, when a terminal from another conversation is being attached to — that
	// the keystrokes and the bytes on screen belong to a server.
	Host string
	// RemoteSession names the tmux session this connection is holding open on the far
	// machine, empty when the shell dies with the connection. It is on the terminal
	// rather than only derivable because a person killing a session wants to know which
	// of the two arrangements the machine is in.
	RemoteSession string

	cmd  *exec.Cmd
	ptmx *os.File

	mu      sync.Mutex
	r       ring
	cols    int
	rows    int
	state   State
	err     error
	exit    int
	ch      chan struct{}
	Started time.Time
}

// SpawnTerminal starts a program on a new pty. A zero size falls back to 80x24,
// which is what a program assumes when it cannot ask.
//
// extraEnv is appended to the inherited environment. It is for the one program that
// needs it — a connection to another machine whose key is protected by a passphrase,
// which is carried as an environment variable precisely so it never becomes an
// argument anybody can read off a process list.
func SpawnTerminal(ctx context.Context, scope, exe string, args []string, cwd string, cols, rows int, extraEnv ...string) (*Terminal, error) {
	if exe == "" {
		return nil, errors.New("a terminal needs a program to run")
	}
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	if _, err := exec.LookPath(exe); err != nil {
		return nil, fmt.Errorf("%w: %s", err, exe)
	}
	t := &Terminal{
		Scope:   scope,
		cols:    cols,
		rows:    rows,
		state:   StateIdle,
		ch:      make(chan struct{}),
		Started: time.Now().UTC(),
		r:       ring{max: 1 << 20},
	}
	cmd := exec.Command(exe, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = withTerm(WithUTF8Locale(append(os.Environ(), extraEnv...)))
	// No process group is set here on purpose: the pty already puts the program in a
	// session of its own, whose group ID is its process ID, so a group kill still
	// reaches everything it spawns. Asking for a group as well is refused, because a
	// child cannot be made a session leader and told to join another group in the
	// same breath.
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, err
	}
	t.cmd = cmd
	t.ptmx = ptmx
	// The pty inherits its size from whoever created it, which for a program with no
	// terminal of its own is nothing at all: a program that asks would then be told
	// it has zero columns and would lay its output out accordingly.
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}); err != nil {
		ptmx.Close()
		KillGroup(cmd)
		return nil, err
	}
	go t.pump(ptmx)
	go func() {
		err := cmd.Wait()
		code := 0
		if err != nil {
			code = -1
		}
		t.markExited(err, code)
	}()
	return t, nil
}

// ptyTerm is what the program on the other end is told it is talking to, and it
// matches the emulator the browser and desktop panels actually run (@xterm/xterm).
const ptyTerm = "xterm-256color"

// withTerm makes sure the program sees a color terminal. A server started by a
// GUI shell — a desktop sidecar, launchd — carries no TERM at all, and curses
// programs (clear, top, less) refuse to work on a perfectly real pty for want of
// that one variable. An inherited TERM is only replaced when it says nothing
// ("") or says "dumb".
func withTerm(env []string) []string {
	for i, kv := range env {
		if strings.HasPrefix(kv, "TERM=") {
			v := kv[len("TERM="):]
			if v == "" || v == "dumb" {
				env[i] = "TERM=" + ptyTerm
			}
			return env
		}
	}
	return append(env, "TERM="+ptyTerm)
}

func (t *Terminal) pump(f *os.File) {
	buf := make([]byte, 32<<10)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			t.mu.Lock()
			t.r.append(buf[:n])
			t.signalLocked()
			t.mu.Unlock()
		}
		if err != nil {
			f.Close()
			return
		}
	}
}

func (t *Terminal) markExited(err error, code int) {
	t.mu.Lock()
	if t.state != StateExited {
		t.err = err
		t.exit = code
		t.state = StateExited
		t.signalLocked()
	}
	t.mu.Unlock()
}

func (t *Terminal) signalLocked() {
	close(t.ch)
	t.ch = make(chan struct{})
}

// State reports what the program is doing.
func (t *Terminal) State() State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// Pid is the program's process ID.
func (t *Terminal) Pid() int {
	if t.cmd == nil || t.cmd.Process == nil {
		return 0
	}
	return t.cmd.Process.Pid
}

// Send writes keystrokes. An empty send is how a caller nudges a prompt, so "\\n"
// and "y\\n" are the usual forms.
func (t *Terminal) Send(text string) error {
	t.mu.Lock()
	exited := t.state == StateExited
	t.mu.Unlock()
	if exited {
		return ErrGone
	}
	_, err := t.ptmx.WriteString(text)
	return err
}

// Resize changes the window the program sees. A full-screen program redraws on its
// own because the pty reports the new size.
func (t *Terminal) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("bad terminal size %dx%d", cols, rows)
	}
	t.mu.Lock()
	t.cols, t.rows = cols, rows
	t.mu.Unlock()
	return pty.Setsize(t.ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

// Size is what the program currently believes its window is.
func (t *Terminal) Size() (cols, rows int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cols, t.rows
}

// Wait blocks until the program exits or timeout passes.
func (t *Terminal) Wait(ctx context.Context, timeout time.Duration) error {
	var timer *time.Timer
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
	}
	for {
		t.mu.Lock()
		state := t.state
		ch := t.ch
		t.mu.Unlock()
		if state == StateExited {
			return nil
		}
		var due <-chan time.Time
		if timer != nil {
			due = timer.C
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-due:
			return nil
		}
	}
}

// Settle waits for the program to draw past an offset the caller names, and reports where
// the stream has got to.
//
// Sending a keystroke is not the same act as its echo. The far side has to read it, decide,
// and write back, and the answer arrives here one pump later, so a range taken at the
// moment of sending is usually empty — and a trail row or a chat card that points at no
// bytes is worse than one that waited the short while it takes to find out. The wait ends
// as soon as anything arrives, which for a shell echoing a line is a few milliseconds, and
// ends at once for a program that has gone: a screen nobody is producing will not fill in.
func (t *Terminal) Settle(ctx context.Context, from int64, timeout time.Duration) int64 {
	var due <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		due = timer.C
	}
	for {
		t.mu.Lock()
		total, state, ch := t.r.total, t.state, t.ch
		t.mu.Unlock()
		if due == nil || state == StateExited || total > from {
			return total
		}
		select {
		case <-ch:
		case <-due:
			return t.End()
		case <-ctx.Done():
			return total
		}
	}
}

// Snapshot renders what the program has last printed.
//
// This is the tail of the pty's byte stream with escape sequences removed, not a
// redrawn screen: a full-screen program that repaints in place will come back with
// its cursor and clear sequences folded into text. Anything that needs a faithful
// screen has to be read from the program itself, which is why the raw bytes stay
// available through Read.
func (t *Terminal) Snapshot(maxBytes int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if maxBytes <= 0 {
		maxBytes = 8 << 10
	}
	start := t.r.total - int64(maxBytes)
	text, _, _ := t.r.read(start, maxBytes)
	// Only a window that begins partway through the stream can start in the middle
	// of a word, and only then is the first fragment worth dropping: eating the
	// first line of a short program's output would hide the line it answered with.
	if start > t.r.base {
		if i := strings.Index(text, "\n"); i >= 0 && i < len(text)-1 {
			text = text[i+1:]
		}
	}
	return strings.TrimRight(ansi.Strip(text), "\r\n")
}

// End is the offset the next byte the program writes will be given. It is absolute:
// a ring that has forgotten its beginning still counts from the first byte, so a pair
// of these taken around a command names the window that command's output occupies —
// which is what an audit row points at instead of copying it.
func (t *Terminal) End() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.r.total
}

// Read delivers the raw pty bytes from cursor onward, control sequences included.
func (t *Terminal) Read(cursor int64, max int) (text string, next int64, dropped int64, state State) {
	t.mu.Lock()
	defer t.mu.Unlock()
	text, next, dropped = t.r.read(cursor, max)
	state = t.state
	return
}

// Kill terminates the program and its process group.
func (t *Terminal) Kill() {
	if t.ptmx != nil {
		_ = t.ptmx.Close()
	}
	if t.cmd != nil {
		KillGroup(t.cmd)
	}
	t.mu.Lock()
	if t.state != StateExited {
		t.err = errors.New("killed")
		t.exit = -1
		t.state = StateExited
		t.signalLocked()
	}
	t.mu.Unlock()
}
