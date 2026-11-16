package app

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// plainText is a message's text as the token estimate sees it.
func plainText(m *core.Message) string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p != nil && p.Type == core.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// A fold that leaves the gauge where it was is a fold nobody can see. Compaction
// reports the window it made back — both in the event a client draws from and in
// the session's own reading — so a footer drops the moment the summary lands
// instead of going on claiming a full window until some later request corrects it.
func TestCompactionReportsTheFreedWindow(t *testing.T) {
	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "fa/m"
	cfg.Providers = map[string]config.Provider{
		"fa": {Type: "fake", Models: []config.ModelConfig{{ID: "m", Name: "M", Context: 100000, Output: 64}}},
	}
	// Auto is off so the fold is the one this test asks for, and the keep budget
	// is small enough that five padded turns leave something older to roll up.
	cfg.Compaction = config.Compaction{Auto: false, Keep: 300, Buffer: 16000}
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

	pad := strings.Repeat("记录需要被折叠进摘要的上下文 some details. ", 30)
	for i := 1; i <= 5; i++ {
		if err := act.Prompt(ctx, core.Prompt{ID: fmt.Sprintf("cw%d", i), Text: pad}); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = act.WaitIdle(wctx)
		cancel()
		if err != nil {
			t.Fatalf("turn %d idle: %v", i, err)
		}
	}

	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer act.Unsubscribe(sub)
	if err := act.Compact(ctx); err != nil {
		t.Fatalf("compact: %v", err)
	}

	var occ, win, sum = -1, -1, -1
	timeout := time.After(20 * time.Second)
	for occ < 0 {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("sub closed before the compaction reported")
			}
			if ev.Type != core.EvCompactionCompleted {
				continue
			}
			d, _ := ev.Data.(map[string]any)
			occ, _ = d["contextTokens"].(int)
			win, _ = d["window"].(int)
			sum, _ = d["tokens"].(int)
		case <-timeout:
			t.Fatal("no compaction.completed carrying the window reading")
		}
	}

	if win != 100000 {
		t.Fatalf("event window = %d, want the catalog's 100000", win)
	}
	if sum <= 0 {
		t.Fatalf("event summary tokens = %d, want the summary's size", sum)
	}
	if occ <= 0 || occ >= win {
		t.Fatalf("event contextTokens = %d, want a reading inside the 0..%d window", occ, win)
	}

	// The reading is the folded context: the summary plus the tail kept verbatim,
	// and so smaller than the history it replaced. Measuring the raw history from
	// the outside keeps the assertion about the fold rather than about what one
	// provider or another happens to report as its input count.
	var raw int
	msgs := act.Messages()
	compacted := 0
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if m.Role == core.RoleCompaction {
			compacted++
			continue
		}
		raw += provider.EstimateTokens(plainText(m)) + 8
	}
	if compacted != 1 {
		t.Fatalf("compaction messages = %d, want 1", compacted)
	}
	if occ >= raw {
		t.Fatalf("contextTokens = %d, want the folded reading below the %d the history carries raw", occ, raw)
	}

	// The stored reading is what a client that joined late — a reload, another
	// session switch — draws its gauge from, so it has to agree with the event.
	if got := act.Meta().Usage.ContextTokens; got != occ {
		t.Fatalf("session usage.ContextTokens = %d, want the %d the event reported", got, occ)
	}
	// What the session spent over its lifetime is not refunded by a fold: only
	// the window reading moves.
	if act.Meta().Usage.Input <= 0 {
		t.Fatal("compaction dropped the session's cumulative usage")
	}
}

// An ask that folds nothing still has to answer: the conversation that already
// fits the keep budget produces no compaction message and no events at all, which
// is indistinguishable from a request that was never made.
func TestCompactionWithNothingToFoldSaysSo(t *testing.T) {
	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "fa/m"
	cfg.Providers = map[string]config.Provider{
		"fa": {Type: "fake", Models: []config.ModelConfig{{ID: "m", Name: "M", Context: 100000, Output: 64}}},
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
	if err := act.Prompt(ctx, core.Prompt{ID: "tiny", Text: "一句话"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = act.WaitIdle(wctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}

	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer act.Unsubscribe(sub)
	if err := act.Compact(ctx); err != nil {
		t.Fatalf("compact: %v", err)
	}

	seen := ""
	timeout := time.After(20 * time.Second)
	for seen == "" {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("sub closed")
			}
			if ev.Type != core.EvNotice {
				continue
			}
			d, _ := ev.Data.(map[string]any)
			if msg, _ := d["message"].(string); strings.Contains(msg, "nothing to compact") {
				seen = msg
			}
		case <-timeout:
			t.Fatal("a no-op compaction reported nothing")
		}
	}
	for _, m := range act.Messages() {
		if m.Role == core.RoleCompaction {
			t.Fatal("a no-op compaction wrote a summary message")
		}
	}
}
