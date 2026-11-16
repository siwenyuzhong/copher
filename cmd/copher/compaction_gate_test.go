package main

import (
	"strings"
	"testing"

	"copher/internal/core"
)

// The fold the user should never have to ask for. Three separate mistakes made
// it need asking: the after-turn pass judged the gauge against 100% while the
// runtime had folded at window-minus-buffer long before, it read the *previous*
// turn's number because the usage landed after the decision, and it overruled a
// configuration that said not to fold on its own.

func TestFoldLineIsTheRuntimesOwn(t *testing.T) {
	a := gaugeApp(t, 100000)
	m := gaugeModel(a, core.Usage{})
	// 100000 - 16000, the buffer compaction.buffer defaults to.
	if got := m.foldLine(); got != 84000 {
		t.Fatalf("foldLine = %d, want 84000", got)
	}
	// A window too small for the usual reserve still cannot be squeezed past
	// half: the same clamp the engine applies, or the page would ask for a fold
	// the runtime would never have run.
	small := gaugeApp(t, 20000)
	if got := (gaugeModel(small, core.Usage{})).foldLine(); got != 10000 {
		t.Fatalf("foldLine on a 20k window = %d, want the half-window clamp 10000", got)
	}
}

func TestFoldIsDecidedOnTheWindowNotOnTheRoundNumber(t *testing.T) {
	a := gaugeApp(t, 100000)
	// 90% of the window: the engine stopped taking questions as they were three
	// steps ago, and this is where a fold pays for itself.
	if !gaugeModel(a, core.Usage{ContextTokens: 90000}).shouldFoldAfterTurn() {
		t.Fatal("a 90k-of-100k window refused to fold: the gate is still reading 100%")
	}
	if gaugeModel(a, core.Usage{ContextTokens: 50000}).shouldFoldAfterTurn() {
		t.Fatal("half a window folded itself")
	}
	// A lifetime spend that reads over 100% says nothing about this window.
	if gaugeModel(a, core.Usage{Input: 400000, ContextTokens: 1000}).shouldFoldAfterTurn() {
		t.Fatal("the cumulative total decided the fold, not the window")
	}
	// compaction.auto off means the person folds. A gauge is not consent.
	manual := gaugeModel(a, core.Usage{ContextTokens: 99000})
	manual.app.Cfg.Compaction.Auto = false
	if manual.shouldFoldAfterTurn() {
		t.Fatal("folded against compaction.auto=false")
	}
	// Something is already folding; a second attempt would be a second summariser
	// spending the window it is trying to open.
	busy := gaugeModel(a, core.Usage{ContextTokens: 99000})
	busy.compacting = true
	if busy.shouldFoldAfterTurn() {
		t.Fatal("started a fold while one was running")
	}
	// The same occupancy already tried is the one that must not be retried: a
	// session with nothing older to fold stays put instead of folding per frame.
	tried := gaugeModel(a, core.Usage{ContextTokens: 90000})
	tried.autoCompactAt = 90000
	if tried.shouldFoldAfterTurn() {
		t.Fatal("re-tried a fold at an occupancy it had already tried")
	}
}

// The turn's own reading is what the decision needs. m.usage was written at the
// end of this branch, after the fold had already been judged, so every turn
// decided on its predecessor's gauge — a fold one turn late, which is exactly
// the wait the user then fills by typing something.
func TestTurnEndFoldsOnThisTurnsReading(t *testing.T) {
	a := gaugeApp(t, 100000)
	m := gaugeModel(a, core.Usage{ContextTokens: 1200})
	// An actor this sid cannot reach: the attempt is recorded before the session
	// is looked up, so what it records is the reading it judged.
	m.sid = "sess_gone"
	m.Update(turnDoneMsg{usage: core.Usage{ContextTokens: 90000}, sid: m.sid})
	if m.usage.ContextTokens != 90000 {
		t.Fatalf("the gauge still reads %d after the turn reported 90000", m.usage.ContextTokens)
	}
	if m.autoCompactAt != 90000 {
		t.Fatalf("the fold was judged at %d — the turn's own reading is applied after the decision",
			m.autoCompactAt)
	}
}

// The idle hint has to say the same thing the runtime does. A footer that calls
// 96% "room left" teaches the reader to blame the wrong thing when the next
// question waits.
func TestIdleHintNagsWhereTheRuntimeFolds(t *testing.T) {
	a := gaugeApp(t, 100000)
	nag := gaugeModel(a, core.Usage{ContextTokens: 90000})
	if got := stripANSI(nag.liveHints()); !strings.Contains(got, "ctx 已用 90%") {
		t.Fatalf("an idle composer at 90%% shows %q, want the /compact nudge", got)
	}
	quiet := gaugeModel(a, core.Usage{ContextTokens: 20000})
	if got := stripANSI(quiet.liveHints()); strings.Contains(got, "ctx 已用") {
		t.Fatalf("a quarter-full window nagged: %q", got)
	}
	// A turn still running owns the row; the nudge is for the idle composer.
	running := gaugeModel(a, core.Usage{ContextTokens: 90000})
	running.busy = true
	if got := stripANSI(running.liveHints()); strings.Contains(got, "ctx 已用") {
		t.Fatalf("a running turn showed the idle nudge: %q", got)
	}
}
