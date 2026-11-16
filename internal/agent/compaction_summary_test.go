package agent_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

// A reasoning model can spend its whole output budget inside the thinking
// channel. The summarizer only ever collected the text channel, so such a fold
// ended with "compaction produced no summary" — the older half of the session
// was simply not carried over. The request now asks providers to switch thinking
// off, and a provider that ignores the switch (or a gateway that still answers
// only on the reasoning channel) has its thought kept as a last-resort summary.
// This provider is that second, stubborn case.

type reasoningOnlyProvider struct {
	scriptProvider
	mu      sync.Mutex
	summary *provider.Request
}

func (p *reasoningOnlyProvider) ID() string { return "script" }

func (p *reasoningOnlyProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return p.scriptProvider.Stream(ctx, req)
	}
	if isSummaryRequest(req) {
		p.mu.Lock()
		cp := req
		p.summary = &cp
		p.mu.Unlock()
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaReasoning, Text: "目标：修好分页。已改 3 个文件。下一步：跑测试。"},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return p.scriptProvider.Stream(ctx, req)
}

func (p *reasoningOnlyProvider) summaryRequest() *provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.summary
}

func TestCompactionKeepsAReasoningOnlySummary(t *testing.T) {
	h := newHarness(t)
	// The fold is the one this test asks for; a small keep budget makes sure the
	// seed turns leave an older prefix worth rolling up.
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	p := &reasoningOnlyProvider{scriptProvider: scriptProvider{turns: []scriptTurn{
		{text: "第一条回答"},
		{text: "第二条回答"},
		{text: "第三条回答"},
	}}}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 200000, Reasoning: true}},
	})

	a := limitedSession(t, h)
	pad := strings.Repeat("记录需要被折叠进摘要的上下文 some details. ", 20)
	for i := 1; i <= 4; i++ {
		if fail, _ := limitedPrompt(t, a, pad+fmt.Sprintf(" 第%d步", i)); fail != "" {
			t.Fatalf("seeding turn %d failed: %s", i, fail)
		}
	}

	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)
	if err := a.Compact(context.Background()); err != nil {
		t.Fatalf("compact: %v", err)
	}

	// Compact runs on its own goroutine; the completion event is the only thing
	// that says the fold has actually landed.
	timeout := time.After(15 * time.Second)
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("subscription closed before the fold completed")
			}
			if ev.Type == core.EvCompactionCompleted {
				goto folded
			}
		case <-timeout:
			t.Fatal("no compaction.completed: the reasoning-only answer was lost")
		}
	}
folded:

	// The request must ask providers to keep their budget for the visible answer.
	if got := p.summaryRequest(); got == nil {
		t.Fatal("the summarization request never reached the provider")
	} else if got.ReasoningEffort != "off" {
		t.Fatalf("summarizer ReasoningEffort = %q, want off", got.ReasoningEffort)
	}

	var summary string
	compacted := 0
	for _, m := range a.Messages() {
		if m == nil || m.Role != core.RoleCompaction {
			continue
		}
		compacted++
		for _, part := range m.Parts {
			if part != nil && part.Type == core.PartText {
				summary += part.Text
			}
		}
	}
	if compacted != 1 {
		t.Fatalf("compaction messages = %d, want 1", compacted)
	}
	if !strings.Contains(summary, "修好分页") {
		t.Fatalf("summary = %q, want the reasoning-channel answer kept verbatim", summary)
	}

	wctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("idle after compact: %v", err)
	}
}
