package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/shell"
	"copher/internal/testenv"
)

// The background tool reports the shell action, which is what puts it behind plan
// mode's hard deny: a planning agent is meant to read the repository, not to leave a
// server running in it. The deny has to happen before anything is launched, since a
// "denied" answer that still started the process would be a denial in name only.
func TestPlanModeDeniesBackgroundTool(t *testing.T) {
	h := newHarness(t)
	backgrounds := shell.NewBackgrounds()
	h.eng.SetBackgrounds(backgrounds)
	t.Cleanup(func() { backgrounds.RemoveAll() })
	// The turn ends by proposing a plan, which is a question; refusing it is what
	// lets the test wait for the turn instead of for a user who will never answer.
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision { return core.DecisionReject })
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "plan", Location: t.TempDir(), Mode: core.ModePlan})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Listing is the read-only half of the tool, and it is denied for the same reason
	// as killing: both are doors onto processes.
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] background {"op":"list"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := backgrounds.Count(); got != 0 {
		t.Fatalf("the denied turn still started %d commands", got)
	}
	// The refusal has to reach the model as the tool's error, not as a quiet empty
	// listing: a planning agent that reads "(none)" will plan around servers it is
	// simply not allowed to see.
	var tp *core.ToolPart
	for _, m := range a.Messages() {
		for _, part := range m.Parts {
			if part.Tool != nil {
				tp = part.Tool
			}
		}
	}
	if tp == nil {
		t.Fatal("no tool part")
	}
	if tp.State != core.StateError || !strings.Contains(tp.Error, "permission denied by policy") {
		t.Fatalf("the gate did not report the denial: %+v", tp)
	}
}

func TestBackgroundSleepOutlivesItsTurn(t *testing.T) {
	h := newHarness(t)
	backgrounds := shell.NewBackgrounds()
	h.eng.SetBackgrounds(backgrounds)
	t.Cleanup(func() { backgrounds.RemoveAll() })
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "bg sleep", Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] sleep {"seconds":60}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("the long wait kept the turn busy: %v", err)
	}
	list := backgrounds.List(meta.ID)
	if len(list) != 1 || list[0].State() != shell.BgRunning {
		t.Fatalf("background waits = %+v", list)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] background {"op":"read","id":"` + list[0].ID + `"}`}); err != nil {
		t.Fatal(err)
	}
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	var output string
	for _, m := range a.Messages() {
		for _, part := range m.Parts {
			if part.Tool != nil && part.Tool.Name == "background" {
				output = part.Tool.Output
			}
		}
	}
	if !strings.Contains(output, "Still running") {
		t.Fatalf("the next turn could not inspect the wait: %q", output)
	}
}

// A detached command outlives the turn that started it, and the conversation that
// owns it is what keeps it reachable: ending a turn must not stop it, and dropping
// the conversation must.
func TestBackgroundCommandOutlivesItsTurn(t *testing.T) {
	testenv.NotOn(t, "windows", "the POSIX background shell end to end")
	h := newHarness(t)
	backgrounds := shell.NewBackgrounds()
	h.eng.SetBackgrounds(backgrounds)
	t.Cleanup(func() { backgrounds.RemoveAll() })
	// The reaper is what the app installs; a test harness that leaves it out would
	// quietly keep the command alive no matter what the manager did.
	h.mgr.SetProcessReaper(func(scope string) { backgrounds.RemoveScope(scope) })
	// A detached command is a shell action, and the default mode asks before one
	// runs; answering for the user is this test's business, not its subject.
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision { return core.DecisionOnce })
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "bg", Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] shell {"command":"sleep 20; echo too-late","background":true,"timeout":60000}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	list := backgrounds.List(meta.ID)
	if len(list) != 1 {
		t.Fatalf("the registry holds %d commands for this conversation", len(list))
	}
	if list[0].State() != shell.BgRunning {
		t.Fatalf("the command ended with the turn that started it: %q", list[0].ID)
	}
	// The next turn reaches the same command by the name the first one was given,
	// which is the whole point of the registry.
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] background {"op":"read","id":"` + list[0].ID + `"}`}); err != nil {
		t.Fatal(err)
	}
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	var tp *core.ToolPart
	for _, m := range a.Messages() {
		for _, part := range m.Parts {
			if part.Tool != nil && part.Tool.Name == "background" {
				tp = part.Tool
			}
		}
	}
	if tp == nil {
		t.Fatal("the second turn never called the background tool")
	}
	if tp.State != core.StateDone || !strings.Contains(tp.Output, "Still running") {
		t.Fatalf("read of a live command = %+v", tp)
	}
	// Deleting the conversation is where it has to stop: a server left behind by a
	// chat that no longer exists has no handle anybody can reach.
	if err := h.mgr.Delete(ctx, meta.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for backgrounds.Count() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the command survived its conversation being deleted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if list[0].Kind() != shell.ExitKilled {
		t.Fatalf("kind = %v, want the delete to be reported as a kill", list[0].Kind())
	}
}
