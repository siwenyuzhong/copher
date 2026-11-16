package shell

// Two writers on one pseudo-terminal is the failure this file exists for.
//
// A person who types into a terminal the agent is driving produces output the agent did
// not cause, and the agent's next read takes that in as if it had. Nothing about the
// byte stream says whose keystroke made which line, so the conclusion the model draws
// afterwards is wrong in a way nobody can see.
//
// The rule is one driver at a time and a handover both sides are told about: a page that
// takes a terminal stops the conversation's turn and holds the keyboard until it hands it
// back or its socket goes away, and the agent's sends refuse while that holds.

// Who may hold a terminal's keyboard.
const (
	// DriveAgent is the conversation that opened the terminal, reaching it through the
	// tool and therefore through the permission engine.
	DriveAgent = "agent"
	// DrivePage is a person typing into the terminal page. Their keystrokes bypass the
	// engine, which is exactly why taking them is an explicit act.
	DrivePage = "page"
)

// claim is one holding of one keyboard. The number is what makes releasing it safe: a
// socket that is closed later than the one which took the terminal must not hand back a
// keyboard somebody else picked up in the meantime, and "the page" does not tell those
// two apart.
type claim struct {
	by string
	n  int
}

// TakeDrive hands the keyboard to `by` if nobody else holds it, and returns the token to
// release with. A holder renews its own claim and gets a fresh token, which is what a
// driver that keeps typing needs.
func (m *Terminals) TakeDrive(id, by string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.driven = m.claimsLocked()
	if c, ok := m.driven[id]; ok && c.by != by {
		return 0
	}
	m.claimSeq++
	n := m.claimSeq
	m.driven[id] = claim{by: by, n: n}
	return n
}

// SeizeDrive hands the keyboard to `by` whatever it was holding before, and returns both
// who had it and the token that gives it up.
//
// This is the person's path, not the agent's. A page can take a terminal because the
// human owns the machine and the session, and the cost is paid by whoever was driving —
// which is why taking it also stops their turn, so the two sets of keystrokes cannot land
// in one screen and be read as one story.
func (m *Terminals) SeizeDrive(id, by string) (string, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.driven = m.claimsLocked()
	before := m.driven[id].by
	m.claimSeq++
	n := m.claimSeq
	m.driven[id] = claim{by: by, n: n}
	return before, n
}

// Drive names whoever holds the keyboard, empty when nobody claimed it.
func (m *Terminals) Drive(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.driven[id].by
}

// Release gives the keyboard back, and says whether this token was the one holding it.
// A zero token — the answer a claim that was refused returns — holds nothing and
// releases nothing.
func (m *Terminals) Release(id string, token int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if token == 0 || m.driven[id].n != token {
		return false
	}
	delete(m.driven, id)
	return true
}

// claimsLocked is the claim table, which is nil until the first terminal is driven. The
// caller holds m.mu.
func (m *Terminals) claimsLocked() map[string]claim {
	if m.driven == nil {
		m.driven = map[string]claim{}
	}
	return m.driven
}
