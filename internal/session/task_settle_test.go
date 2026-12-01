package session_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// fixedRunner ends a turn immediately with the error it was built with. The task
// settlement is decided by how the turn ended, so the runner only has to decide that.
type fixedRunner struct{ err error }

func (r fixedRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error { return r.err }

func seedTask(t *testing.T, e *env, sid, id, status string) {
	t.Helper()
	now := time.Now().UTC()
	if err := e.st.SaveTask(context.Background(), core.Task{
		ID: id, SessionID: sid, Subject: id, Status: status, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func taskStatus(t *testing.T, e *env, sid, id string) string {
	t.Helper()
	list, err := e.st.ListTasks(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.ID == id {
			return x.Status
		}
	}
	t.Fatalf("task %s not found", id)
	return ""
}

// waitTaskStatus tolerates the gap between the turn going idle and the settlement
// write landing: WaitIdle reads the run handle, which is cleared before the store is
// touched, so polling is the honest way to observe the durable result.
func waitTaskStatus(t *testing.T, e *env, sid, id, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if got := taskStatus(t, e, sid, id); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s stayed %q, want %q", id, taskStatus(t, e, sid, id), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func promptAndWait(t *testing.T, a *session.Actor) {
	t.Helper()
	ctx := context.Background()
	if err := a.Prompt(ctx, core.Prompt{ID: "p1", Text: "finish the list"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
}

// The reported bug: a turn answers normally, one step is still in_progress, and the
// list shows a loader beside an idle session forever. The turn's final answer is the
// work that step described, so the end of the turn closes it — and clients are told.
func TestTurnEndClosesStepsLeftInProgress(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(fixedRunner{})
	a := e.create(t, core.ModeDefault)
	seedTask(t, e, a.ID(), "t1", core.TaskDoing)
	seedTask(t, e, a.ID(), "t2", core.TaskPending)

	promptAndWait(t, a)

	waitTaskStatus(t, e, a.ID(), "t1", core.TaskDone)
	if got := taskStatus(t, e, a.ID(), "t2"); got != core.TaskPending {
		t.Fatalf("a step that was never started = %q, want pending", got)
	}

	events, err := e.st.Events(context.Background(), a.ID(), 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	published := false
	for _, ev := range events {
		if ev.Type != core.EvTaskUpdated {
			continue
		}
		data, _ := ev.Data.(map[string]any)
		task, _ := data["task"].(map[string]any)
		if task["id"] == "t1" && task["status"] == core.TaskDone {
			published = true
		}
	}
	if !published {
		t.Fatal("no task.updated event carried the settled step")
	}
}

// A stopped turn is not a finished one: the step stays open so the next turn (or the
// reader) can see where the work actually stands.
func TestInterruptedTurnLeavesStepsInProgress(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(fixedRunner{err: context.Canceled})
	a := e.create(t, core.ModeDefault)
	seedTask(t, e, a.ID(), "t1", core.TaskDoing)

	promptAndWait(t, a)

	if got := taskStatus(t, e, a.ID(), "t1"); got != core.TaskDoing {
		t.Fatalf("stopped turn's step = %q, want in_progress", got)
	}
}

func TestFailedTurnLeavesStepsInProgress(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(fixedRunner{err: errors.New("provider refused")})
	a := e.create(t, core.ModeDefault)
	seedTask(t, e, a.ID(), "t1", core.TaskDoing)

	promptAndWait(t, a)

	if got := taskStatus(t, e, a.ID(), "t1"); got != core.TaskDoing {
		t.Fatalf("failed turn's step = %q, want in_progress", got)
	}
}

func TestTurnOutcomeSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status string
		want   string
	}{
		{name: "completed", status: core.StatusIdle, want: core.TurnOutcomeCompleted},
		{name: "cancelled", err: context.Canceled, status: core.StatusIdle, want: core.TurnOutcomeCancelled},
		{name: "failed", err: errors.New("provider refused"), status: core.StatusError, want: core.TurnOutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.mgr.SetRunner(fixedRunner{err: tc.err})
			a := e.create(t, core.ModeDefault)
			promptAndWait(t, a)

			deadline := time.Now().Add(3 * time.Second)
			for {
				meta, err := e.st.GetSession(context.Background(), a.ID())
				if err != nil {
					t.Fatal(err)
				}
				if meta.LastTurnOutcome == tc.want {
					if meta.Status != tc.status {
						t.Fatalf("status = %q, want %q", meta.Status, tc.status)
					}
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("last turn outcome = %q, want %q", meta.LastTurnOutcome, tc.want)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}
