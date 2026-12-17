package agent_test

import (
	"context"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// This test checks the P1 claim in docs/2026-12-17-optimization-review.md that
// engine.Run accumulates one steering-watchdog goroutine per step until the turn
// ends (because the defer is inside the loop). The measurement disproves it:
// engine.go calls stopForce() unconditionally right after e.consume() returns
// (engine.go:770), so the defer is only an escape-path backstop. Live watchdogs
// stay at one throughout a multi-step turn. The test pins that behaviour.

const steerForceFrame = "copher/internal/agent.steerForce.func1"

func countSteerWatchdogs() int {
	buf := make([]byte, 1<<22)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), steerForceFrame)
}

func closedChan() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// gateStream holds Recv until release closes, then emits one text delta.
type gateStream struct {
	release <-chan struct{}
	sent    bool
	text    string
	finish  string
}

func (s *gateStream) Recv() (provider.Delta, error) {
	<-s.release
	if !s.sent && s.text != "" {
		s.sent = true
		return provider.Delta{Kind: provider.DeltaText, Text: s.text}, nil
	}
	return provider.Delta{}, io.EOF
}
func (s *gateStream) Close() error   { return nil }
func (s *gateStream) Finish() string { return s.finish }

// gateProvider emits a glob tool call for early steps (forcing another loop
// iteration) and blocks on the chosen step so the test can sample goroutines.
type gateProvider struct {
	mu       sync.Mutex
	n        int
	gateStep int
	entered  chan struct{}
	release  chan struct{}
	peaks    []int // watchdog count at each stream entry
}

func (p *gateProvider) ID() string { return "gate" }

func (p *gateProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // title generation
		return &gateStream{release: closedChan(), text: "Gate title", finish: "stop"}, nil
	}
	p.mu.Lock()
	p.n++
	n := p.n
	p.mu.Unlock()
	p.peaks = append(p.peaks, countSteerWatchdogs())

	if n == p.gateStep {
		close(p.entered)
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &gateStream{release: closedChan(), text: "done", finish: "stop"}, nil
	}
	if n > p.gateStep {
		return &gateStream{release: closedChan(), text: "done", finish: "stop"}, nil
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_gate", ToolName: "glob"},
		{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: `{"pattern":"nothing-matches-xyz"}`},
		{Kind: provider.DeltaToolEnd, ToolIndex: 0},
	}, finish: "tool_calls"}, nil
}

func TestWatchdogGoroutinesDoNotAccumulatePerStep(t *testing.T) {
	const gateStep = 5

	h := newHarness(t)
	h.cfg.Limits.MaxSteps = gateStep + 2
	base := countSteerWatchdogs()

	p := &gateProvider{
		gateStep: gateStep,
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	h.reg.Register(p, config.Provider{
		Type:   "gate",
		Models: []config.ModelConfig{{ID: "s1"}},
	})

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "watchdog", Model: "gate/s1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "run several steps"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-p.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("turn never reached the gated step")
	}

	time.Sleep(200 * time.Millisecond)
	blocked := countSteerWatchdogs() - base

	close(p.release)
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	after := countSteerWatchdogs() - base

	t.Logf("watchdogs per step entry: %v; while blocked=%d; after turn=%d", p.peaks, blocked, after)

	// The static review claimed one watchdog per step (5 live here). Measured:
	// exactly one at every step — no accumulation.
	if blocked > 2 {
		t.Fatalf("watchdogs accumulated while turn was blocked: %d (expected <= 1)", blocked)
	}
	if after != 0 {
		t.Fatalf("watchdogs leaked after the turn finished: %d still alive", after)
	}
}
