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

// An always-thinking model (glm-5.3-flash on BigModel) does not ignore the
// thinking-off switch the summarizer sends — it refuses the whole request with
// a 400 naming the switch, and the fold died with
// "context compaction failed". The provider below is that refusal, verbatim.

type thinkingOffRefusingProvider struct {
	scriptProvider
	mu       sync.Mutex
	summarys []provider.Request
}

func (p *thinkingOffRefusingProvider) ID() string { return "script" }

func (p *thinkingOffRefusingProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if isSummaryRequest(req) {
		p.mu.Lock()
		p.summarys = append(p.summarys, req)
		p.mu.Unlock()
		if req.ReasoningEffort == "off" {
			return nil, &provider.HTTPError{Status: 400,
				Body: `{"error":{"code":"1210","message":"该模型始终思考，不支持关闭思考；请使用 low、high 或 max。"}}`}
		}
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "OBJECTIVE: 折叠成功。PLAN & STATUS: 重试已生效。"},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return p.scriptProvider.Stream(ctx, req)
}

func (p *thinkingOffRefusingProvider) summaryRequests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.summarys...)
}

func TestCompactionRetriesWhenTheModelRefusesThinkingOff(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	p := &thinkingOffRefusingProvider{scriptProvider: scriptProvider{turns: []scriptTurn{
		{text: "第一条回答"},
		{text: "第二条回答"},
		{text: "第三条回答"},
	}}}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 200000}},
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
			t.Fatal("no compaction.completed: the always-thinking refusal was not retried")
		}
	}
folded:

	reqs := p.summaryRequests()
	if len(reqs) != 2 {
		t.Fatalf("the provider saw %d summary requests, want the refused one and the retry", len(reqs))
	}
	if got := reqs[0].ReasoningEffort; got != "off" {
		t.Fatalf("the first request should carry the off switch, got %q", got)
	}
	if got := reqs[1].ReasoningEffort; got != "" {
		t.Fatalf("the retry still carried ReasoningEffort %q", got)
	}
}
