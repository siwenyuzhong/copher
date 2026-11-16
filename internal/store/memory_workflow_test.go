package store

import (
	"context"
	"testing"
	"time"

	"copher/internal/memory"
	"copher/internal/workflow"
)

func TestMemoryRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	m := memory.Memory{
		ID: "mem_1", ProjectID: "prj_1", Scope: memory.ScopeProject,
		Kind: memory.KindDecision, Text: "use sqlite", Tags: []string{"storage"},
		Source: "ses_1",
	}
	if err := st.SaveMemory(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListMemories(ctx, "prj_1", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d notes", len(got))
	}
	n := got[0]
	if n.Text != "use sqlite" || n.Kind != memory.KindDecision || n.Source != "ses_1" {
		t.Fatalf("got %#v", n)
	}
	if len(n.Tags) != 1 || n.Tags[0] != "storage" {
		t.Fatalf("tags = %#v", n.Tags)
	}
	if n.CreatedAt.IsZero() || n.UpdatedAt.IsZero() {
		t.Fatalf("timestamps = %v %v", n.CreatedAt, n.UpdatedAt)
	}
}

func TestMemoryScopeFiltering(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	for _, m := range []memory.Memory{
		{ID: "mem_p1", ProjectID: "prj_1", Scope: memory.ScopeProject, Text: "one"},
		{ID: "mem_p2", ProjectID: "prj_2", Scope: memory.ScopeProject, Text: "two"},
		{ID: "mem_g", ProjectID: "prj_1", Scope: memory.ScopeGlobal, Text: "global"},
	} {
		if err := st.SaveMemory(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.ListMemories(ctx, "prj_1", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "mem_p1" {
		t.Fatalf("without globals: %#v", got)
	}
	got, err = st.ListMemories(ctx, "prj_1", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("with globals: %#v", got)
	}
	// A global note is visible from another project too.
	got, err = st.ListMemories(ctx, "prj_2", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("from prj_2: %#v", got)
	}
}

func TestMemoryLimitAndPinnedFirst(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	old := memory.Memory{ID: "mem_old", ProjectID: "prj", Text: "old"}
	if err := st.SaveMemory(ctx, old); err != nil {
		t.Fatal(err)
	}
	pinned := memory.Memory{ID: "mem_pin", ProjectID: "prj", Text: "pin", Pinned: true}
	if err := st.SaveMemory(ctx, pinned); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListMemories(ctx, "prj", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ID != "mem_pin" {
		t.Fatalf("first = %s, want the pinned note", got[0].ID)
	}
	got, err = st.ListMemories(ctx, "prj", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "mem_pin" {
		t.Fatalf("limited: %#v", got)
	}
}

func TestSaveMemoryUpdatesInPlace(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	m := memory.Memory{ID: "mem_1", ProjectID: "prj", Text: "first"}
	if err := st.SaveMemory(ctx, m); err != nil {
		t.Fatal(err)
	}
	first, _, err := st.MemoryByText(ctx, "prj", memory.ScopeProject, "first")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	m.Text = "second"
	if err := st.SaveMemory(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListMemories(ctx, "prj", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Text != "second" {
		t.Fatalf("got %#v", got)
	}
	if !got[0].CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("created_at moved: %v -> %v", first.CreatedAt, got[0].CreatedAt)
	}
	if !got[0].UpdatedAt.After(first.UpdatedAt) {
		t.Fatalf("updated_at did not move")
	}
}

func TestMemoryByTextAndDelete(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveMemory(ctx, memory.Memory{ID: "mem_1", ProjectID: "prj", Text: "same"}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.MemoryByText(ctx, "prj", memory.ScopeProject, "same")
	if err != nil || !ok || got.ID != "mem_1" {
		t.Fatalf("got %#v ok=%v err=%v", got, ok, err)
	}
	if _, ok, err := st.MemoryByText(ctx, "prj", memory.ScopeProject, "other"); err != nil || ok {
		t.Fatalf("unexpected hit: ok=%v err=%v", ok, err)
	}
	if err := st.DeleteMemory(ctx, "mem_1"); err != nil {
		t.Fatal(err)
	}
	notes, err := st.ListMemories(ctx, "prj", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Fatalf("delete left %#v", notes)
	}
	if err := st.DeleteMemory(ctx, "mem_missing"); err != nil {
		t.Fatalf("deleting a missing note errored: %v", err)
	}
}

func TestSaveMemoryRejectsInvalid(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveMemory(ctx, memory.Memory{ID: "mem_1", ProjectID: "prj", Text: "  "}); err == nil {
		t.Fatal("expected an error for empty text")
	}
	if err := st.SaveMemory(ctx, memory.Memory{ProjectID: "prj", Text: "x"}); err == nil {
		t.Fatal("expected an error for a missing id")
	}
}

func TestWorkflowRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	def := workflow.Definition{
		ID: "wf_1", ProjectID: "prj",
		Spec: workflow.Spec{
			Name:        "build",
			Description: "compile it",
			Steps: []workflow.Step{
				{ID: "a", Type: workflow.StepShell, Command: "go build ./..."},
				{ID: "b", Type: workflow.StepVerify, Command: "go test ./..."},
			},
		},
	}
	if err := st.SaveWorkflow(ctx, def); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetWorkflow(ctx, "wf_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Name != "build" || len(got.Spec.Steps) != 2 {
		t.Fatalf("got %#v", got)
	}
	// A name resolves too: that is how a person asks for a recipe.
	got, err = st.GetWorkflow(ctx, "build")
	if err != nil || got.ID != "wf_1" {
		t.Fatalf("by name: %#v %v", got, err)
	}
	if _, err := st.GetWorkflow(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSaveWorkflowUpsertAndList(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	def := workflow.Definition{ID: "wf_1", ProjectID: "prj", Spec: workflow.Spec{Name: "build"}}
	if err := st.SaveWorkflow(ctx, def); err != nil {
		t.Fatal(err)
	}
	first, err := st.GetWorkflow(ctx, "wf_1")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	def.Spec.Name = "build-v2"
	if err := st.SaveWorkflow(ctx, def); err != nil {
		t.Fatal(err)
	}
	defs, err := st.ListWorkflows(ctx, "prj")
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 1 || defs[0].Spec.Name != "build-v2" {
		t.Fatalf("got %#v", defs)
	}
	if !defs[0].CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("created_at moved")
	}
	other, err := st.ListWorkflows(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Fatalf("leaked across projects: %#v", other)
	}
	all, err := st.ListWorkflows(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("all = %#v", all)
	}
}

func TestSaveWorkflowRejectsBadDefinition(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveWorkflow(ctx, workflow.Definition{Spec: workflow.Spec{Name: "x"}}); err == nil {
		t.Fatal("expected an error for a missing id")
	}
	if err := st.SaveWorkflow(ctx, workflow.Definition{ID: "wf_1"}); err == nil {
		t.Fatal("expected an error for a missing name")
	}
}

func TestDeleteWorkflowKeepsRuns(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveWorkflow(ctx, workflow.Definition{ID: "wf_1", ProjectID: "prj", Spec: workflow.Spec{Name: "build"}}); err != nil {
		t.Fatal(err)
	}
	run := workflow.Run{ID: "wfr_1", WorkflowID: "wf_1", ProjectID: "prj", Name: "build", Status: workflow.RunOK}
	if err := st.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteWorkflow(ctx, "wf_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetWorkflow(ctx, "wf_1"); err != ErrNotFound {
		t.Fatalf("err = %v", err)
	}
	if _, err := st.GetWorkflowRun(ctx, "wfr_1"); err != nil {
		t.Fatalf("run vanished with its definition: %v", err)
	}
}

func TestWorkflowRunsRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	runs := []workflow.Run{
		{ID: "wfr_1", WorkflowID: "wf_1", ProjectID: "prj", Name: "build", Status: workflow.RunOK,
			Started: now, Steps: []workflow.StepResult{{ID: "a", Status: workflow.StepOK, Output: "ok"}}},
		{ID: "wfr_2", WorkflowID: "wf_1", ProjectID: "prj", Name: "build", Status: workflow.RunFailed,
			Started: now.Add(time.Second)},
		{ID: "wfr_3", WorkflowID: "wf_2", ProjectID: "prj", Name: "lint", Status: workflow.RunOK,
			Started: now.Add(2 * time.Second)},
	}
	for _, r := range runs {
		if err := st.SaveWorkflowRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.ListWorkflowRuns(ctx, "prj", "wf_1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "wfr_2" {
		t.Fatalf("got %#v", got)
	}
	if len(got[1].Steps) != 1 || got[1].Steps[0].Output != "ok" {
		t.Fatalf("steps did not survive: %#v", got[1])
	}
	got, err = st.ListWorkflowRuns(ctx, "prj", "wf_1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("limit ignored: %#v", got)
	}
	got, err = st.ListWorkflowRuns(ctx, "prj", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("all runs = %#v", got)
	}
	if _, err := st.GetWorkflowRun(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestSaveWorkflowRunUpsertsStatus(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	run := workflow.Run{ID: "wfr_1", ProjectID: "prj", Name: "build", Status: "running"}
	if err := st.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	run.Status = workflow.RunOK
	run.Finished = time.Now().UTC()
	if err := st.SaveWorkflowRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetWorkflowRun(ctx, "wfr_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != workflow.RunOK {
		t.Fatalf("status = %q", got.Status)
	}
}
