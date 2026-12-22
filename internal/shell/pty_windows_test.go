//go:build windows

package shell

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The first version of the ConPTY terminal handed cmd.Wait an os.Process built
// by hand around the pid. On Windows such a Process is not valid: Wait panics
// inside the goroutine that watches the child, and a panic there takes the whole
// server down — which is what opening a terminal in the desktop app did. These
// tests run the two paths that panicked, waiting and killing, on a real child.

func TestTerminalWaitsForAChildWithoutPanicking(t *testing.T) {
	m := NewTerminals()
	term, err := m.Spawn(context.Background(), SpawnOptions{Scope: "s1", Command: "cmd /c echo hello-pty"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Remove(term.ID) })
	if term.Pid() == 0 {
		t.Fatal("the terminal has no process id")
	}
	if err := term.Wait(context.Background(), 8*time.Second); err != nil {
		t.Fatal(err)
	}
	if term.State() != StateExited {
		t.Fatalf("state = %s", term.State())
	}
	if snap := term.Snapshot(1 << 10); !strings.Contains(snap, "hello-pty") {
		t.Fatalf("snapshot = %q", snap)
	}
}

func TestTerminalKillIsSafeBeforeAndAfterExit(t *testing.T) {
	m := NewTerminals()
	term, err := m.Spawn(context.Background(), SpawnOptions{Scope: "s1", Command: "cmd"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Remove(term.ID) })
	term.Kill()
	if term.State() != StateExited {
		t.Fatalf("state = %s", term.State())
	}
	// A second kill arrives when a tab is closed after the program already left;
	// it must not close a handle twice or terminate through one already closed.
	term.Kill()
	if err := term.Send("echo still here\n"); err != ErrGone {
		t.Fatalf("send after kill = %v, want ErrGone", err)
	}
}
