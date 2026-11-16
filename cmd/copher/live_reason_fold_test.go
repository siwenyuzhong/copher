package main

import (
	"strings"
	"testing"
)

// liveThoughts lists the thinking blocks of the in-flight trail in the order the
// screen numbered them.
func liveThoughts(m *fullModel) []lineRange {
	var out []lineRange
	for _, r := range m.ranges {
		if r.isReason && r.idx == liveReasonIdx {
			out = append(out, r)
		}
	}
	return out
}

// spanRows is how much of the frame one block holds: an expanded thought takes
// its rows, a folded one takes a header and a stub.
func spanRows(r lineRange) int { return r.end - r.start + 1 }

// TestFoldingOneLiveThoughtFoldsOnlyThatOne is the difference between a turn
// running and a turn remembered: every thought of the trail used to share one
// flag, so a click that folded the thought under the pointer folded every
// thought of the turn.
func TestFoldingOneLiveThoughtFoldsOnlyThatOne(t *testing.T) {
	m := memoTestModel()
	m.busy = true
	m.liveDefault = true
	m.liveTrail = []turnSeg{
		{kind: "reason", text: "第一段思考\n它的第二行\n它的第三行"},
		{kind: "text", text: "半成的回答"},
		{kind: "reason", text: "第二段思考\n它的第二行\n它的第三行"},
	}
	m.render()

	first := liveThoughts(m)
	if len(first) != 2 {
		t.Fatalf("the trail drew %d thinking blocks, want two", len(first))
	}
	for i, r := range first {
		if r.reason != i {
			t.Fatalf("thought %d was numbered %d", i, r.reason)
		}
		if spanRows(r) < 3 {
			t.Fatalf("thought %d drew %d rows while streaming, want its own rows", i, spanRows(r))
		}
	}

	m.clickAtLine(first[0].start)
	if m.liveOpens[0] {
		t.Fatal("the click left the first thought open")
	}
	if _, touched := m.liveOpens[1]; touched {
		t.Fatal("folding the first thought recorded a choice for the second")
	}

	after := liveThoughts(m)
	if len(after) != 2 {
		t.Fatalf("after the fold the trail drew %d thinking blocks", len(after))
	}
	if got := linesBetween(m.plainLines, after[0]); !strings.Contains(got, "点击展开") {
		t.Fatalf("the clicked thought did not fold:\n%s", got)
	}
	if spanRows(after[1]) < 3 {
		t.Fatalf("the thought nobody clicked drew %d rows, want it still open:\n%s",
			spanRows(after[1]), linesBetween(m.plainLines, after[1]))
	}

	// And the other way: opening it again touches only it.
	m.clickAtLine(after[0].start)
	if !m.liveOpens[0] {
		t.Fatal("the second click did not open the first thought again")
	}
	m.clickAtLine(liveThoughts(m)[1].start)
	if !m.liveOpens[0] || m.liveOpens[1] {
		t.Fatalf("clicking the second thought moved the first too: %v", m.liveOpens)
	}
}

// TestBlankLiveThoughtTakesNoOrdinal keeps the numbering the click aims by in
// step with what is drawn: a segment that renders no header cannot own a number.
func TestBlankLiveThoughtTakesNoOrdinal(t *testing.T) {
	m := memoTestModel()
	m.busy = true
	m.liveDefault = true
	m.liveTrail = []turnSeg{
		{kind: "reason", text: "第一段思考\n它的第二行"},
		{kind: "reason", text: "   "},
		{kind: "reason", text: "第三段思考\n它的第二行"},
	}
	m.render()

	thoughts := liveThoughts(m)
	if len(thoughts) != 2 {
		t.Fatalf("an empty thought drew itself: %d blocks, want two", len(thoughts))
	}
	for i, r := range thoughts {
		if r.reason != i {
			t.Fatalf("thought %d was numbered %d, want the blank one skipped", i, r.reason)
		}
	}
}

// TestCtrlOFoldsEveryLiveThought: the keystroke is the one control that means
// the whole transcript, and it overrules the per-block choices a click left.
func TestCtrlOFoldsEveryLiveThought(t *testing.T) {
	m := memoTestModel()
	m.busy = true
	m.liveDefault = true
	m.liveTrail = []turnSeg{
		{kind: "reason", text: "第一段思考\n它的第二行\n它的第三行"},
		{kind: "text", text: "半成的回答"},
		{kind: "reason", text: "第二段思考\n它的第二行\n它的第三行"},
	}
	m.render()
	m.clickAtLine(liveThoughts(m)[0].start)

	m.toggleReasoning()
	if len(m.liveOpens) != 0 {
		t.Fatalf("ctrl+O left per-thought choices behind: %v", m.liveOpens)
	}
	for i, r := range liveThoughts(m) {
		if got := linesBetween(m.plainLines, r); !strings.Contains(got, "点击折叠") {
			t.Fatalf("ctrl+O to expand left thought %d folded:\n%s", i, got)
		}
	}
	m.toggleReasoning()
	for i, r := range liveThoughts(m) {
		if got := linesBetween(m.plainLines, r); !strings.Contains(got, "点击展开") {
			t.Fatalf("ctrl+O to fold left thought %d open:\n%s", i, got)
		}
	}
}

// TestLiveFoldChoicesSurviveTheTurn is the handover: the trail's thoughts become
// history blocks in the same order, so what the pointer folded stays folded and
// what it never landed on falls back to the transcript-wide setting.
func TestLiveFoldChoicesSurviveTheTurn(t *testing.T) {
	blocks := trailBlocks([]turnSeg{
		{kind: "reason", text: "第一段思考"},
		{kind: "text", text: "回答"},
		{kind: "reason", text: "第二段思考"},
		{kind: "reason", text: "第三段思考"},
	}, false, 0, 120)
	// The first thought the pointer opened against a folded default, the second it
	// folded; the third never reached the screen because the last flush added the
	// step, so it takes the default rather than a stale number.
	applyTrailOpens(blocks, map[int]bool{0: true, 1: false}, false)

	want := map[int]bool{0: true, 1: false, 2: false}
	n := 0
	for _, b := range blocks {
		if !b.isReason {
			continue
		}
		if b.open != want[n] {
			t.Fatalf("thought %d handed over as open=%v, want %v", n, b.open, want[n])
		}
		n++
	}
	if n != 3 {
		t.Fatalf("the turn finished with %d thinking blocks", n)
	}
}

func linesBetween(lines []string, r lineRange) string {
	lo, hi := max(0, r.start), min(len(lines)-1, r.end)
	return strings.Join(lines[lo:hi+1], "\n")
}
