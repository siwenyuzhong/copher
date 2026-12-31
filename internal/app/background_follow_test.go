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
	// The directive is a wake-up, not something the person typed; without that
	// line the model can read it as a request to explain the task list.
	if !strings.Contains(directive, "不是用户新说的话") {
		t.Fatalf("the directive reads like a user message: %q", directive)
	}
	if !strings.Contains(directive, "op=\"read\"") {
		t.Fatalf("the directive does not say how to get the output: %q", directive)
	}
}

// Only a task that has actually ended is worth a follow-up. A running task and an
// empty snapshot are both what a mid-flight listing looks like.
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

// waitForFollowBubbles returns the automatic "后台任务已结束" messages the session
// has, waiting for the first one to appear.
func waitForFollowBubbles(t *testing.T, act *session.Actor) []string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var bubbles []string
		for _, m := range act.Messages() {
			if m.Role == core.RoleUser && strings.Contains(m.Text(), "后台任务已结束") {
				bubbles = append(bubbles, m.Text())
			}
		}
		if len(bubbles) > 0 {
			return bubbles
		}
		if time.Now().After(deadline) {
			t.Fatal("the finished background task never started a turn in the quiet session")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The whole point of the follow-up: a session that has gone idle beside a
// finished background task gets a new turn on its own, with the task named in the
// transcript the person reads.
func TestBackgroundFollowWakesQuietSession(t *testing.T) {
	a, sessionID, act := newFollowSession(t)
	f := newBackgroundFollow(a.Sessions, a.Log)
	f.note(sessionID, shell.BackgroundInfo{ID: "bg7", Label: "mygo build", State: "finished"})
	// deliver is what the debounce timer runs; calling it directly keeps the test
	// from sleeping through the delay it exists to enforce in production.
	f.deliver(sessionID)

	bubbles := waitForFollowBubbles(t, act)
	if !strings.Contains(bubbles[0], "bg7") {
		t.Fatalf("bubble = %q, want it to name the task", bubbles[0])
	}
}

// Tasks that finish together, or while the same turn is running, must be asked
// about in one message. One bubble per task is the "排队" stack a burst of
// background commands used to leave in the conversation.
func TestBackgroundFollowAsksAboutTasksInOneMessage(t *testing.T) {
	a, sessionID, act := newFollowSession(t)
	f := newBackgroundFollow(a.Sessions, a.Log)
	f.note(sessionID, shell.BackgroundInfo{ID: "bg2", Label: "mygo build", State: "finished"})
	f.note(sessionID, shell.BackgroundInfo{ID: "bg3", Label: "make test", State: "failed"})
	f.deliver(sessionID)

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
