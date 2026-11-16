package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/tool"
)

// blockingTool stands in for the call nobody can finish fast: it runs until its
// context says stop, which is exactly what a stop button needs to be against.
type blockingTool struct{ name string }

func (b blockingTool) Name() string            { return b.name }
func (b blockingTool) Description() string     { return "blocks until cancelled" }
func (b blockingTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (b blockingTool) Mutating() bool          { return false }
func (b blockingTool) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (b blockingTool) Execute(ctx context.Context, _ *tool.Env, _ json.RawMessage) (tool.Result, error) {
	<-ctx.Done()
	return tool.Result{}, ctx.Err()
}

func TestKillToolEndsThatCallOnly(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	env := &tool.Env{SessionID: "ses_kill", CallID: "call_live"}
	done := make(chan error, 1)
	go func() {
		_, err := e.runToolSteered(context.Background(), blockingTool{"glob"}, env, json.RawMessage(`{}`))
		done <- err
	}()

	// A call nobody registered answers false: the stop button must not claim a
	// kill that no call received.
	if e.KillTool("ses_kill", "call_never") {
		t.Fatal("an unknown callID reported as ended")
	}

	deadline := time.Now().Add(2 * time.Second)
	for !e.KillTool("ses_kill", "call_live") {
		if time.Now().After(deadline) {
			t.Fatal("the running call was never registered with the kill registry")
		}
		time.Sleep(2 * time.Millisecond)
	}

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "ended by user") {
			t.Fatalf("the killed call did not come back saying who ended it: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("killing the call's cause did not end the call")
	}

	// The release ran on the way out: the same callID is now a stranger's name.
	if e.KillTool("ses_kill", "call_live") {
		t.Fatal("a finished call stayed registered")
	}
}
