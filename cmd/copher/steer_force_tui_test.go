package main

import (
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"github.com/charmbracelet/x/ansi"
)

// A steer that has to be forced is the only wait in this interface with a
// deadline, so the frame says the deadline out loud — and says what it did when
// the deadline passed, which is the difference between the turn changing course
// and a tool dying for no reason the reader can see.

func TestWaitingSteerCountsDownToForcing(t *testing.T) {
	m, act, _ := steerFixture(t)
	m.app.Cfg.Limits.SteerForce = 30 * time.Second
	m.refreshPending()

	panel := ansi.Strip(m.pendingPanel())
	if !strings.Contains(panel, "后强制采纳") {
		t.Fatalf("the waiting area promised nothing about the wait:\n%s", panel)
	}
	// The heartbeat row is what a long call leaves on screen, and it is the row
	// a person is reading when the interjection goes in.
	tail := ansi.Strip(m.liveTailRow())
	if !strings.Contains(tail, "后强制采纳") {
		t.Fatalf("the turn's own row never counted the wait:\n%s", tail)
	}

	// Forcing off is a decision a person makes, and a countdown would promise an
	// interruption that never comes.
	m.app.Cfg.Limits.SteerForce = 0
	if got := ansi.Strip(m.pendingPanel()); strings.Contains(got, "强制") {
		t.Fatalf("a turn with forcing off counted down anyway:\n%s", got)
	}
	if got := ansi.Strip(m.liveTailRow()); strings.Contains(got, "强制") {
		t.Fatalf("the heartbeat row counted a forcing that cannot happen:\n%s", got)
	}

	// A record that never said when it arrived has no window to measure: the
	// alternative is inventing a start time and counting from it.
	m.app.Cfg.Limits.SteerForce = 30 * time.Second
	m.pendSteers = []core.Prompt{{ID: "old", Text: "早先的插话"}}
	if _, ok := m.steerForceCountdown(); ok {
		t.Fatal("a steer with no arrival time reported a window")
	}

	// Read at a boundary, and the wait is over: the row stops claiming it.
	m.pendSteers = act.Steers()
	left, ok := m.steerForceCountdown()
	if !ok {
		t.Fatalf("the steer nobody read has no countdown: %+v", m.pendSteers)
	}
	// The countdown is whole seconds inside the configured window, not the
	// nanoseconds a Duration counts in.
	if left < 1 || left > 30 {
		t.Fatalf("countdown = %d, want 1..30 seconds", left)
	}
	if got := act.TakeSteers(); len(got) != 1 {
		t.Fatalf("TakeSteers = %d, want the one steer", len(got))
	}
	m.refreshPending()
	if left, ok := m.steerForceCountdown(); ok {
		t.Fatalf("a steer the turn already read is still counted: %ds", left)
	}
}

// The forced adoption is durable news, and the transcript line is what carries it:
// it says the message was taken up and how long it had been sitting, which is what
// a person reading the answer afterwards needs in order to understand why the
// answer changed course.
func TestForcedSteerSaysWhatItCut(t *testing.T) {
	m := appModel(t)
	if err := m.ensureSession(); err != nil {
		t.Fatalf("ensureSession: %v", err)
	}

	m.Update(noticeMsg{text: "⟶ " + steerForcedNote(map[string]any{"waitedMS": float64(30000)}), sid: m.sid})
	got := ansi.Strip(strings.Join(blockBodies(m.messages), "\n"))
	if !strings.Contains(got, "插话已强制采纳（等了 30s）") {
		t.Fatalf("the forced adoption left no trace in the transcript:\n%q", got)
	}

	// A payload from before the wait was measured, or one that came without the
	// field at all, still says what happened rather than nothing.
	if s := steerForcedNote(nil); !strings.Contains(s, "插话已强制采纳") {
		t.Fatalf("an empty payload is not reported: %q", s)
	}
	if s := steerForcedNote(map[string]any{"sessionID": "ses_1"}); !strings.Contains(s, "插话已强制采纳") {
		t.Fatalf("a payload without a wait is not reported: %q", s)
	}
	// The number arrives as a JSON number after a reload and as an int64 inside
	// this process; both are the same sentence.
	if s := steerForcedNote(map[string]any{"waitedMS": int64(12500)}); s != "插话已强制采纳（等了 13s）" {
		t.Fatalf("an in-process payload reads %q", s)
	}
}
