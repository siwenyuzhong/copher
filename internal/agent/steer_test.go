package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/tool"
)

// steerGen is a wake source in the shape the actor uses: one channel per
// generation, closed and replaced on each steer.
type steerGen struct {
	mu sync.Mutex
	ch chan struct{}
}

func newSteerGen() *steerGen { return &steerGen{ch: make(chan struct{})} }

func (g *steerGen) wake() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ch
}

func (g *steerGen) fire() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.ch)
	g.ch = make(chan struct{})
}

// steered is the blocking tool with a declared steering mode.
type steered struct {
	blocking
	mode string
}

func (s steered) Steerable() string { return s.mode }

// watchesSoft is the soft mode from the engine's point of view: the tool arms
// on env.SteerWake itself and answers with a result, not a cancellation. It is
// what the shell tool does with SIGINT; the engine must stay out of the way.
type watchesSoft struct {
	blocking
}

func (w watchesSoft) Steerable() string { return tool.SteerSoft }

func (w watchesSoft) Execute(ctx context.Context, env *tool.Env, _ json.RawMessage) (tool.Result, error) {
	wake := env.SteerWake()
	select {
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	case <-wake:
		return tool.Result{Output: "stopped where the user asked"}, nil
	}
}

func fireSoon(t *testing.T, g *steerGen) {
	t.Helper()
	go func() {
		time.Sleep(50 * time.Millisecond)
		g.fire()
	}()
}

// A cancel-mode call under a live steer must end quickly and say who ended it:
// a bare "context canceled" in the part the model reads next is indistinguishable
// from a harness bug, and the model would retry the very call it was steered away
// from.
func TestSteerCancelInterruptsACall(t *testing.T) {
	e := ceiling(t, 0) // no per-tool ceiling: steering is the only thing ending this call
	g := newSteerGen()
	env := &tool.Env{SteerWake: g.wake}
	fireSoon(t, g)

	start := time.Now()
	_, err := e.runToolSteered(context.Background(),
		steered{blocking{name: "webfetch", interval: 10 * time.Millisecond}, tool.SteerCancel}, env, nil)
	if err == nil {
		t.Fatal("a steered cancel call came back without an error")
	}
	if !strings.Contains(err.Error(), "interrupted by user steering") {
		t.Fatalf("the model cannot tell a steer from a bug: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the steer took %s to end the call", d)
	}
}

// The soft mode is the tool's own business: the engine hands it the wake and
// does not cancel anything, because a command interrupted with SIGINT still has
// an output worth reading.
func TestSteerSoftCompletesItsOwnStory(t *testing.T) {
	e := ceiling(t, time.Minute)
	g := newSteerGen()
	env := &tool.Env{SteerWake: g.wake}
	fireSoon(t, g)

	res, err := e.runToolSteered(context.Background(),
		watchesSoft{blocking{name: "shell", interval: 10 * time.Millisecond}}, env, nil)
	if err != nil {
		t.Fatalf("a soft call was ended by the engine after all: %v", err)
	}
	if res.Output != "stopped where the user asked" {
		t.Fatalf("the tool never saw the wake: %+v", res)
	}
}

// A hold is the historical behaviour, kept honest: the steer waits for the step
// boundary, and a tool that would have kept running keeps running — the only
// error on its way back is the ceiling's, never a steering one.
func TestSteerHoldWaitsForTheBoundary(t *testing.T) {
	e := ceiling(t, 150*time.Millisecond)
	g := newSteerGen()
	env := &tool.Env{SteerWake: g.wake}
	fireSoon(t, g)

	_, err := e.runToolSteered(context.Background(),
		steered{blocking{name: "subagent", interval: 10 * time.Millisecond}, tool.SteerHold}, env, nil)
	if err == nil {
		t.Fatal("the ceiling never stopped the blocking hold tool")
	}
	if strings.Contains(err.Error(), "steering") {
		t.Fatalf("a hold tool was cancelled by the steer: %v", err)
	}
}

// With no host that can wake anything — a front door with no turn around it —
// cancel-mode tools simply run, which is the same answer as before steering
// reached the tools.
func TestSteerCancelWithoutAWakeRuns(t *testing.T) {
	e := ceiling(t, 120*time.Millisecond)
	_, err := e.runToolSteered(context.Background(),
		steered{blocking{name: "webfetch", interval: 10 * time.Millisecond}, tool.SteerCancel},
		&tool.Env{}, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected the plain ceiling to answer, got %v", err)
	}
}
