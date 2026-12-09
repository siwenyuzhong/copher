package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"copher/internal/core"
)

// fakeTasks is the minimal TaskStore a unit test needs. It assigns the position
// on insert and keeps it on update, the way the SQLite implementation does, so
// a caller-provided position is never honoured.
type fakeTasks struct {
	saved []core.Task
	byID  map[string]core.Task
	order []string
}

func newFakeTasks() *fakeTasks {
	return &fakeTasks{byID: map[string]core.Task{}}
}

func (f *fakeTasks) SaveTask(_ context.Context, t core.Task) error {
	if old, ok := f.byID[t.ID]; ok {
		t.Position = old.Position
	} else {
		last := 0
		for _, in := range f.byID {
			if in.Position > last {
				last = in.Position
			}
		}
		t.Position = last + 1
		f.order = append(f.order, t.ID)
	}
	f.byID[t.ID] = t
	f.saved = append(f.saved, t)
	return nil
}

func (f *fakeTasks) ListTasks(_ context.Context, _ string) ([]core.Task, error) {
	var out []core.Task
	for _, id := range f.order {
		out = append(out, f.byID[id])
	}
	return out, nil
}

func (f *fakeTasks) DeleteTask(_ context.Context, _, taskID string) error {
	if _, ok := f.byID[taskID]; !ok {
		return fmt.Errorf("no task %s", taskID)
	}
	delete(f.byID, taskID)
	kept := f.order[:0]
	for _, id := range f.order {
		if id != taskID {
			kept = append(kept, id)
		}
	}
	f.order = kept
	return nil
}

func todoCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return (Todo{}).Execute(context.Background(), env, raw)
}

func TestTodoCreateUpdateList(t *testing.T) {
	store := newFakeTasks()
	var events []any
	env := &Env{
		SessionID: "ses_1",
		Tasks:     store,
		Save:      func(_ string, data any) { events = append(events, data) },
	}

	res, err := todoCall(t, env, map[string]any{"action": "create", "subject": "Write the parser", "description": "handles nested calls"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	first := store.saved[0]
	if first.Status != core.TaskPending || first.Position != 1 || first.SessionID != "ses_1" {
		t.Fatalf("task = %+v", first)
	}
	if !strings.Contains(res.Output, first.ID) {
		t.Fatalf("output must hand the id back to the model: %q", res.Output)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want one task.updated", len(events))
	}

	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "Write the tests"}); err != nil {
		t.Fatalf("create 2: %v", err)
	}
	if store.saved[1].Position != 2 {
		t.Fatalf("second position = %d", store.saved[1].Position)
	}

	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": first.ID, "status": core.TaskDone}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if store.byID[first.ID].Subject != "Write the parser" {
		t.Fatalf("update dropped the subject: %+v", store.byID[first.ID])
	}

	list, err := todoCall(t, env, map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(list.Output, "[done]") || !strings.Contains(list.Output, "1 of 2 done") {
		t.Fatalf("list = %q", list.Output)
	}
	// A read must not write or publish: three saves and three events are exactly
	// the two creates and the one update above.
	if len(store.saved) != 3 || len(events) != 3 {
		t.Fatalf("list changed state: saves=%d events=%d", len(store.saved), len(events))
	}
}

func TestTodoRejectsBadCalls(t *testing.T) {
	env := &Env{SessionID: "ses_1", Tasks: newFakeTasks()}
	if _, err := todoCall(t, env, map[string]any{"action": "create"}); err == nil {
		t.Fatal("create without a subject must fail")
	}
	if _, err := todoCall(t, env, map[string]any{"action": "fly"}); err == nil {
		t.Fatal("unknown action must fail")
	}
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": "nope", "status": "done"}); err == nil {
		t.Fatal("updating a task that is not there must fail")
	}
	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "x", "status": "half_done"}); err == nil {
		t.Fatal("unknown status must fail")
	}
	if _, err := todoCall(t, &Env{SessionID: "ses_1"}, map[string]any{"action": "list"}); err == nil {
		t.Fatal("a session with no task store must say so")
	}
}

func TestTodoAuthorizationAndBatching(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"action": "create", "subject": "x"})
	if err != nil {
		t.Fatal(err)
	}
	action, resources, err := (Todo{}).Authorize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if action != "todo" || resources[0] != "todo:create" {
		t.Fatalf("action=%q resources=%v", action, resources)
	}
	// The list is the agent's own state, so it must not be serialised with file
	// writes or land in an undo group.
	if (Todo{}).Mutating() {
		t.Fatal("todo must not be marked mutating")
	}
}

// One event has to mean the same thing whichever publisher sent it: the todo tool
// sends a single step, the turn-end settlement sends the batch it closed. A client
// decodes both through the same upsert, so each event names its step in the list
// form as well — otherwise the two shapes would have to be special-cased on the
// client, and the one that forgets it drops the update.
func TestTodoEventCarriesTheListForm(t *testing.T) {
	store := newFakeTasks()
	var payloads []map[string]any
	env := &Env{
		SessionID: "ses_1",
		Tasks:     store,
		Save: func(_ string, data any) {
			m, _ := data.(map[string]any)
			payloads = append(payloads, m)
		},
	}
	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "Write the parser"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(payloads) != 1 {
		t.Fatalf("payloads = %d, want 1", len(payloads))
	}
	list, ok := payloads[0]["tasks"].([]core.Task)
	if !ok || len(list) != 1 || list[0].ID != store.saved[0].ID {
		t.Fatalf("tasks = %#v, want the created step in the list form", payloads[0]["tasks"])
	}
	single, _ := payloads[0]["task"].(core.Task)
	if single.ID != list[0].ID {
		t.Fatalf("the two forms name different steps: %q vs %q", single.ID, list[0].ID)
	}
}

func TestTodoBlockersRoundTripAndRender(t *testing.T) {
	store := newFakeTasks()
	env := &Env{SessionID: "ses_1", Tasks: store}

	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "Set up the lexer"}); err != nil {
		t.Fatalf("create lexer: %v", err)
	}
	lexer := store.saved[0].ID

	res, err := todoCall(t, env, map[string]any{
		"action": "create", "subject": "Write the parser",
		// Repeats and blanks are what a model types by hand; the stored list is
		// the clean one so every later read is not noisier than the fact.
		"blockedBy": []string{lexer, lexer, " ", "  "},
	})
	if err != nil {
		t.Fatalf("create parser: %v", err)
	}
	parser := store.saved[1]
	if len(parser.BlockedBy) != 1 || parser.BlockedBy[0] != lexer {
		t.Fatalf("blockedBy = %v, want the one real id once", parser.BlockedBy)
	}
	if !strings.Contains(res.Output, "blocked by "+lexer+": Set up the lexer") {
		t.Fatalf("a blocked step must name what blocks it: %q", res.Output)
	}

	// The step the list reports as ready is the one a next call can start.
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": lexer, "status": core.TaskDone}); err != nil {
		t.Fatalf("done lexer: %v", err)
	}
	list, err := todoCall(t, env, map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(list.Output, "(ready)") {
		t.Fatalf("a step whose blockers are all done reads as ready: %q", list.Output)
	}
	// A finished step is finished; annotating it with what it once waited on would
	// only make the list harder to read.
	for _, line := range strings.Split(list.Output, "\n") {
		if strings.Contains(line, "[done] Set up the lexer") && strings.Contains(line, "blocked by") {
			t.Fatalf("a done step must not be annotated with its old blockers: %q", line)
		}
	}
}

func TestTodoRejectsImpossibleGraphs(t *testing.T) {
	store := newFakeTasks()
	env := &Env{SessionID: "ses_1", Tasks: store}
	for _, subject := range []string{"a", "b"} {
		if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": subject}); err != nil {
			t.Fatalf("create %s: %v", subject, err)
		}
	}
	a, b := store.saved[0].ID, store.saved[1].ID

	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "c", "blockedBy": []string{"tsk_missing"}}); err == nil {
		t.Fatal("blocking on an id that is not in the list must fail")
	}
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": a, "blockedBy": []string{a}}); err == nil {
		t.Fatal("a step cannot wait on itself")
	}
	// a already waits on nothing; make a wait on b, then try to make b wait on a.
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": a, "blockedBy": []string{b}}); err != nil {
		t.Fatalf("a waits on b: %v", err)
	}
	res, err := todoCall(t, env, map[string]any{"action": "update", "taskId": b, "blockedBy": []string{a}})
	if err == nil {
		t.Fatalf("a two-step ring has no first move, so it must be refused: %q", res.Output)
	}
	if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("the error must say why: %v", err)
	}
}

func TestTodoDoneRefusedWhileBlocked(t *testing.T) {
	store := newFakeTasks()
	env := &Env{SessionID: "ses_1", Tasks: store}
	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "migration"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	blocker := store.saved[0].ID
	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "backfill", "blockedBy": []string{blocker}}); err != nil {
		t.Fatalf("create blocked: %v", err)
	}
	backfill := store.saved[1].ID

	res, err := todoCall(t, env, map[string]any{"action": "update", "taskId": backfill, "status": core.TaskDone})
	if err == nil {
		t.Fatalf("finishing while a blocker is open reports work that is not done: %q", res.Output)
	}
	if !strings.Contains(err.Error(), blocker) || !strings.Contains(err.Error(), "migration") {
		t.Fatalf("the refusal must name the blocker so the fix is obvious: %v", err)
	}
	// The refusal left the step where it was.
	if store.byID[backfill].Status != core.TaskPending {
		t.Fatalf("refused update must not persist: %+v", store.byID[backfill])
	}

	// Skipping counts as finished for the purposes of the wait.
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": blocker, "status": core.TaskSkipped}); err != nil {
		t.Fatalf("skip: %v", err)
	}
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": backfill, "status": core.TaskDone}); err != nil {
		t.Fatalf("done after the blocker was skipped: %v", err)
	}
}

// Deleting a step has to remove it from the store, tell clients it is gone, and
// stop the rest of the list from waiting on a blocker that no longer exists.
func TestTodoDeleteRemovesStepAndItsBlockers(t *testing.T) {
	store := newFakeTasks()
	var events []any
	env := &Env{
		SessionID: "ses_1",
		Tasks:     store,
		Save:      func(_ string, data any) { events = append(events, data) },
	}
	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "duplicate"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	gone := store.saved[0].ID
	if _, err := todoCall(t, env, map[string]any{"action": "create", "subject": "real work", "blockedBy": []string{gone}}); err != nil {
		t.Fatalf("create blocked: %v", err)
	}
	waiter := store.saved[1].ID
	events = nil

	res, err := todoCall(t, env, map[string]any{"action": "delete", "taskId": gone})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if strings.Contains(res.Output, gone) && strings.Contains(res.Output, "waiting") {
		t.Fatalf("the deleted step is still listed as a blocker: %q", res.Output)
	}
	if _, ok := store.byID[gone]; ok {
		t.Fatalf("delete left the step in the store: %+v", store.byID[gone])
	}
	if len(store.byID[waiter].BlockedBy) != 0 {
		t.Fatalf("the waiter still points at the deleted step: %+v", store.byID[waiter].BlockedBy)
	}
	// The wait is gone with the blocker, so the step can now be finished.
	if _, err := todoCall(t, env, map[string]any{"action": "update", "taskId": waiter, "status": core.TaskDone}); err != nil {
		t.Fatalf("done after the blocker was deleted: %v", err)
	}

	var sawDelete, sawUpdated bool
	for _, e := range events {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if m["action"] == "delete" && m["taskID"] == gone {
			sawDelete = true
		}
		if t2, ok := m["task"].(core.Task); ok && t2.ID == waiter {
			sawUpdated = true
		}
	}
	if !sawDelete {
		t.Fatalf("clients are never told the step is gone, so it stays on screen: %#v", events)
	}
	if !sawUpdated {
		t.Fatalf("the rewritten waiter is never published: %#v", events)
	}

	// A second delete of the same id is an error, not a silent success.
	if _, err := todoCall(t, env, map[string]any{"action": "delete", "taskId": gone}); err == nil {
		t.Fatal("deleting an id that is already gone must report it")
	}
	// Missing taskId is refused rather than deleting something arbitrary.
	if _, err := todoCall(t, env, map[string]any{"action": "delete"}); err == nil {
		t.Fatal("delete without a taskId must be refused")
	}
}
