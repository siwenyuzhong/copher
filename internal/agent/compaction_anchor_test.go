package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
) // The summarizer must be handed the same durable anchors the live turn reads, and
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

// The anchor must follow the task the user is on now. A session that finished
// one job and started another used to wake up after a fold holding the finished
// one as its objective — the model replayed work nobody asked for. The newest
// request is the objective; the first one stays, labelled as the session goal.
func TestTurnStartAnchorFollowsTheNewestTask(t *testing.T) {
	h, p := oversizeHarness(t,
		scriptTurn{text: "旧任务完成"},
		scriptTurn{text: "补充收到"},
		scriptTurn{text: "新任务收到"},
	)
	h.cfg.Compaction.Auto = false
	h.cfg.Compaction.Keep = 8
	a := limitedSession(t, h)
	const oldTask = "旧任务：逆向一个 APK"
	for _, prompt := range []string{oldTask, "再补一句说明"} {
		if fail, _ := limitedPrompt(t, a, prompt); fail != "" {
			t.Fatalf("seeding turn failed: %s", fail)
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
	timeout := time.After(15 * time.Second)
waitFold:
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("subscription closed before the fold completed")
			}
			if ev.Type == core.EvCompactionCompleted {
				break waitFold
			}
		case <-timeout:
			t.Fatal("no compaction.completed")
		}
	}

	const newTask = "新任务：检查这个 lnk"
	if fail, _ := limitedPrompt(t, a, newTask); fail != "" {
		t.Fatalf("the turn after the fold failed: %s", fail)
	}
	last := p.lastRequest()
	if !strings.Contains(last.System, "<session_goal>") || !strings.Contains(last.System, oldTask) {
		t.Fatalf("the session goal was not carried as the backdrop:\n%s", last.System)
	}
	// The objective is now always anchored, even while still verbatim: a past
	// summarizer's OBJECTIVE block can otherwise override the current task after a
	// fold. What matters here is that the anchor names the *new* task, not the old.
	if !strings.Contains(last.System, "<task_objective>\n"+newTask+"\n</task_objective>") {
		t.Fatalf("the current objective must be anchored verbatim:\n%s", last.System)
	}
	var raw []string
	for _, m := range last.Messages {
		raw = append(raw, m.Text)
	}
	if !strings.Contains(strings.Join(raw, "\n"), newTask) {
		t.Fatalf("the new request is not in the raw conversation: %v", raw)
	}
}
