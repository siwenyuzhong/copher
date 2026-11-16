package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// The idle hint row advertises nothing: a permanent copy/select banner under
// every transcript was noise, and the drag/right-click/select affordances work
// without being named on screen. The row is not blank any more — it carries the
// workspace and the file tally (see TestHintRowCarriesWorkspaceAndTally) — but
// it stays quiet about keys until a key needs explaining.
func TestIdleHintRowIsQuiet(t *testing.T) {
	m := overlayModel(t)
	view := ansi.Strip(m.View())
	if strings.Contains(view, "拖拽选中复制") {
		t.Fatalf("the retired idle hint is still on screen:\n%s", view)
	}
}

// A busy turn shows its elapsed timer in the footer's ● working marker, not on
// the hint row: the footer is where the eye rests while work runs, and the
// marker there already says the same thing the counter belongs to.
func TestBusyTimerShowsInTheFooter(t *testing.T) {
	m := overlayModel(t)
	// The harness's temp-dir path is long; give the footer room so the width
	// truncation cannot drop the very piece this test is about.
	m.width = 200
	m.busy = true
	m.turnStart = time.Now().Add(-12 * time.Second)
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "● working 12s") {
		t.Fatalf("the footer does not carry the elapsed timer:\n%s", view)
	}
	if strings.Contains(view, "working…") {
		t.Fatalf("the old hint-row timer is still rendered:\n%s", view)
	}
	// The mid-turn keys still say what they can do.
	if !strings.Contains(view, "Esc 中断") {
		t.Fatalf("the hint row lost its interrupt affordance:\n%s", view)
	}
}
