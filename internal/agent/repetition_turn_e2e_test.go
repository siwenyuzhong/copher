package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// The user's "继续" after a turn exhausted its repetition budget used to start a
// fresh Run with loopBreaks=0, so the same degrading model got another two cuts,
// another "输出反复陷入重复循环", and another "继续" forever. The budget now lives
// with the task across turns, and the continuation is forced to change strategy.

func promptAgain(t *testing.T, h *harness, a *session.Actor, text string) (string, []string) {
	t.Helper()
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)
	failed := make(chan string, 1)
	var notices []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range sub.C {
			data, _ := ev.Data.(map[string]any)
			switch ev.Type {
			case core.EvNotice:
				if msg, _ := data["message"].(string); msg != "" {
					notices = append(notices, msg)
				}
			case core.EvSessionIdle:
				select {
				case failed <- "":
				default:
				}
			case core.EvTurnFailed:
				msg, _ := data["error"].(string)
				select {
				case failed <- msg:
				default:
				}
			}
		}
	}()
	if err := a.Prompt(context.Background(), core.Prompt{Text: text}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	msg := ""
	select {
	case msg = <-failed:
	case <-time.After(2 * time.Second):
	}
	return msg, notices
}

func TestContinuationAfterLoopExhaustionCannotReenterTheLoop(t *testing.T) {
	h, p := blankHarness(t, 99, "任务已完成。")
	h.cfg.Limits.LoopBreaks = 1
	p.reason = strings.Repeat(degenerateThought, 80)
	a, fail, notices := blankRun(t, h, "看看消息渲染")
	if fail != "" {
		t.Fatalf("first turn failed: %s", fail)
	}
	text, _, synthetic := answerText(a)
	if !strings.Contains(text, "输出陷入重复循环") || synthetic != 2 {
		t.Fatalf("first turn did not exhaust the budget: text=%q synthetic=%d notices=%v", text, synthetic, notices)
	}
	callsAfterFirst := p.calls

	// "继续" starts a new turn on the same task; it must not buy a new budget.
	// The narrow delivery prompt is sent directly (no search/read tools left),
	// so the provider finally answers instead of looping again.
	p.mu.Lock()
	p.blanks = 0
	p.mu.Unlock()
	fail2, notices2 := promptAgain(t, h, a, "继续")
	if fail2 != "" {
		t.Fatalf("continuation failed: %s", fail2)
	}
	text2, _, _ := answerText(a)
	if !strings.Contains(text2, "任务已完成") {
		t.Fatalf("continuation never delivered the answer: %q (notices=%v)", text2, notices2)
	}
	joined := strings.Join(notices2, " | ")
	if strings.Contains(joined, "重复循环") {
		t.Fatalf("continuation re-entered the repetition budget: %q", joined)
	}
	if p.calls-callsAfterFirst != 1 {
		t.Errorf("continuation inference calls = %d, want 1 (delivery only)", p.calls-callsAfterFirst)
	}
	// The conclusion must not promise tools the restricted delivery request does
	// not advertise: "跑命令" and "核对任务清单" were what kept the old stuck
	// sessions thinking in circles after "继续".
	for _, m := range a.Messages() {
		for _, part := range m.Parts {
			if m.Role == core.RoleSynthetic && strings.Contains(part.Text, "只保留写入类工具") {
				if strings.Contains(part.Text, "跑命令") || strings.Contains(part.Text, "核对任务清单") {
					t.Fatalf("conclusion promised unavailable tools: %q", part.Text)
				}
			}
		}
	}
}
