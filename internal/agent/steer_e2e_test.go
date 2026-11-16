package agent_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/tool"
)

// slowGlob is the built-in glob replaced by a call that stays running long
// enough for a steer to arrive while the turn is mid-flight.
type slowGlob struct{ started chan struct{} }

func (slowGlob) Name() string        { return "glob" }
func (slowGlob) Description() string { return "test stand-in" }
func (slowGlob) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"}}}`)
}
func (slowGlob) Mutating() bool                                      { return false }
func (slowGlob) Authorize(json.RawMessage) (string, []string, error) { return "read", nil, nil }
func (g slowGlob) Execute(ctx context.Context, _ *tool.Env, _ json.RawMessage) (tool.Result, error) {
	select {
	case g.started <- struct{}{}:
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	}
	select {
	case <-time.After(600 * time.Millisecond):
		return tool.Result{Output: "slow glob finished"}, nil
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	}
}

func countTurns(t *testing.T, a *session.Actor) *int32 {
	t.Helper()
	var turns int32
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("could not subscribe")
	}
	go func() {
		for ev := range sub.C {
			if ev.Type == core.EvTurnStarted {
				atomic.AddInt32(&turns, 1)
			}
		}
	}()
	t.Cleanup(func() { a.Unsubscribe(sub) })
	return &turns
}

func hasUserMessage(msgs []*core.Message, text string) bool {
	for _, m := range msgs {
		if m.Role == core.RoleUser && m.Text() == text {
			return true
		}
	}
	return false
}

// A steer handed to a running turn is read inside that turn: one turn starts, and
// the message lands as a user message the same answer then covers.
func TestSteerIsReadInsideTheRunningTurn(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{}, 1)
	h.eng.Tools().Add(slowGlob{started: started})

	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns := countTurns(t, a)

	if err := a.Prompt(ctx, core.Prompt{ID: "prm_main", Text: "list files"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the tool never ran")
	}
	if err := a.Prompt(ctx, core.Prompt{
		ID: "prm_steer", Text: "顺便看下测试", Delivery: "steer",
	}); err != nil {
		t.Fatal(err)
	}

	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if !hasUserMessage(a.Messages(), "顺便看下测试") {
		t.Fatalf("the steer never became a message: %+v", rolesOf(a.Messages()))
	}
	if got := len(a.Inbox()); got != 0 {
		t.Fatalf("the steer was queued instead: %d waiting", got)
	}
	time.Sleep(150 * time.Millisecond)
	if got := atomic.LoadInt32(turns); got != 1 {
		t.Fatalf("steering started %d turns, want the single running one", got)
	}
}

// A steer with no turn to join is not dropped: it runs as a turn of its own.
func TestSteerWhileIdleBecomesATurn(t *testing.T) {
	h := newHarness(t)
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{ID: "prm_steer", Text: "空闲时的插话", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if !hasUserMessage(a.Messages(), "空闲时的插话") {
		t.Fatalf("the steer was lost: %v", rolesOf(a.Messages()))
	}
}

func rolesOf(msgs []*core.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = string(m.Role)
	}
	return out
}
