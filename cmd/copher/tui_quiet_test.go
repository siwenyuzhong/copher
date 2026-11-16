package main

import (
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// Between steps the transcript used to sit frozen: the thought collapsed, every
// tool ✓, and the next model response seconds away. The heartbeat above the
// composer is chrome the eye has to leave the content to find — the page itself
// needs a moving row under the last block, but only while nothing else on it
// is already spinning.
func TestQuietTurnShowsASpinnerUnderTheLastBlock(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.messages = []tb{{body: "an answer"}}
	m.busy = true
	m.turnStart = time.Now().Add(-12 * time.Second)
	m.liveTrail = []turnSeg{
		{kind: "reason", text: "想了想", meta: "for 8s"},
		{kind: "tool", text: "✓ SHELL ls", state: core.StateDone},
	}
	m.spinIdx = 0
	m.render()

	rows := frameRows(strings.Join(m.plainLines, "\n"))
	at := findRows(rows, "等待模型响应")
	if len(at) != 1 {
		t.Fatalf("the quiet turn has no inline spinner:\n%s", strings.Join(rows, "\n"))
	}
	if at[0] != len(rows)-1 {
		t.Fatalf("the spinner is not under the last block: row %d of %d", at[0], len(rows))
	}
	if !strings.Contains(rows[at[0]], "12s") {
		t.Fatalf("the spinner does not say how long the turn has run: %q", rows[at[0]])
	}
	if !strings.Contains(rows[at[0]], spinFrames[0]) {
		t.Fatalf("the spinner is not on its first frame: %q", rows[at[0]])
	}

	// The tick turns it: a frozen braille would be the same lie as no row.
	m.update(tickMsg(time.Now()))
	rows = frameRows(strings.Join(m.plainLines, "\n"))
	if at := findRows(rows, "等待模型响应"); len(at) != 1 || !strings.Contains(rows[at[0]], spinFrames[1]) {
		t.Fatalf("the spinner did not advance with the tick:\n%s", strings.Join(rows, "\n"))
	}

	// A tool still running spins on its own row; a second spinner under it
	// would say the same thing twice.
	m.liveTrail[1].state = core.StateRunning
	m.render()
	if n := len(findRows(frameRows(strings.Join(m.plainLines, "\n")), "等待模型响应")); n != 0 {
		t.Fatal("a running tool already moves; the inline row duplicates it")
	}

	// A live thought spins in its header, newest segment wins.
	m.liveTrail = []turnSeg{{kind: "reason", text: "还在想"}}
	m.render()
	if n := len(findRows(frameRows(strings.Join(m.plainLines, "\n")), "等待模型响应")); n != 0 {
		t.Fatal("a live thought already spins in its header")
	}

	// A question owns the screen: the turn is waiting on the person, not the
	// model, and a spinner saying otherwise reads as a stall.
	m.liveTrail = nil
	m.pendingPerm = &core.PermissionRequest{}
	m.render()
	if n := len(findRows(frameRows(strings.Join(m.plainLines, "\n")), "等待模型响应")); n != 0 {
		t.Fatal("the spinner spun while a permission question waited for the user")
	}
	m.pendingPerm = nil

	// The turn ending takes the row with it.
	m.busy = false
	m.render()
	if n := len(findRows(frameRows(strings.Join(m.plainLines, "\n")), "等待模型响应")); n != 0 {
		t.Fatal("the spinner outlived the turn")
	}
}
