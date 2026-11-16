package agent_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/undo"
)

// The tool Env is where a new capability either reaches the session or does not:
// a todo list that is not wired to the store is a string the model typed and
// nobody kept. These turns run the real loop with the wiring app.New does.

func TestTodoTurnPersistsAndPublishes(t *testing.T) {
	h := newHarness(t)
	h.eng.SetTasks(h.st)
	ctx := context.Background()

	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := startCollect(a)
	if c == nil {
		t.Fatal("subscribe")
	}

	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] todo {"action":"create","subject":"step one","description":"what done means"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}

	tasks, err := h.st.ListTasks(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want one", tasks)
	}
	if tasks[0].Subject != "step one" || tasks[0].Status != core.TaskPending || tasks[0].SessionID != meta.ID {
		t.Fatalf("task = %+v", tasks[0])
	}
	if !c.has(core.EvTaskUpdated) {
		t.Fatalf("no task.updated on the bus: %v", c.types())
	}

	// A reload reads from the table, so the list survives the process rather than
	// living in the transcript.
	h.mgr.Close()
	mgr2 := session.NewManager(h.st, h.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	mgr2.SetRunner(h.eng)
	defer mgr2.Close()
	a2, err := mgr2.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a2.Prompt(ctx, core.Prompt{Text: `[[tool]] todo {"action":"update","taskId":"` + tasks[0].ID + `","status":"done"}`}); err != nil {
		t.Fatal(err)
	}
	rctx, rcancel := context.WithTimeout(ctx, 30*time.Second)
	defer rcancel()
	if err := a2.WaitIdle(rctx); err != nil {
		t.Fatal(err)
	}
	tasks, err = h.st.ListTasks(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Status != core.TaskDone {
		t.Fatalf("after reload = %+v", tasks)
	}
}

func TestMultiEditIsOneUndoGroup(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("alpha beta gamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := undo.New(h.st, h.cfg)
	h.eng.SetUndo(j)
	h.mgr.SetUndo(j)

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "multi", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	text := `[[tool]] multi_edit {"path":"a.txt","edits":[{"oldString":"alpha","newString":"ONE"},{"oldString":"gamma","newString":"THREE"}]}`
	if err := a.Prompt(ctx, core.Prompt{Text: text}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := readStr(t, p); got != "ONE beta THREE\n" {
		t.Fatalf("the turn did not apply both edits: %q", got)
	}

	groups, files, err := h.st.UndoCount(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if groups != 1 || files != 1 {
		t.Fatalf("undo journal = %d groups / %d files, want 1/1 for one multi_edit", groups, files)
	}
	res, err := a.Undo(wctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 {
		t.Fatalf("undo reverted %d files", len(res.Files))
	}
	if got := readStr(t, p); got != "alpha beta gamma\n" {
		t.Fatalf("undo left %q", got)
	}
}
