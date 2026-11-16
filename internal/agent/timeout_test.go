package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/tool"
)

// blocking waits for its context, which is what a real tool does.
type blocking struct {
	name     string
	untimed  bool
	interval time.Duration
}

func (b blocking) Name() string { return b.name }
func (b blocking) Description() string {
	return "test"
}
func (b blocking) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (b blocking) Mutating() bool { return false }
func (b blocking) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (b blocking) Untimed() bool { return b.untimed }

func (b blocking) Execute(ctx context.Context, _ *tool.Env, _ json.RawMessage) (tool.Result, error) {
	tick := time.NewTicker(b.interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return tool.Result{}, ctx.Err()
		case <-tick.C:
		}
	}
}

func ceiling(t *testing.T, max time.Duration) *Engine {
	t.Helper()
	cfg := config.Default()
	cfg.Limits.ToolTimeout = max
	cfg.Limits.TurnTimeout = time.Minute
	return New(cfg, nil, tool.NewRegistry(), nil, nil)
}

// A call that never answers is the failure the ceiling exists for: without it the turn
// sits until the turn timeout, tens of minutes later, and the model is told nothing
// about which tool was responsible.
func TestToolTimeoutStopsABlockingCall(t *testing.T) {
	e := ceiling(t, 120*time.Millisecond)
	start := time.Now()
	_, err := e.runTool(context.Background(), blocking{name: "slow", interval: time.Second}, &tool.Env{}, nil)
	if err == nil {
		t.Fatal("a call that outlives its ceiling must not be reported as success")
	}
	if !strings.Contains(err.Error(), "timed out after 120ms") || !strings.Contains(err.Error(), "limits.toolTimeout") {
		t.Errorf("err = %q, want the ceiling, its name and the knob to raise", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the ceiling did not bound the wait: %v", d)
	}
}

func TestToolTimeoutLeavesAFinishedCallAlone(t *testing.T) {
	e := ceiling(t, time.Minute)
	quick := quickTool{}
	res, err := e.runTool(context.Background(), quick, &tool.Env{}, nil)
	if err != nil || res.Output != "done" {
		t.Fatalf("res = %q, err = %v", res.Output, err)
	}
}

// A question is answered when a person answers it, and a subagent runs until the child
// session finishes. Cutting either short with a per-call ceiling would be a way to lose
// the answer that arrived a second late.
func TestAWaitIsNotAWorkItem(t *testing.T) {
	e := ceiling(t, 100*time.Millisecond)
	done := make(chan struct{})
	go func() {
		_, err := e.runTool(context.Background(), blocking{name: "question", untimed: true, interval: 50 * time.Millisecond}, &tool.Env{}, nil)
		if err == nil {
			t.Error("the untimed tool returned without an error")
		}
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("an untimed call was cancelled by the per-tool ceiling")
	case <-time.After(400 * time.Millisecond):
	}
	// The turn itself still ends the wait, which is the only bound that applies.
	e2 := ceiling(t, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e2.runTool(ctx, blocking{name: "question", untimed: true, interval: time.Millisecond}, &tool.Env{}, nil); err == nil {
		t.Error("a cancelled turn must still stop an untimed call")
	}
}

// The turn deadline wins: a call that runs past the ceiling because the turn was already
// ending has to be reported as the cancellation it was, not as a timeout the operator
// could have avoided by raising a number.
func TestTurnCancellationIsNotReportedAsAToolTimeout(t *testing.T) {
	e := ceiling(t, time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	_, err := e.runTool(ctx, blocking{name: "slow", interval: 10 * time.Millisecond}, &tool.Env{}, nil)
	if err == nil {
		t.Fatal("want the cancellation")
	}
	if strings.Contains(err.Error(), "limits.toolTimeout") {
		t.Errorf("the turn ended, not the tool: %q", err)
	}
}

func TestCeilingOffMeansNoDeadline(t *testing.T) {
	e := ceiling(t, 0)
	cfg := e.cfg
	if cfg.Limits.ToolTimeout != 0 {
		t.Fatalf("the configuration said off")
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(120 * time.Millisecond)
		cancel()
	}()
	_, err := e.runTool(ctx, blocking{name: "slow", interval: 10 * time.Millisecond}, &tool.Env{}, nil)
	if err == nil || strings.Contains(err.Error(), "timed out") {
		t.Errorf("a disabled ceiling produced %v", err)
	}
}

type quickTool struct{}

func (quickTool) Name() string        { return "quick" }
func (quickTool) Description() string { return "test" }
func (quickTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (quickTool) Mutating() bool { return false }
func (quickTool) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (quickTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	return tool.Result{Output: "done"}, nil
}
