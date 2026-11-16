//go:build unix

package shell

import "testing"

// A terminal that goes away takes its claim with it: a conversation that ends must not
// leave a keyboard nobody can hold.
//
// This one needs a real terminal to remove, so it lives with the pty tests: on the
// platforms without one, `NewTerminals` has nothing to hand back and the claim it would
// have cleared never existed.
func TestDriveGoesWithTheTerminal(t *testing.T) {
	m := NewTerminals()
	term := spawnShell(t, m, "s1")
	m.TakeDrive(term.ID, DrivePage)
	m.Remove(term.ID)
	if got := m.Drive(term.ID); got != "" {
		t.Fatalf("a removed terminal is still driven: %q", got)
	}

	term = spawnShell(t, m, "s1")
	m.TakeDrive(term.ID, DrivePage)
	if n := m.RemoveScope("s1"); n != 1 {
		t.Fatalf("removed %d", n)
	}
	if got := m.Drive(term.ID); got != "" {
		t.Fatalf("the scope's removal left the claim: %q", got)
	}

	term = spawnShell(t, m, "s2")
	m.TakeDrive(term.ID, DrivePage)
	m.RemoveAll()
	if got := m.Drive(term.ID); got != "" {
		t.Fatalf("RemoveAll left the claim: %q", got)
	}
}
