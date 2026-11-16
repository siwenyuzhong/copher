package agent_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

// collect subscribes before the turn and records every event, so the gate is
// asserted on what the session actually emitted rather than on internal state.
type collect struct {
	mu  sync.Mutex
	evs []core.Event
}

func (c *collect) types() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.evs))
	for _, e := range c.evs {
		out = append(out, string(e.Type))
	}
	return out
}

func (c *collect) has(typ string) bool {
	for _, t := range c.types() {
		if t == typ {
			return true
		}
	}
	return false
}

func startCollect(a *session.Actor) *collect {
	c := &collect{}
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		return nil
	}
	go func() {
		for ev := range sub.C {
			c.mu.Lock()
			c.evs = append(c.evs, ev)
			c.mu.Unlock()
		}
	}()
	return c
}

func runPlanTurn(t *testing.T, approve bool) (*session.Actor, *collect) {
	t.Helper()
	h := newHarness(t)
	ctx := context.Background()
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		if req.Action != "plan" {
			return core.DecisionReject
		}
		if approve {
			return core.DecisionOnce
		}
		return core.DecisionReject
	})

	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "plan", Mode: core.ModePlan})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := startCollect(a)
	if c == nil {
		t.Fatal("subscribe")
	}

	if err := a.Prompt(ctx, core.Prompt{Text: "design a refactor"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("wait idle: %v", err)
	}
	return a, c
}

func TestPlanGateApproveContinuesTheTurn(t *testing.T) {
	a, c := runPlanTurn(t, true)

	if got := a.Meta().Mode; got != core.ModeDefault {
		t.Fatalf("mode after approval = %q, want default", got)
	}
	if got := a.Meta().Agent; got == config.AgentPlan {
		t.Fatal("the session stayed on the plan agent after approval")
	}
	if got := a.Meta().PlanReturn; got != "" {
		t.Fatalf("PlanReturn = %q, want cleared after the hand-back", got)
	}
	// Reading the plan and executing it are one turn, so the answer the user asked
	// for follows the plan instead of needing a second prompt.
	if msgs := a.Messages(); len(msgs) != 3 {
		t.Fatalf("messages = %d, want 3 (plan, then the continuation): %v", len(msgs), c.types())
	}
	if !c.has(core.EvPlanProposed) {
		t.Fatalf("no plan.proposed in %v", c.types())
	}
	if !c.has(core.EvPlanAccepted) {
		t.Fatalf("no plan.accepted in %v", c.types())
	}
}

func TestPlanGateRefuseStaysPlanning(t *testing.T) {
	a, c := runPlanTurn(t, false)

	if got := a.Meta().Mode; got != core.ModePlan {
		t.Fatalf("mode after refusal = %q, want the session to keep planning", got)
	}
	if msgs := a.Messages(); len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2: a refusal must not start executing", len(msgs))
	}
	if !c.has(core.EvPlanProposed) {
		t.Fatalf("no plan.proposed in %v", c.types())
	}
	if c.has(core.EvPlanAccepted) {
		t.Fatalf("plan.accepted appeared after a refusal: %v", c.types())
	}
}

// TestPlanGateSkipsIdleTurns makes sure the gate is not a per-turn tax: an answer
// that is not a plan is not asked about.
func TestPlanGateSkipsIdleTurns(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var mu sync.Mutex
	asked := 0
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		if req.Action == "plan" {
			mu.Lock()
			asked++
			mu.Unlock()
		}
		return core.DecisionReject
	})
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != 0 {
		t.Fatalf("the gate fired %d times on a default-mode turn", asked)
	}
	if got := a.Meta().Mode; got != core.ModeDefault {
		t.Fatalf("mode = %q, want untouched", got)
	}
}
