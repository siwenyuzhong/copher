package agent_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// A stream that degenerates into a repetition loop is cut mid-flight. The chunk
// that was already streamed must NOT ride into the next request as if the model
// had chosen to say it: a transcript full of the same sentence repeated hundreds
// of times is itself the strongest cue for the small model to repeat again. This
// made "继续" on a looped task a trap — each resume fed the echo back and was cut
// again until the task could never move forward.

type historyProvider struct {
	mu       sync.Mutex
	calls    int
	requests []provider.Request
}

func (p *historyProvider) ID() string { return "history" }

func (p *historyProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	p.calls++
	p.requests = append(p.requests, req)
	n := p.calls
	p.mu.Unlock()
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "History title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	// First inference degenerates; every later one answers cleanly.
	if n == 1 {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaReasoning, Text: strings.Repeat(degenerateThought, 80)},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaText, Text: "已完成，任务往前推进了。"}, {Kind: provider.DeltaDone},
	}, finish: "stop"}, nil
}

func TestLoopedTextIsNotFedBackIntoTheNextRequest(t *testing.T) {
	h := newHarness(t)
	p := &historyProvider{}
	h.reg.Register(p, config.Provider{
		Type:   "history",
		Models: []config.ModelConfig{{ID: "h1"}},
	})
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "history", Model: "history/h1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "看看消息渲染"}); err != nil {
		t.Fatal(err)
	}
	if err := a.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) < 2 {
		t.Fatalf("expected a re-ask after the cut, got %d requests", len(p.requests))
	}
	for i, req := range p.requests {
		for j, m := range req.Messages {
			if strings.Count(m.Text, "让我读 MessageItem") >= 8 {
				t.Errorf("request %d message %d carries %d repetitions of the looped line back to the model",
					i, j, strings.Count(m.Text, "让我读 MessageItem"))
			}
		}
	}
	// The nudge must be present in the re-ask, and it must not lie about the budget.
	joined := p.requests[1].Messages[len(p.requests[1].Messages)-1].Text
	if !strings.Contains(joined, "重复循环") {
		t.Errorf("the correction never reached the model: %q", joined)
	}
	if strings.Contains(joined, "已达上限") {
		t.Errorf("the first correction falsely claims the budget is exhausted: %q", joined)
	}
	// The re-ask has to pin a tool call: a model that talked in circles is not
	// going to break the circle by being asked politely. The pin rides one
	// request only, so the request before it and the request after it are plain.
	if p.requests[0].ToolChoice != "" {
		t.Errorf("the first request should not be pinned, got %q", p.requests[0].ToolChoice)
	}
	if p.requests[1].ToolChoice != "required" {
		t.Errorf("the re-ask after a loop should pin a tool call, got %q", p.requests[1].ToolChoice)
	}
	if len(p.requests) > 2 && p.requests[2].ToolChoice != "" {
		t.Errorf("the pin must not outlive the re-ask, got %q", p.requests[2].ToolChoice)
	}
}
