package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/shell"
)

func TestBackgroundFollowPromptNamesEveryTask(t *testing.T) {
	tasks := []shell.BackgroundInfo{
		{ID: "bg1", Label: "mygo build -platform darwin/arm64", State: "finished"},
		{ID: "bg2", Label: "sleep 900", State: "failed"},
	}
	text, directive := backgroundFollowPrompt(tasks)
	for _, want := range []string{"bg1", "bg2", "finished", "failed"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the bubble does not name %q: %q", want, text)
		}
		if !strings.Contains(directive, want) {
			t.Fatalf("the directive does not name %q: %q", want, directive)
		}
	}
	if !strings.Contains(directive, "不是用户新说的话") {
		t.Fatalf("the directive reads like a user message: %q", directive)
	}
	if !strings.Contains(directive, "op=\"read\"") {
		t.Fatalf("the directive does not say how to get the output: %q", directive)
	}
}

func TestBackgroundFollowIgnoresTasksThatHaveNotEnded(t *testing.T) {
	f := newBackgroundFollow(nil, nil)
	defer f.close()
	f.note("ses_1", shell.BackgroundInfo{ID: "bg1", State: shell.BgRunning})
	f.note("ses_1", shell.BackgroundInfo{})
	f.note("", shell.BackgroundInfo{ID: "bg2", State: "finished"})

	f.mu.Lock()
	pending := len(f.pending)
	f.mu.Unlock()
	if pending != 0 {
		t.Fatalf("a task that never ended was queued for a follow-up: %d session(s)", pending)
	}
}

// newFollowSession builds a fake-provider app and an idle session in it.
func newFollowSession(t *testing.T) (*App, string, *session.Actor) {
	t.Helper()
	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "fa/m"
	cfg.Providers = map[string]config.Provider{
		"fa": {Type: "fake", Models: []config.ModelConfig{{ID: "m", Name: "M", Context: 8000, Output: 256}}},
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
	return a, meta.ID, act
}

func followBubbles(act *session.Actor) []string {
	var bubbles []string
	for _, m := range act.Messages() {
		if m.Role == core.RoleUser && strings.Contains(m.Text(), "后台任务已结束") {
			bubbles = append(bubbles, m.Text())
		}
	}
	return bubbles
}

func waitForFollowBubbles(t *testing.T, act *session.Actor) []string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if bubbles := followBubbles(act); len(bubbles) > 0 {
			return bubbles
		}
		if time.Now().After(deadline) {
			t.Fatal("the finished background task never started a turn in the quiet session")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func testMessage(role, text string) *core.Message {
	return &core.Message{Role: role, Parts: []*core.Part{{Type: core.PartText, Text: text}}}
}

func TestTurnConcludedDistinguishesHandoffFromAnswer(t *testing.T) {
	handoff := []*core.Message{
		testMessage(core.RoleUser, "打包"),
		testMessage(core.RoleAssistant, "已经在后台执行打包，完成后会报告结果。"),
	}
	if turnConcluded(handoff) {
		t.Fatal("a 后台执行 hand-off must not count as a conclusion")
	}
	if !isHandoffTurn(handoff) {
		t.Fatal("a 后台执行 hand-off must be recognized as a hand-off")
	}
	concluded := append(handoff, testMessage(core.RoleAssistant, "打包成功，DMG 已生成：copher-1.10.17.dmg"))
	if !turnConcluded(concluded) {
		t.Fatal("a real build result must count as a conclusion")
	}
	if isHandoffTurn(concluded) {
		t.Fatal("a build result must not be treated as a hand-off")
	}
}

// A session whose last answer already gave a conclusion must not get another
// "后台任务已结束…请读取输出并给出结论" bubble when the task ends.
func TestBackgroundFollowSkipsWhenAlreadyConcluded(t *testing.T) {
	a, sessionID, act := newFollowSession(t)
	ctx := context.Background()
	if err := act.Prompt(ctx, core.Prompt{Text: "打包"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := act.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	// The fake provider's final answer is a normal text reply, i.e. a conclusion.
	if !turnConcluded(act.Messages()) {
		t.Fatal("the fake provider's reply should count as a conclusion")
	}
	f := newBackgroundFollow(a.Sessions, a.Log)
	defer f.close()
	f.note(sessionID, shell.BackgroundInfo{ID: "bg5", Label: "mygo build", State: "finished"})

	time.Sleep(300 * time.Millisecond)
	if bubbles := followBubbles(act); len(bubbles) != 0 {
		t.Fatalf("an already-concluded task still got a follow-up: %q", bubbles)
	}
}

// A "后台执行" hand-off with no conclusion is exactly when the follow-up is
// wanted, and one bubble should cover every task collected for that session.
func TestBackgroundFollowWakesHandoffSession(t *testing.T) {
	a, sessionID, act := newFollowSession(t)
	ctx := context.Background()
	// Drive a hand-off turn through the real actor: the engine's synthetic
	// hand-off line is what the transcript's last assistant answer looks like.
	if err := act.Prompt(ctx, core.Prompt{Text: "本回合还没有执行任何工具，只输出了文字说明。后台执行，稍后报告结果。"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := act.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if !isHandoffTurn(act.Messages()) {
		t.Fatalf("expected a hand-off answer, got: %q", act.Messages()[len(act.Messages())-1].Text())
	}

	f := newBackgroundFollow(a.Sessions, a.Log)
	defer f.close()
	f.note(sessionID, shell.BackgroundInfo{ID: "bg2", Label: "mygo build", State: "finished"})
	f.note(sessionID, shell.BackgroundInfo{ID: "bg3", Label: "make test", State: "failed"})

	bubbles := waitForFollowBubbles(t, act)
	if len(bubbles) != 1 {
		t.Fatalf("got %d follow-up bubbles, want one naming every task: %q", len(bubbles), bubbles)
	}
	for _, want := range []string{"bg2", "bg3"} {
		if !strings.Contains(bubbles[0], want) {
			t.Fatalf("bubble = %q, want it to name %q", bubbles[0], want)
		}
	}
}
