package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// The turn that motivated this guard searched 60 times and fetched 15 pages, every
// call a different query, and never wrote the file it was asked for. The step
// ceiling never saw it coming because the model packed up to nine calls into one
// step. The engine now counts calls and withdraws the means to keep looking — but
// keeps the tools that produce a deliverable, so the turn can still write the
// artifact it was stalled on.

// newsProvider is the stuck researcher: it keeps searching while searching is
// offered, and hands the file over once only writing remains.
type newsProvider struct {
	mu       sync.Mutex
	searches int
	writes   int
}

func (p *newsProvider) ID() string { return "news" }

func hasTool(specs []provider.ToolSpec, name string) bool {
	for _, s := range specs {
		if s.Name == name {
			return true
		}
	}
	return false
}

func (p *newsProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "News title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	search := hasTool(req.Tools, "websearch")
	// One file, then the answer: writing stays available after the steer, and a
	// model that had been asked for a document takes it once.
	deliver := !search && hasTool(req.Tools, "write") && p.writes == 0
	if search {
		p.searches++
	}
	if deliver {
		p.writes++
	}
	p.mu.Unlock()
	if search {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "再查一条。"},
			{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_s", ToolName: "websearch"},
			{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: `{"query":"world news","count":3}`},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	if deliver {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_w", ToolName: "write"},
			{Kind: provider.DeltaToolArgs, ToolIndex: 0,
				Args: `{"path":"news.md","content":"# 今日国际大事\n\n- 已收集的成果\n"}`},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaText, Text: "已整理完成，文件保存在 news.md。"},
		{Kind: provider.DeltaDone},
	}, finish: "stop"}, nil
}

func TestCallCeilingSteersToDeliverable(t *testing.T) {
	h := newHarness(t)
	h.cfg.Limits.MaxToolCalls = 4
	h.cfg.Limits.MaxSteps = 30
	p := &newsProvider{}
	h.reg.Register(p, config.Provider{Type: "news", Models: []config.ModelConfig{{ID: "n1"}}})

	ctx := context.Background()
	workdir := t.TempDir()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "news", Model: "news/n1", Location: workdir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	t.Cleanup(func() { a.Unsubscribe(sub) })
	var notices []string
	var mu sync.Mutex
	go func() {
		for ev := range sub.C {
			if ev.Type != core.EvNotice {
				continue
			}
			data, _ := ev.Data.(map[string]any)
			if msg, _ := data["message"].(string); msg != "" {
				mu.Lock()
				notices = append(notices, msg)
				mu.Unlock()
			}
		}
	}()
	if err := a.Prompt(ctx, core.Prompt{Text: "collect news"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	a.Unsubscribe(sub)

	p.mu.Lock()
	searches, writes := p.searches, p.writes
	p.mu.Unlock()

	// The search budget is spent, and it stops there rather than at the step cap.
	if searches != 4 {
		t.Fatalf("searches = %d, want exactly the ceiling of 4", searches)
	}
	// Writing survived the steer, so the artifact is produced instead of prose.
	if writes != 1 {
		t.Fatalf("write calls = %d, want 1", writes)
	}
	body, err := os.ReadFile(filepath.Join(workdir, "news.md"))
	if err != nil {
		t.Fatalf("the steered turn delivered no file: %v", err)
	}
	if !strings.Contains(string(body), "已收集的成果") {
		t.Fatalf("file content = %q", body)
	}

	var fail, finalText string
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		if m.Error != "" {
			fail = m.Error
		}
		if t := textOf(m); strings.Contains(t, "已整理完成") {
			finalText = t
		}
	}
	if fail != "" {
		t.Fatalf("turn failed instead of wrapping up: %s", fail)
	}
	if finalText == "" {
		t.Fatal("no closing answer was produced")
	}

	mu.Lock()
	joined := strings.Join(notices, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "已进入收尾") || !strings.Contains(joined, "检索类") {
		t.Fatalf("no wrap-up notice was shown: %q", joined)
	}
}
