package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

// TestAutoCompactionKeepsRecentTail verifies the keepTokens semantics: when
// the context overflows, older messages roll into a compaction summary while
// the most recent turn(s) stay verbatim in the request window.
func TestAutoCompactionKeepsRecentTail(t *testing.T) {
	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "fa/m"
	cfg.Providers = map[string]config.Provider{
		"fa": {Type: "fake", Models: []config.ModelConfig{{ID: "m", Name: "M", Context: 3000, Output: 64}}},
	}
	// A window two turns wide: the working budget is a slice of the model's own
	// context, so an overflowing session is one whose turns do not fit in it, not
	// one whose numbers were chosen to be impossible.
	cfg.Compaction = config.Compaction{Auto: true, Keep: 900, Buffer: 1000}
	// The fake provider echoes the 400-rune pad as a long prose reply with no
	// tool calls. The progress guard's plan gate would add a correction step and
	// a second assistant reply to every turn, which is unrelated to the recent
	// tail semantics this test checks.
	off := false
	cfg.Limits.ProgressGuard = &off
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

	pad := strings.Repeat("x", 400)
	for i := 1; i <= 4; i++ {
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := act.Prompt(ctx, core.Prompt{ID: fmt.Sprintf("cp%d", i), Text: pad}); err != nil {
			cancel()
			t.Fatalf("turn %d prompt: %v", i, err)
		}
		if err := act.WaitIdle(wctx); err != nil {
			cancel()
			t.Fatalf("turn %d idle: %v", i, err)
		}
		cancel()
	}

	msgs := act.Messages()
	compIdx, compOf := -1, -1
	assistant := 0
	for i, m := range msgs {
		if m.Role == core.RoleCompaction {
			compIdx, compOf = i, m.SummaryOf
		}
		if m.Role == core.RoleAssistant {
			assistant++
		}
	}
	if compIdx < 0 {
		t.Fatal("no compaction happened despite overflowing context")
	}
	if compOf <= 0 {
		t.Fatalf("compaction message has SummaryOf=%d, expected positive split index", compOf)
	}
	if compOf >= compIdx {
		t.Fatalf("no verbatim tail kept: SummaryOf=%d compactionIndex=%d", compOf, compIdx)
	}
	if raw := compIdx - compOf; raw < 2 {
		t.Fatalf("tail too small: %d raw messages between summary and compaction", raw)
	}
	if assistant != 4 {
		t.Fatalf("assistant replies = %d, want 4 (turns must complete after compaction)", assistant)
	}
}
