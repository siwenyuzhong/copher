package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"copher/internal/tool"
)

// deafBlocking ignores its context on purpose. It is the shape a real tool takes
// when its own cancellation cannot reach it: a wedged MCP server, a codemode
// sandbox stuck in a syscall. The per-call ceiling is a deadline on the context,
// so without an abandon guard the wave's g.Wait never returns.
type deafBlocking struct{ name string }

func (d deafBlocking) Name() string            { return d.name }
func (d deafBlocking) Description() string     { return "ignores cancellation" }
func (d deafBlocking) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (d deafBlocking) Mutating() bool          { return false }
func (d deafBlocking) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (d deafBlocking) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	select {} // never returns, never reads its context
}

// A call that outlives its ceiling and does not watch its context must still be
// let go: the engine stops waiting on it once its clock plus the abandon grace
// has passed, instead of blocking the turn forever. The error must say so — an
// abandoned call's outcome is unknown, which is different from a call that
// reported its own timeout.
func TestCeilingAbandonsAToolThatIgnoresItsContext(t *testing.T) {
	e := ceiling(t, 100*time.Millisecond)
	start := time.Now()
	_, err := e.runToolSteered(context.Background(), deafBlocking{name: "wedged"}, &tool.Env{}, json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("a call that never returns must not be reported as success")
	}
	if !strings.Contains(err.Error(), "abandoned") {
		t.Fatalf("err = %q, want it to name the abandonment", err)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("the ceiling plus grace did not bound the wait: %v", d)
	}
	if d := time.Since(start); d < 100*time.Millisecond+abandonGrace {
		t.Fatalf("abandoned before its ceiling plus grace elapsed: %v", d)
	}
}
