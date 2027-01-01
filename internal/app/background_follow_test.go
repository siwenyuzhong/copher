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

func testToolMessage(toolName, input, output string) *core.Message {
	return &core.Message{Role: core.RoleAssistant, Parts: []*core.Part{
		{Type: core.PartTool, Tool: &core.ToolPart{Name: toolName, RawInput: input, Output: output}},
	}}
}

// A task whose finished output was read with background op=read is already
// concluded, no matter how the assistant phrased its final answer.
func TestUnreadTasksIgnoresAlreadyReadResults(t *testing.T) {
	tasks := []shell.BackgroundInfo{
		{ID: "bg5", State: "finished"},
		{ID: "bg6", State: "failed"},
	}
	msgs := []*core.Message{
		testToolMessage("background", `{"op":"read","id":"bg5"}`,
			"build ok\ncursor 42, finished, resultReadAt 2026-12-31T01:02:03Z"),
		testMessage(core.RoleAssistant, "构建刚开始 52 秒，继续等："),
	}
	unread := unreadTasks(msgs, tasks)
	if len(unread) != 1 || unread[0].ID != "bg6" {
		t.Fatalf("unread = %+v, want only bg6", unread)
	}
}

// A read while the task was still running must not count as concluding it.
func TestUnreadTasksRequiresFinishedRead(t *testing.T) {
	tasks := []shell.BackgroundInfo{{ID: "bg5", State: "finished"}}
	msgs := []*core.Message{
		testToolMessage("background", `{"op":"read","id":"bg5"}`,
			"partial\ncursor 12, running\nStill running. Read again with this cursor, or wait longer."),
	}
	if got := unreadTasks(msgs, tasks); len(got) != 1 {
		t.Fatalf("a read of a running task counted as a conclusion: %+v", got)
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
	// The finished task's output was already read and reported by the model.
	act.AppendMessage(testToolMessage("background", `{"op":"read","id":"bg5"}`,
		"build ok\ncursor 42, finished, resultReadAt 2026-12-31T01:02:03Z"))
	act.AppendMessage(testMessage(core.RoleAssistant, "打包成功，DMG 已生成"))

	f := newBackgroundFollow(a.Sessions, a.Log)
	defer f.close()
	f.note(sessionID, shell.BackgroundInfo{ID: "bg5", Label: "mygo build", State: "finished"})

	time.Sleep(300 * time.Millisecond)
	if bubbles := followBubbles(act); len(bubbles) != 0 {
		t.Fatalf("an already-concluded task still got a follow-up: %q", bubbles)
	}
}

// A hand-off that ended with "继续等" and no read of the finished output is
// exactly when the follow-up is wanted, and one bubble should cover every task.
func TestBackgroundFollowWakesHandoffSession(t *testing.T) {
	a, sessionID, act := newFollowSession(t)
	act.AppendMessage(testMessage(core.RoleAssistant, "构建刚开始 52 秒，继续等："))

	f := newBackgroundFollow(a.Sessions, a.Log)
	defer f.close()
	f.note(sessionID, shell.BackgroundInfo{ID: "bg2", Label: "mygo build", State: "finished"})
	f.note(sessionID, shell.BackgroundInfo{ID: "bg3", Label: "make build", State: "failed"})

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

// 只有打包/构建类后台任务结束才该被追问结论；sleep(timeout/killed) 和普通
// 命令的结束属于启动它们的那一轮，不该再产生「后台任务已结束」气泡。
func TestBackgroundFollowIgnoresNonPackagingTasks(t *testing.T) {
	f := newBackgroundFollow(nil, nil)
	defer f.close()
	f.note("ses_1", shell.BackgroundInfo{ID: "bg1", Kind: shell.TaskWait, Label: "sleep 180.0s", State: "timeout"})
	f.note("ses_1", shell.BackgroundInfo{ID: "bg2", Kind: shell.TaskWait, Label: "sleep 900.0s", State: "killed"})
	f.note("ses_1", shell.BackgroundInfo{ID: "bg3", Kind: shell.TaskWait, Label: "sleep 60.0s", State: "killed"})
	f.note("ses_1", shell.BackgroundInfo{ID: "bg4", Label: "cat notes.txt", State: "finished"})
	f.note("ses_1", shell.BackgroundInfo{ID: "bg5", Label: "grep -r TODO internal", State: "finished"})

	f.mu.Lock()
	pending := len(f.pending)
	f.mu.Unlock()
	if pending != 0 {
		t.Fatalf("a non-packaging task was queued for a follow-up: %d session(s)", pending)
	}
}

func TestIsPackagingTask(t *testing.T) {
	cases := []struct {
		in   shell.BackgroundInfo
		want bool
	}{
		{shell.BackgroundInfo{Kind: shell.TaskWait, Label: "sleep 180.0s"}, false},
		{shell.BackgroundInfo{Label: "cat notes.txt"}, false},
		{shell.BackgroundInfo{Label: "go test ./..."}, false},
		{shell.BackgroundInfo{Label: "npm run build"}, true},
		{shell.BackgroundInfo{Label: "./build-mygo.sh sidecar darwin/arm64"}, true},
		{shell.BackgroundInfo{Label: "mygo build -platform darwin/arm64"}, true},
		{shell.BackgroundInfo{Label: "xcodebuild -scheme Copher"}, true},
	}
	for _, c := range cases {
		if got := isPackagingTask(c.in); got != c.want {
			t.Fatalf("isPackagingTask(%q, kind=%q) = %v, want %v", c.in.Label, c.in.Kind, got, c.want)
		}
	}
}
