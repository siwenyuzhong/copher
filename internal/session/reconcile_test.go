package session_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

func restart(t *testing.T, e *env) *session.Manager {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := session.NewManager(e.st, e.cfg, log)
	t.Cleanup(mgr.Close)
	return mgr
}

func findMessage(t *testing.T, msgs []*core.Message, id string) *core.Message {
	t.Helper()
	for _, m := range msgs {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("message %q not found", id)
	return nil
}

func findPart(t *testing.T, parts []*core.Part, id string) *core.Part {
	t.Helper()
	for _, p := range parts {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("part %q not found", id)
	return nil
}

func messagePointers(ms []core.Message) []*core.Message {
	out := make([]*core.Message, len(ms))
	for i := range ms {
		out[i] = &ms[i]
	}
	return out
}

// A killed process leaves the transcript claiming a turn is still happening. The
// assertion is made against the store as well as the actor: an in-memory cleanup that
// never reached the projection would leave every other reader of that session staring
// at a spinner nobody can dismiss.
func TestReconcileClosesATurnLeftOpenByACrash(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)
	a.SetStatus(core.StatusRunning)
	a.AppendMessage(&core.Message{
		ID:    "u1",
		Role:  core.RoleUser,
		Parts: []*core.Part{{ID: "u1p", Type: "text", Text: "rename the module"}},
	})
	a.AppendMessage(&core.Message{
		ID:   "a1",
		Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: "a1t", Type: "text", Text: "let me edit", State: core.StateStreaming},
			{ID: "a1c", Type: "tool", Tool: &core.ToolPart{
				CallID: "call-1", Name: "edit", State: core.StateRunning,
				StartedAt: time.Now().UTC().Add(-time.Minute),
			}},
			// The other half of a cut-in-flight wave: a call whose arguments were
			// complete, which was waiting behind the one above. Nothing will ever
			// start it, so leaving it queued is a row that reads "待执行" forever.
			{ID: "a1q", Type: "tool", Tool: &core.ToolPart{
				CallID: "call-2", Name: "shell", State: core.StateQueued,
			}},
			// A call that had already returned must survive the cleanup untouched:
			// reconciliation closes what was open, not what the record says happened.
			{ID: "a1d", Type: "tool", Tool: &core.ToolPart{
				CallID: "call-3", Name: "read", State: core.StateDone,
				StartedAt: time.Now().UTC().Add(-2 * time.Minute),
				EndedAt:   time.Now().UTC().Add(-110 * time.Second),
			}},
		},
	})

	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Meta().Status; got != core.StatusIdle {
		t.Errorf("recovered status = %q, want %q", got, core.StatusIdle)
	}
	if got, err := e.st.GetSession(ctx, a.ID()); err != nil {
		t.Fatal(err)
	} else if got.Status != core.StatusIdle {
		t.Errorf("persisted status = %q, want %q", got.Status, core.StatusIdle)
	}

	stored, err := e.st.Messages(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct {
		name string
		msgs []*core.Message
	}{{"actor", b.Messages()}, {"store", messagePointers(stored)}} {
		assistant := findMessage(t, source.msgs, "a1")
		if assistant.CompletedAt.IsZero() {
			t.Errorf("%s: interrupted turn has no completion time", source.name)
		}
		if assistant.Error != session.InterruptedNote {
			t.Errorf("%s: turn error = %q, want %q", source.name, assistant.Error, session.InterruptedNote)
		}
		streamed := findPart(t, assistant.Parts, "a1t")
		if streamed.State != core.StateError {
			t.Errorf("%s: half-streamed text part left in %q", source.name, streamed.State)
		}
		tool := findPart(t, assistant.Parts, "a1c").Tool
		if tool == nil {
			t.Fatalf("%s: tool part lost its tool", source.name)
		}
		if tool.State != core.StateError || tool.Error != session.InterruptedNote {
			t.Errorf("%s: tool part = %q/%q, want error with the interruption recorded", source.name, tool.State, tool.Error)
		}
		if tool.EndedAt.IsZero() {
			t.Errorf("%s: interrupted tool call never ended", source.name)
		}
		queued := findPart(t, assistant.Parts, "a1q").Tool
		if queued == nil {
			t.Fatalf("%s: the queued tool part lost its tool", source.name)
		}
		if queued.State != core.StateError {
			t.Errorf("%s: a call left waiting its wave recovered as %q — nobody is left to start it",
				source.name, queued.State)
		}
		if !queued.StartedAt.IsZero() {
			t.Errorf("%s: the queued call gained a start time %v it never had", source.name, queued.StartedAt)
		}
		finished := findPart(t, assistant.Parts, "a1d").Tool
		if finished.State != core.StateDone || finished.Error != "" {
			t.Errorf("%s: a call that had returned was rewritten as %q/%q",
				source.name, finished.State, finished.Error)
		}
	}

	events, err := e.st.Events(ctx, a.ID(), 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	noticed := false
	for _, ev := range events {
		if ev.Type == core.EvNotice {
			noticed = true
		}
	}
	if !noticed {
		t.Error("no notice event: a reader of the log cannot tell the turn was cut short")
	}
}

// Recovery must not invent a story about work that finished normally.
func TestReconcileLeavesAFinishedSessionAlone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)
	a.AppendMessage(&core.Message{
		ID:          "a2",
		Role:        core.RoleAssistant,
		CompletedAt: time.Now().UTC(),
		Parts: []*core.Part{{ID: "a2c", Type: "tool", Tool: &core.ToolPart{
			CallID: "c2", Name: "read", State: core.StateDone, Output: "ok",
		}}},
	})
	before, err := e.st.Events(ctx, a.ID(), 0, 500)
	if err != nil {
		t.Fatal(err)
	}

	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Meta().Status; got != core.StatusIdle {
		t.Errorf("status = %q, want %q", got, core.StatusIdle)
	}
	part := findPart(t, findMessage(t, b.Messages(), "a2").Parts, "a2c")
	if part.State != "" || part.Tool.State != core.StateDone {
		t.Errorf("finished tool part rewritten to %q/%q", part.State, part.Tool.State)
	}
	after, err := e.st.Events(ctx, a.ID(), 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("event count grew from %d to %d on a session with nothing to recover", len(before), len(after))
	}
}

// A step left at in_progress is the same lie as a half-streamed message: the
// desktop draws it with a spinner next to the notice that says the process
// ended, and nothing will ever dismiss it. Reconcile sends it back to pending
// — unfinished work, nothing in flight — and says so in the event log.
func TestReconcileClosesStaleTasks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)
	a.SetStatus(core.StatusRunning)
	a.AppendMessage(&core.Message{
		ID:    "a3",
		Role:  core.RoleAssistant,
		Parts: []*core.Part{{ID: "a3t", Type: "text", Text: "half an answer", State: core.StateStreaming}},
	})
	for _, tk := range []core.Task{
		{ID: "t1", SessionID: a.ID(), Subject: "done step", Status: core.TaskDone, Position: 0},
		{ID: "t2", SessionID: a.ID(), Subject: "step the crash froze mid-run", Status: core.TaskDoing, Position: 1},
		{ID: "t3", SessionID: a.ID(), Subject: "waiting step", Status: core.TaskPending, Position: 2},
	} {
		if err := e.st.SaveTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := restart(t, e).Get(ctx, a.ID()); err != nil {
		t.Fatal(err)
	}
	tasks, err := e.st.ListTasks(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 3 {
		t.Fatalf("tasks = %d, want 3", len(tasks))
	}
	for _, tk := range tasks {
		switch tk.ID {
		case "t1":
			if tk.Status != core.TaskDone {
				t.Errorf("a finished task was rewritten to %q", tk.Status)
			}
		case "t2":
			if tk.Status != core.TaskPending {
				t.Errorf("the in-flight task stayed %q — clients spin on it forever", tk.Status)
			}
		case "t3":
			if tk.Status != core.TaskPending {
				t.Errorf("untouched task = %q, want pending", tk.Status)
			}
		}
	}
	events, err := e.st.Events(ctx, a.ID(), 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	said := false
	for _, ev := range events {
		if ev.Type == core.EvTaskUpdated {
			said = true
		}
	}
	if !said {
		t.Error("no task.updated event: a live client never learns the spinner can stop")
	}
}

func TestPresentationGroupSurvivesPersistenceAndFork(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	meta, err := e.mgr.Create(ctx, session.CreateInput{
		Title: "[wake] fixture", ProjectID: "prj_shared", GroupID: "ambient:wake",
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := e.st.GetSession(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.GroupID != "ambient:wake" || stored.ProjectID != "prj_shared" {
		t.Fatalf("stored grouping/permission identity = %q/%q", stored.GroupID, stored.ProjectID)
	}
	reopened, err := restart(t, e).Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Meta().GroupID; got != "ambient:wake" {
		t.Fatalf("reopened group = %q", got)
	}
	forked, err := e.mgr.Fork(ctx, meta.ID, session.ForkInput{})
	if err != nil {
		t.Fatal(err)
	}
	if forked.GroupID != "ambient:wake" || forked.ProjectID != "prj_shared" {
		t.Fatalf("forked grouping/permission identity = %q/%q", forked.GroupID, forked.ProjectID)
	}
}
