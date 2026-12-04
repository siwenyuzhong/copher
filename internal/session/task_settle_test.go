package session_test

import (
	"context"
	"errors"
	"sync"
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
		// The settlement publishes the batch it closed, not one event per step. The
		// payload was round-tripped through JSON, so the list decodes as objects.
		data, _ := ev.Data.(map[string]any)
		list, _ := data["tasks"].([]any)
		for _, raw := range list {
			task, _ := raw.(map[string]any)
			if task["id"] == "t1" && task["status"] == core.TaskDone {
				published = true
			}
		}
	}
	if !published {
		t.Fatal("no task.updated event carried the settled step")
	}
}

// The order of the two events is the contract: a client reads "idle" as the moment
// the turn stopped, so the steps it closes have to be closed before that event
// reaches the wire. With the settlement behind the idle event, every normal turn
// ended in a window where the todo list still showed work in flight after the
// session had said it had stopped.
//
// session.idle is ephemeral, so this watches the live bus rather than the event log:
// the log holds the settlement but never the idle that follows it.
func TestStepsAreSettledBeforeTheIdleEvent(t *testing.T) {
	e := newEnv(t)
	e.mgr.SetRunner(fixedRunner{})
	a := e.create(t, core.ModeDefault)
	// Subscribe first and read it from its own goroutine: the bus never blocks a
	// publisher, so an event nobody is receiving at the moment it is published is
	// dropped. Draining after the turn is over would miss everything.
	//
	// The turn's last two events go through the actor's mailbox, so WaitIdle can
	// return before session.idle has been published. The reader is joined by a
	// short grace period after the idle is on the bus, not by a fixed sleep.
	sub, _, _ := a.Subscribe(0)
	defer a.Unsubscribe(sub)
	var mu sync.Mutex
	var live []core.Event
	idleSeen := make(chan struct{})
	var once sync.Once
	drained := make(chan struct{})
	go func() {
		for {
			select {
			case ev := <-sub.C:
				mu.Lock()
				live = append(live, ev)
				mu.Unlock()
				if ev.Type == core.EvSessionIdle {
					once.Do(func() { close(idleSeen) })
				}
			case <-drained:
				return
			}
		}
	}()
	seedTask(t, e, a.ID(), "t1", core.TaskDoing)
	seedTask(t, e, a.ID(), "t2", core.TaskDoing)

	promptAndWait(t, a)
	select {
	case <-idleSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("no session.idle reached the live stream")
	}
	// Let whatever was published in the same breath as the idle land too, then stop.
	time.Sleep(20 * time.Millisecond)
	close(drained)

	mu.Lock()
	defer mu.Unlock()
	idleAt, settledAt := -1, -1
	settled := 0
	for i, ev := range live {
		switch ev.Type {
		case core.EvSessionIdle:
			idleAt = i
		case core.EvTaskUpdated:
			data, _ := ev.Data.(map[string]any)
			// One event for the whole settlement, and it carries both steps. The
			// type switch is the point: this event reached the bus as a value, so the
			// batch is still []core.Task rather than the decoded []any a reader of the
			// event log gets. The client sees []any after JSON; this asserts on what
			// the actor published.
			list, _ := data["tasks"].([]core.Task)
			for _, task := range list {
				if task.Status == core.TaskDone {
					settled++
				}
			}
			if settledAt < 0 && len(list) > 0 {
				settledAt = i
			}
		}
	}
	if settled != 2 {
		t.Fatalf("settlement named %d steps done, want 2: %v", settled, live)
	}
	if idleAt < 0 {
		t.Fatalf("no session.idle on the live stream: %v", live)
	}
	if settledAt < 0 || settledAt > idleAt {
		t.Fatalf("settlement seq %d vs idle seq %d: the list must be closed before the session says it stopped", settledAt, idleAt)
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
