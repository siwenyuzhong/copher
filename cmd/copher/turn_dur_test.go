package main

import (
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"github.com/charmbracelet/x/ansi"
)

func textTurnSeg(s string) turnSeg { return turnSeg{kind: "text", text: s} }

// The finished turn's header carries the wall time, so the answer says how long
// it took right where it is read. The live trail passes zero: the ticking timer
// belongs to the footer while work runs, and the header takes the total once the
// trail settles.
func TestFinishedTurnHeaderCarriesElapsed(t *testing.T) {
	blocks := trailBlocks([]turnSeg{textTurnSeg("你好"), textTurnSeg("第二段")}, false, 12340*time.Millisecond, 80)
	if len(blocks) != 2 {
		t.Fatalf("want two text blocks, got %d", len(blocks))
	}
	if head := ansi.Strip(blocks[0].body); !strings.HasPrefix(head, "Copher ›  用时 12.3s") {
		t.Fatalf("header lost the elapsed label: %q", head)
	}
	if strings.Contains(ansi.Strip(blocks[1].body), "用时") {
		t.Fatalf("the label belongs to the turn, not every paragraph: %q", blocks[1].body)
	}
	if strings.Contains(ansi.Strip(trailBlocks([]turnSeg{textTurnSeg("hi")}, true, 0, 80)[0].body), "用时") {
		t.Fatal("the live trail must not invent a finished duration")
	}
	if l := turnDurLabel(50 * time.Millisecond); l != "" {
		t.Fatalf("a blink is not a duration worth a label: %q", l)
	}
	if l := turnDurLabel(500 * time.Millisecond); l != "用时 500ms" {
		t.Fatalf("sub-second turns should still speak: %q", l)
	}
}

// The persisted stamps are per model call, so a turn that ran several calls with
// tools between them must be reassembled as question → last answer: that is the
// number the footer showed while the work ran, and the reload should agree with
// what the user watched. The time keys the turn's first assistant message, the
// one that renders the header.
func TestTurnDurationsSpansWholeTurn(t *testing.T) {
	t0 := time.Now()
	msg := func(id, role string, created, done time.Time) *core.Message {
		return &core.Message{
			ID: id, Role: role, CreatedAt: created, CompletedAt: done,
			Parts: []*core.Part{{ID: "prt_" + id, Type: core.PartText, Text: "答 " + id}},
		}
	}
	msgs := []*core.Message{
		msg("u1", core.RoleUser, t0, time.Time{}),
		msg("a1", core.RoleAssistant, t0.Add(time.Second), t0.Add(3*time.Second)),
		msg("a2", core.RoleAssistant, t0.Add(4*time.Second), t0.Add(9*time.Second)),
		msg("u2", core.RoleUser, t0.Add(10*time.Second), time.Time{}),
		msg("a3", core.RoleAssistant, t0.Add(11*time.Second), t0.Add(12*time.Second)),
	}
	durs := turnDurations(msgs)
	if d := durs["a1"]; d != 9*time.Second {
		t.Fatalf("turn 1 should run to the last call's completion, got %v", d)
	}
	if _, ok := durs["a2"]; ok {
		t.Fatal("a mid-turn call must not carry its own label")
	}
	if d := durs["a3"]; d != 2*time.Second {
		t.Fatalf("turn 2: got %v", d)
	}
	// What the header actually draws for the keyed message on reload.
	blocks := blocksFromMessage(msgs[1], false, durs["a1"], 80, 0)
	if len(blocks) == 0 || !strings.Contains(ansi.Strip(blocks[0].body), "用时 9s") {
		t.Fatalf("the reload header lost the time: %+v", blocks)
	}
}
