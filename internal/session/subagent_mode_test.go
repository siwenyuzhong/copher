package session_test

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// TestSubagentInheritsBypassMode is the reported bug: a parent in YOLO must spawn
// children that also stop asking. The child's runner asks about an edit; under an
// inherited bypass preset the policy answers that question itself, so the child
// finishes on its own. A child left in default would park on a person nobody sent.
func TestSubagentInheritsBypassMode(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(parkRunner{})
	parent, err := e.mgr.Create(context.Background(), session.CreateInput{
		Title: "p", Agent: "build", Mode: core.ModeBypass})
	if err != nil {
		t.Fatal(err)
	}
	if parent.Mode != core.ModeBypass {
		t.Fatalf("parent mode = %q, want %q", parent.Mode, core.ModeBypass)
	}

	type outcome struct {
		res core.SpawnResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := e.mgr.Spawn(context.Background(), parent, "general", "干活", core.SpawnOptions{
			OnDelta: func(d core.SubagentDelta) {
				if d.Kind == "waiting" {
					t.Errorf("YOLO child parked for a person: %+v", d)
				}
			},
		})
		done <- outcome{res, err}
	}()

	var childID string
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("spawn: %v", r.err)
		}
		childID = r.res.SessionID
	case <-time.After(5 * time.Second):
		t.Fatal("YOLO child never finished — it parked on a permission question")
	}
	a, err := e.mgr.Get(context.Background(), childID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Meta().Mode != core.ModeBypass {
		t.Fatalf("child mode = %q, want inherited %q", a.Meta().Mode, core.ModeBypass)
	}
}

// spawnAsker runs a child that asks about an edit and returns whether it finished
// without parking, plus the mode it actually ran under.
func spawnAsker(t *testing.T, e *env, parent core.Session, opts core.SpawnOptions) (string, bool) {
	t.Helper()
	type outcome struct {
		res core.SpawnResult
		err error
	}
	done := make(chan outcome, 1)
	parked := false
	opts.OnDelta = func(d core.SubagentDelta) {
		if d.Kind == "waiting" {
			parked = true
		}
	}
	go func() {
		res, err := e.mgr.Spawn(context.Background(), parent, "general", "干活", opts)
		done <- outcome{res, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("spawn: %v", r.err)
		}
		return r.res.SessionID, parked
	case <-time.After(5 * time.Second):
		t.Fatal("child never finished — it parked on a permission question")
		return "", true
	}
}

// The mode is usually picked after the session already exists (Shift+Tab on a live
// conversation), so inheritance must read the switched mode, not the created one.
func TestSubagentInheritsModeSetAfterCreate(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(parkRunner{})
	parent := parentSession(t, e) // created in default mode
	a, err := e.mgr.Get(context.Background(), parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetMode(context.Background(), core.ModeBypass); err != nil {
		t.Fatal(err)
	}
	id, parked := spawnAsker(t, e, a.Meta(), core.SpawnOptions{})
	if parked {
		t.Fatal("YOLO child asked despite the parent switching to bypass after create")
	}
	child, _ := e.mgr.Get(context.Background(), id)
	if child.Meta().Mode != core.ModeBypass {
		t.Fatalf("child mode = %q, want bypass", child.Meta().Mode)
	}
}

// An isolated child works in a private checkout but keeps the caller's mode.
func TestSubagentInheritsBypassWhenIsolated(t *testing.T) {
	e, repo := repoEnv(t)
	e.mgr.SetRunner(parkRunner{})
	parent, err := e.mgr.Create(context.Background(), session.CreateInput{
		Title: "p", Agent: "build", Mode: core.ModeBypass, Location: repo})
	if err != nil {
		t.Fatal(err)
	}
	id, parked := spawnAsker(t, e, parent, core.SpawnOptions{Isolate: true})
	if parked {
		t.Fatal("isolated YOLO child asked")
	}
	child, _ := e.mgr.Get(context.Background(), id)
	if child.Meta().Mode != core.ModeBypass {
		t.Fatalf("isolated child mode = %q, want bypass", child.Meta().Mode)
	}
}

// A fan-out shares the parent's mode across every sibling.
func TestSpawnAllInheritsBypass(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(parkRunner{})
	parent, err := e.mgr.Create(context.Background(), session.CreateInput{
		Title: "p", Agent: "build", Mode: core.ModeBypass})
	if err != nil {
		t.Fatal(err)
	}
	tasks := []core.SubagentTask{
		{Agent: "general", Prompt: "一"},
		{Agent: "general", Prompt: "二"},
	}
	out := e.mgr.SpawnAll(context.Background(), parent, tasks, core.SpawnOptions{}, 2)
	for i, o := range out {
		if o.Err != "" {
			t.Fatalf("task %d parked or failed under YOLO: %s", i, o.Err)
		}
		child, _ := e.mgr.Get(context.Background(), o.Result.SessionID)
		if child.Meta().Mode != core.ModeBypass {
			t.Fatalf("task %d child mode = %q, want bypass", i, child.Meta().Mode)
		}
	}
}
