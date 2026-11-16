package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/undo"
)

// Reporting the "edit" action is what makes a deletion undoable, and this is the
// test that proves the claim: the real tool runs through the real turn loop and
// /undo brings the file back with its content and its permissions.
func TestDeleteFileIsUndoable(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "gone.txt")
	if err := os.WriteFile(p, []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := undo.New(h.st, h.cfg)
	h.eng.SetUndo(j)
	h.mgr.SetUndo(j)

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "delete", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] delete_file {"path":"gone.txt"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("the turn did not delete the file: %v", err)
	}

	res, err := a.Undo(wctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 {
		t.Fatalf("undo reverted %d files", len(res.Files))
	}
	if got := readStr(t, p); got != "keep me\n" {
		t.Fatalf("undo restored %q", got)
	}
	if st, err := os.Stat(p); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0o600 {
		t.Fatalf("undo restored mode %v, want -rw-------", st.Mode().Perm())
	}

	if _, err := a.Redo(wctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("redo did not delete it again")
	}
}

// A move is journaled at both ends, so /undo puts the file back where it came
// from instead of leaving a copy in the destination and a hole at the source.
func TestMoveFileIsUndoable(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	dst := filepath.Join(dir, "nested", "b.txt")
	if err := os.WriteFile(src, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := undo.New(h.st, h.cfg)
	h.eng.SetUndo(j)
	h.mgr.SetUndo(j)

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "move", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] move_file {"path":"a.txt","to":"nested/b.txt"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := readStr(t, dst); got != "alpha\n" {
		t.Fatalf("the turn did not move the file: %q", got)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("the source survived the move")
	}
	groups, files, err := h.st.UndoCount(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if groups != 1 || files != 2 {
		t.Fatalf("undo journal = %d groups / %d files, want 1/2 for one move", groups, files)
	}

	res, err := a.Undo(wctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("undo reverted %d files", len(res.Files))
	}
	if got := readStr(t, src); got != "alpha\n" {
		t.Fatalf("undo did not restore the source: %q", got)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("undo left the destination behind: %v", err)
	}
}

// Plan mode's hard deny covers the edit action, and delete_file reports that
// action, so a planning agent cannot remove a file by asking nicely.
func TestPlanModeDeniesDeleteFile(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "gone.txt")
	if err := os.WriteFile(p, []byte("stay\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The turn ends by proposing a plan, which is a question; refusing it is what
	// lets the test wait for the turn instead of for a user who will never answer.
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision { return core.DecisionReject })
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "plan", Location: dir, Mode: core.ModePlan})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] delete_file {"path":"gone.txt"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := readStr(t, p); got != "stay\n" {
		t.Fatalf("plan mode let a file be deleted: %q", got)
	}
	// The refusal has to reach the model as the tool's error, not just as a quiet
	// no-op: a turn that believes it deleted the file keeps planning on that lie.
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
	groups, _, err := h.st.UndoCount(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if groups != 0 {
		t.Fatalf("a denied call still journalled %d groups", groups)
	}
}
