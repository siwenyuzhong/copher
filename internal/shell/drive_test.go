package shell

import "testing"

// One driver per keyboard, and a hand-back that cannot be performed by accident: the
// token is what tells the two pages that both call themselves "the person" apart.
func TestDriveIsOneHolderAtATime(t *testing.T) {
	m := NewTerminals()
	if got := m.Drive("tr1"); got != "" {
		t.Fatalf("a terminal nobody drove is held by %q", got)
	}

	agent := m.TakeDrive("tr1", DriveAgent)
	if agent == 0 {
		t.Fatal("the first claim was refused")
	}
	if got := m.Drive("tr1"); got != DriveAgent {
		t.Fatalf("drive = %q, want the agent", got)
	}
	if again := m.TakeDrive("tr1", DriveAgent); again == 0 {
		t.Fatal("a driver cannot renew its own claim, so every send would refuse itself")
	}
	if ok := m.TakeDrive("tr1", DrivePage); ok != 0 {
		t.Fatal("a cooperative claim took a held keyboard")
	}

	// The person's path does take it, and says who lost it.
	before, page := m.SeizeDrive("tr1", DrivePage)
	if before != DriveAgent {
		t.Fatalf("seize reported the previous holder as %q", before)
	}
	if got := m.Drive("tr1"); got != DrivePage {
		t.Fatalf("drive = %q after a seizure, want the page", got)
	}

	// A release with a token that no longer holds — the agent's, or the first page's
	// socket closing late — leaves the current claim alone. Two tabs both believe they
	// are "the person", and only the one holding the keyboard may hand it back.
	if m.Release("tr1", agent) {
		t.Fatal("a displaced holder released a keyboard it no longer had")
	}
	if got := m.Drive("tr1"); got != DrivePage {
		t.Fatalf("a stale release cleared the claim: drive = %q", got)
	}
	if !m.Release("tr1", page) {
		t.Fatal("the holder's own release was refused")
	}
	if got := m.Drive("tr1"); got != "" {
		t.Fatalf("drive = %q after the release", got)
	}
	// Releasing twice is not a failure and not a claim on somebody else's turn.
	if m.Release("tr1", page) {
		t.Fatal("a spent token released something")
	}

	// A keyboard a claim was refused for is not held by anybody: the zero token claims
	// nothing and releases nothing.
	m.TakeDrive("tr2", DriveAgent)
	if m.Release("tr2", 0) {
		t.Fatal("the zero token handed back a keyboard")
	}
	if got := m.Drive("tr2"); got != DriveAgent {
		t.Fatalf("drive = %q, want the agent still", got)
	}
}
