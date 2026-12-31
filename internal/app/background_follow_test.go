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

// The whole point of the follow-up: a session that has gone idle beside a
// finished background task gets a new turn on its own, with the task named in the
// transcript the person reads.
func TestBackgroundFollowWakesQuietSession(t *testing.T) {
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

	f := newBackgroundFollow(a.Sessions, a.Log)
	f.note(meta.ID, shell.BackgroundInfo{ID: "bg7", Label: "mygo build", State: "finished"})
	// deliver is what the debounce timer runs; calling it directly keeps the test
	// from sleeping through the delay it exists to enforce in production.
	f.deliver(meta.ID)

	deadline := time.Now().Add(15 * time.Second)
	for {
		for _, m := range act.Messages() {
			if m.Role == core.RoleUser && strings.Contains(m.Text(), "bg7") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the finished background task never started a turn in the quiet session")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
