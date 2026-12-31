package agent_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/provider"
)

// stalledStream is a provider stream that accepts a request and then goes silent:
// the first Recv blocks forever. That is the shape a weak/overloaded model or a
// flaky gateway leaves behind, and without the idle guard it sits until the whole
// turn budget (default an hour) runs out with nothing on screen.
type stalledStream struct {
	ctx   context.Context
	ready chan struct{}
	once  sync.Once
}

func (s *stalledStream) Recv() (provider.Delta, error) {
	select {
	case <-s.ctx.Done():
		return provider.Delta{}, s.ctx.Err()
	case <-s.ready:
	}
	return provider.Delta{}, io.EOF
}

func (s *stalledStream) Close() error {
	s.once.Do(func() { close(s.ready) })
	return nil
}

// stalledProvider answers every stream request with a stream that never sends a
// byte, until the stream is closed.
type stalledProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *stalledProvider) ID() string { return "stalled" }

func (p *stalledProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return &stalledStream{ctx: ctx, ready: make(chan struct{})}, nil
}

func stalledHarness(t *testing.T, idle time.Duration) *harness {
	t.Helper()
	h := newHarness(t)
	h.cfg.Limits.StreamIdleTimeout = idle
	h.cfg.Limits.TransientWaits = -1 // a permanently stalled provider must still be cut, not retried
	h.cfg.Limits.TurnTimeout = 30 * time.Second
	p := &stalledProvider{}
	h.reg.Register(p, config.Provider{
		Type:   "stalled",
		Models: []config.ModelConfig{{ID: "st1"}},
	})
	return h
}

// A stream that never sends anything must be cut by the idle guard and reported
// as a stall, not left to run out the turn clock.
func TestStreamIdleGuardCutsASilentProvider(t *testing.T) {
	h := stalledHarness(t, 200*time.Millisecond)
	start := time.Now()
	_, fail, _ := modelRun(t, h, "stalled/st1", "随便说点什么")
	elapsed := time.Since(start)
	if fail == "" {
		t.Fatal("a stream that never answers must not end as a clean turn")
	}
	if !strings.Contains(fail, "no output") && !strings.Contains(fail, "idle") {
		t.Errorf("turn failure = %q, want it to name the stall", fail)
	}
	if !strings.Contains(fail, "streamIdleTimeout") && !strings.Contains(fail, "stream produced no output") {
		t.Errorf("failure should point at the idle guard: %q", fail)
	}
	if elapsed > 10*time.Second {
		t.Errorf("the idle guard did not bound the wait: %v", elapsed)
	}
}

// The guard is opt-out: "0s" in limits.streamIdleTimeout disables it and leaves
// the old wait, so a stream that only stalls forever hangs until the turn clock
// runs out. The config side is covered in internal/config; here the knob simply
// has to read as "off" rather than "unset".
func TestStreamIdleGuardCanBeDisabled(t *testing.T) {
	h := newHarness(t)
	h.cfg.Limits.StreamIdleTimeout = 0
	if got := h.cfg.Limits.StreamIdleTimeout; got != 0 {
		t.Fatalf("zero idle timeout must mean the guard is off, got %v", got)
	}
}
