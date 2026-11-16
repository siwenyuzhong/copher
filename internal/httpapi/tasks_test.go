package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

type tasksBody struct {
	Tasks []core.Task `json:"tasks"`
}

// The desktop panel opens a finished session and must show the plan as it stands
// now. Replaying task.updated events cannot promise that — the events endpoint
// returns one window and long sessions overflow it — so the route reads the
// store, the same source the CLI reads.
func TestSessionTasksServesDurableState(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "tenant-a", Project: "prj_a"},
			{Token: "tenant-b", Project: "prj_b"},
		}
	})
	mine := createSessionAs(a, "tenant-a")
	ctx := context.Background()
	for _, task := range []core.Task{
		{ID: "tsk_1", SessionID: mine.ID, Subject: "first step", Status: core.TaskDone, Position: 0},
		{ID: "tsk_2", SessionID: mine.ID, Subject: "second step", Status: core.TaskPending, Position: 1},
	} {
		if err := a.app.Store.SaveTask(ctx, task); err != nil {
			t.Fatalf("SaveTask: %v", err)
		}
	}

	var body tasksBody
	a.must(http.MethodGet, "/api/sessions/"+mine.ID+"/tasks", "tenant-a", nil, &body)
	if len(body.Tasks) != 2 {
		t.Fatalf("tasks returned %d items, want the 2 saved", len(body.Tasks))
	}
	if body.Tasks[0].ID != "tsk_1" || body.Tasks[0].Status != core.TaskDone {
		t.Fatalf("first task = %+v, want tsk_1 done", body.Tasks[0])
	}

	// The tenant line is the same boundary as the other session reads.
	if code, _ := a.call(http.MethodGet, "/api/sessions/"+mine.ID+"/tasks", "tenant-b", nil); code != http.StatusNotFound {
		t.Fatalf("another tenant reading the list -> %d, want 404", code)
	}
	if code, _ := a.call(http.MethodGet, "/api/sessions/nope/tasks", a.owner, nil); code != http.StatusNotFound {
		t.Fatalf("reading a session that was never created -> %d, want 404", code)
	}
	// A session without tasks is an empty list, not an error: the panel draws
	// "no tasks yet" rather than a failure toast.
	quiet := createSessionAs(a, "tenant-a")
	code, raw := a.call(http.MethodGet, "/api/sessions/"+quiet.ID+"/tasks", "tenant-a", nil)
	if code != http.StatusOK {
		t.Fatalf("empty list -> %d, want 200", code)
	}
	var empty tasksBody
	if err := json.Unmarshal(raw, &empty); err != nil {
		t.Fatalf("decoding empty list: %v", err)
	}
	if len(empty.Tasks) != 0 {
		t.Fatalf("quiet session returned %d tasks, want none", len(empty.Tasks))
	}
}
