package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
)

// The summarizer must be handed the same durable anchors the live turn reads, and
// asked for a fixed structure. Without them a fold only sees prose, and successive
// compactions paraphrase the objective and the todo plan away — the session then
// wakes up asking the user to restate a task it was already given.
func TestCompactionRequestCarriesDurableAnchors(t *testing.T) {
	h := newHarness(t)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 64
	h.eng.SetTasks(h.st)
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
	ctx := context.Background()
	for _, tk := range []core.Task{
		{ID: "t1", SessionID: a.ID(), Subject: "定位根因", Status: core.TaskDone, Position: 0},
		{ID: "t2", SessionID: a.ID(), Subject: "重新设计上下文", Status: core.TaskPending, Position: 1},
	} {
		if err := h.st.SaveTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	const objective = "优化：压缩后保留目标与计划"
	pad := strings.Repeat("记录需要被折叠进摘要的上下文 some details. ", 20)
	if fail, _ := limitedPrompt(t, a, objective); fail != "" {
		t.Fatalf("seed objective turn: %s", fail)
	}
	for i := 1; i <= 3; i++ {
		if fail, _ := limitedPrompt(t, a, pad); fail != "" {
			t.Fatalf("seed turn %d: %s", i, fail)
		}
	}

	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)
	if err := a.Compact(ctx); err != nil {
		t.Fatalf("compact: %v", err)
	}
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
			t.Fatal("no compaction.completed")
		}
	}
folded:
	got := p.summaryRequest()
	if got == nil {
		t.Fatal("the summarization request never reached the provider")
	}
	if !strings.Contains(got.System, "OBJECTIVE") || !strings.Contains(got.System, "PLAN & STATUS") {
		t.Errorf("summarizer system prompt lacks the required structure:\n%s", got.System)
	}
	text := got.Messages[0].Text
	for _, want := range []string{"<task_objective>", objective, "<task_plan>", "重新设计上下文", "1/2 done"} {
		if !strings.Contains(text, want) {
			t.Errorf("summarizer request missing durable anchor %q", want)
		}
	}
}