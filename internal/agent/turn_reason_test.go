package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// A turn that was forced to end and a turn that ended both leave a message behind. The
// outer loop cannot tell them apart from a transcript, and it needs to: a forced ending
// means the ask was too big, so the next one comes back smaller. These tests read the
// durable event that carries the difference.

func finishedReason(t *testing.T, h *harness, sid string) string {
	t.Helper()
	evs, err := h.st.Events(context.Background(), sid, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, ev := range evs {
		if ev.Type != core.EvTurnFinished {
			continue
		}
		data, _ := ev.Data.(map[string]any)
		got, _ = data["reason"].(string)
	}
	return got
}

func runReasonTurn(t *testing.T, prompt string, ceiling int) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	if ceiling > 0 {
		h.cfg.Limits.MaxToolCalls = ceiling
	}
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "reason", Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: prompt}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	return h, meta.ID
}

func TestTurnFinishedReasonIsCleanWhenTheModelStopsItself(t *testing.T) {
	h, sid := runReasonTurn(t, "随便说说", 0)
	if got := finishedReason(t, h, sid); got != core.TurnReasonClean {
		t.Fatalf("reason = %q, want %q: a turn with no tool calls was not forced by anything",
			got, core.TurnReasonClean)
	}
}

func TestTurnFinishedReasonNamesTheBoundThatForcedIt(t *testing.T) {
	// One call of allowance and a turn that makes one: the ceiling is what stopped it,
	// and the reason has to carry which ceiling, because "it ran out of tool calls" and
	// "it ran out of steps" ask the next round for different things.
	h, sid := runReasonTurn(t, `[[tool]] todo {"action":"list"}`, 1)
	got := finishedReason(t, h, sid)
	if !strings.HasPrefix(got, core.TurnReasonConcluded) {
		t.Fatalf("reason = %q, want it to begin %q", got, core.TurnReasonConcluded)
	}
	if !strings.Contains(got, "工具") {
		t.Fatalf("the reason must name the bound, not just say it ended: %q", got)
	}
}
