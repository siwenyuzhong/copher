package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func fakeCfg(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "fa/a"
	cfg.Providers = map[string]config.Provider{
		"fa": {
			Type:   "fake",
			Models: []config.ModelConfig{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}},
		},
	}
	for n, ag := range cfg.Agents {
		if ag.Model == "" {
			ag.Model = cfg.Model
		}
		cfg.Agents[n] = ag
	}
	return cfg
}

// TestTurnEventsAfterSetModel mirrors what the full-screen TUI does:
// Get actor -> Subscribe(BusLast) -> Prompt -> expect deltas + session.idle.
func TestTurnEventsAfterSetModel(t *testing.T) {
	cfg := fakeCfg(t)
	a := newTestApp(t, cfg)
	ctx := context.Background()

	meta, err := a.Sessions.Create(ctx, session.CreateInput{Agent: "build", Model: "fa/a"})
	if err != nil {
		t.Fatal(err)
	}

	runTurn := func(tag, promptID, text string) {
		act, err := a.Sessions.Get(ctx, meta.ID)
		if err != nil {
			t.Fatalf("%s: get: %v", tag, err)
		}
		sub, _, ok := act.Subscribe(act.BusLast())
		if !ok {
			t.Fatalf("%s: subscribe", tag)
		}
		if err := act.Prompt(ctx, core.Prompt{ID: promptID, Text: text}); err != nil {
			t.Fatalf("%s: prompt: %v", tag, err)
		}
		timeout := time.After(10 * time.Second)
		sawIdle := false
		for !sawIdle {
			select {
			case ev, open := <-sub.C:
				if !open {
					t.Fatalf("%s: sub closed before idle", tag)
				}
				if ev.Type == core.EvSessionIdle {
					sawIdle = true
				}
			case <-timeout:
				t.Fatalf("%s: no session.idle within 10s", tag)
			}
		}
		act.Unsubscribe(sub)
	}

	runTurn("first", "p1", "hello")

	act, _ := a.Sessions.Get(ctx, meta.ID)
	act.SetModel("fa/b")

	runTurn("after-switch", "p2", "hello again")
}

// TestTurnAfterCrossProviderSwitch uses a config shaped exactly like the full-screen
// TUI startup (real-looking qwen provider, agents pinned to qwen, fake/echo present)
// and switches qwen -> fake/echo across providers before the first turn.
func TestTurnAfterCrossProviderSwitch(t *testing.T) {
	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "qwen/qwen-plus"
	cfg.Providers = map[string]config.Provider{
		"fake": {Type: "fake", Models: []config.ModelConfig{{ID: "echo", Name: "Echo", Context: 128000, Output: 8192}}},
		"qwen": {
			Type:    "openai-compatible",
			BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
			APIKey:  "sk-test-not-used",
			Models: []config.ModelConfig{
				{ID: "qwen-plus", Name: "Qwen Plus", Context: 128000, Output: 8192},
			},
		},
	}
	for n, ag := range cfg.Agents {
		if ag.Model == "" {
			ag.Model = cfg.Model
		}
		cfg.Agents[n] = ag
	}
	a := newTestApp(t, cfg)
	ctx := context.Background()

	meta, err := a.Sessions.Create(ctx, session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}

	act, err := a.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	act.SetModel("fake/echo")

	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	if err := act.Prompt(ctx, core.Prompt{ID: "x1", Text: "hello after cross-provider switch"}); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(10 * time.Second)
	sawText, sawIdle := false, false
	for !sawIdle {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("sub closed before idle")
			}
			if ev.Type == core.EvPartDelta {
				sawText = true
			}
			if ev.Type == core.EvSessionIdle {
				sawIdle = true
			}
		case <-timeout:
			act2, _ := a.Sessions.Get(ctx, meta.ID)
			t.Fatalf("no idle in 10s; status=%v queued msgs=%d messages=%d", act2.Meta().Status, len(act2.Inbox()), len(act2.Messages()))
		}
	}
	act.Unsubscribe(sub)
	if !sawText {
		t.Fatal("no text deltas streamed")
	}
}
