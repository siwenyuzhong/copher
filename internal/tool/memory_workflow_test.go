package tool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"copher/internal/memory"
	"copher/internal/workflow"
)

// fakeMemory is the minimal MemoryStore a tool test needs. It implements the same
// filtering the SQLite store does, because the tool's behaviour depends on it.
type fakeMemory struct {
	notes map[string]memory.Memory
	order []string
}

func newFakeMemory() *fakeMemory { return &fakeMemory{notes: map[string]memory.Memory{}} }

func (f *fakeMemory) SaveMemory(_ context.Context, m memory.Memory) error {
	if _, ok := f.notes[m.ID]; !ok {
		f.order = append(f.order, m.ID)
	}
	f.notes[m.ID] = m
	return nil
}

func (f *fakeMemory) ListMemories(_ context.Context, project string, includeGlobal bool, limit int) ([]memory.Memory, error) {
	var out []memory.Memory
	for _, id := range f.order {
		m := f.notes[id]
		if m.Scope == memory.ScopeProject && m.ProjectID != project {
			continue
		}
		if m.Scope == memory.ScopeGlobal && !includeGlobal {
			continue
		}
		out = append(out, m)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeMemory) MemoryByText(_ context.Context, project, scope, text string) (memory.Memory, bool, error) {
	for _, id := range f.order {
		m := f.notes[id]
		if m.ProjectID == project && m.Scope == scope && m.Text == text {
			return m, true, nil
		}
	}
	return memory.Memory{}, false, nil
}

func (f *fakeMemory) DeleteMemory(_ context.Context, id string) error {
	delete(f.notes, id)
	return nil
}

func memoryCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return (Memory{}).Execute(context.Background(), env, raw)
}

func TestMemoryAddListSearchForget(t *testing.T) {
	store := newFakeMemory()
	env := &Env{Memory: store, ProjectID: "prj", SessionID: "ses_1"}

	res, err := memoryCall(t, env, map[string]any{
		"action": "add", "text": "tests must run with -race", "kind": "preference",
		"tags": []string{"Testing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Remembered") {
		t.Fatalf("output = %q", res.Output)
	}

	res, err = memoryCall(t, env, map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "tests must run with -race") {
		t.Fatalf("list = %q", res.Output)
	}

	res, err = memoryCall(t, env, map[string]any{"action": "search", "query": "race"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "preference") {
		t.Fatalf("search = %q", res.Output)
	}

	// The id is the only handle a forget has.
	id := ""
	for _, m := range store.notes {
		id = m.ID
	}
	if _, err := memoryCall(t, env, map[string]any{"action": "forget", "memoryId": id}); err != nil {
		t.Fatal(err)
	}
	if len(store.notes) != 0 {
		t.Fatalf("forget left %#v", store.notes)
	}
}

func TestMemoryAddDedupesExactText(t *testing.T) {
	store := newFakeMemory()
	env := &Env{Memory: store, ProjectID: "prj"}
	if _, err := memoryCall(t, env, map[string]any{"action": "add", "text": "same fact"}); err != nil {
		t.Fatal(err)
	}
	res, err := memoryCall(t, env, map[string]any{"action": "add", "text": "same fact", "pinned": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Already remembered") {
		t.Fatalf("output = %q", res.Output)
	}
	if len(store.notes) != 1 {
		t.Fatalf("grew %d notes", len(store.notes))
	}
	for _, m := range store.notes {
		if !m.Pinned {
			t.Fatal("the second add's pin was lost")
		}
	}
}

func TestMemoryUpdate(t *testing.T) {
	store := newFakeMemory()
	env := &Env{Memory: store, ProjectID: "prj"}
	if _, err := memoryCall(t, env, map[string]any{"action": "add", "text": "old"}); err != nil {
		t.Fatal(err)
	}
	var id string
	for _, m := range store.notes {
		id = m.ID
	}
	if _, err := memoryCall(t, env, map[string]any{
		"action": "update", "memoryId": id, "text": "new", "kind": "decision",
	}); err != nil {
		t.Fatal(err)
	}
	got := store.notes[id]
	if got.Text != "new" || got.Kind != memory.KindDecision {
		t.Fatalf("got %#v", got)
	}
}

func TestMemoryRequiresStore(t *testing.T) {
	if _, err := memoryCall(t, &Env{}, map[string]any{"action": "list"}); err == nil {
		t.Fatal("expected an error without a store")
	}
}

func TestMemoryRejectsUnknownAction(t *testing.T) {
	if _, _, err := (Memory{}).Authorize(json.RawMessage(`{"action":"steal"}`)); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := memoryCall(t, &Env{Memory: newFakeMemory()}, map[string]any{"action": "steal"}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestMemorySearchNeedsQuery(t *testing.T) {
	env := &Env{Memory: newFakeMemory(), ProjectID: "prj"}
	if _, err := memoryCall(t, env, map[string]any{"action": "search"}); err == nil {
		t.Fatal("expected an error")
	}
}

// fakeWorkflows is the minimal WorkflowStore the workflow tool needs.
type fakeWorkflows struct {
	defs map[string]workflow.Definition
	runs []workflow.Run
}

func newFakeWorkflows() *fakeWorkflows {
	return &fakeWorkflows{defs: map[string]workflow.Definition{}}
}

func (f *fakeWorkflows) SaveWorkflow(_ context.Context, def workflow.Definition) error {
	f.defs[def.ID] = def
	return nil
}

func (f *fakeWorkflows) GetWorkflow(_ context.Context, id string) (workflow.Definition, error) {
	if def, ok := f.defs[id]; ok {
		return def, nil
	}
	for _, def := range f.defs {
		if def.Spec.Name == id {
			return def, nil
		}
	}
	return workflow.Definition{}, errors.New("not found")
}

func (f *fakeWorkflows) ListWorkflows(_ context.Context, project string) ([]workflow.Definition, error) {
	var out []workflow.Definition
	for _, def := range f.defs {
		if project == "" || def.ProjectID == project {
			out = append(out, def)
		}
	}
	return out, nil
}

func (f *fakeWorkflows) DeleteWorkflow(_ context.Context, id string) error {
	delete(f.defs, id)
	return nil
}

func (f *fakeWorkflows) SaveWorkflowRun(_ context.Context, run workflow.Run) error {
	f.runs = append(f.runs, run)
	return nil
}

func (f *fakeWorkflows) ListWorkflowRuns(_ context.Context, project, workflowID string, limit int) ([]workflow.Run, error) {
	var out []workflow.Run
	for _, r := range f.runs {
		if workflowID != "" && r.WorkflowID != workflowID {
			continue
		}
		out = append(out, r)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func workflowCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return (Workflow{}).Execute(context.Background(), env, raw)
}

func TestWorkflowAddShowRunRunsDelete(t *testing.T) {
	store := newFakeWorkflows()
	env := &Env{Workflows: store, ProjectID: "prj", Workdir: t.TempDir(), Root: t.TempDir()}

	res, err := workflowCall(t, env, map[string]any{
		"action": "add",
		"spec":   `{"name":"check","steps":[{"type":"shell","command":"true"}]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Saved workflow check") {
		t.Fatalf("output = %q", res.Output)
	}

	res, err = workflowCall(t, env, map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "check") {
		t.Fatalf("list = %q", res.Output)
	}

	res, err = workflowCall(t, env, map[string]any{"action": "show", "workflowId": "check"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "check") {
		t.Fatalf("show = %q", res.Output)
	}

	ran := false
	env.RunWorkflow = func(_ context.Context, spec *workflow.Spec) workflow.Run {
		ran = true
		return workflow.Run{ID: "wfr_1", Name: spec.Name, Status: workflow.RunOK}
	}
	res, err = workflowCall(t, env, map[string]any{"action": "run", "workflowId": "check"})
	if err != nil {
		t.Fatal(err)
	}
	if !ran || !strings.Contains(res.Output, "ok") {
		t.Fatalf("ran=%v output=%q", ran, res.Output)
	}
	if len(store.runs) != 1 || store.runs[0].WorkflowID == "" {
		t.Fatalf("runs = %#v", store.runs)
	}

	res, err = workflowCall(t, env, map[string]any{"action": "runs"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "wfr_1") {
		t.Fatalf("runs = %q", res.Output)
	}

	if _, err := workflowCall(t, env, map[string]any{"action": "delete", "workflowId": "check"}); err != nil {
		t.Fatal(err)
	}
	if len(store.defs) != 0 {
		t.Fatalf("defs = %#v", store.defs)
	}
}

func TestWorkflowAddUpsertsByName(t *testing.T) {
	store := newFakeWorkflows()
	env := &Env{Workflows: store, ProjectID: "prj", Workdir: t.TempDir(), Root: t.TempDir()}
	spec := `{"name":"check","steps":[{"type":"shell","command":"true"}]}`
	first, err := workflowCall(t, env, map[string]any{"action": "add", "spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	second, err := workflowCall(t, env, map[string]any{"action": "add", "spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	if first.Output != second.Output {
		t.Fatalf("re-import grew a second copy: %q vs %q", first.Output, second.Output)
	}
	if len(store.defs) != 1 {
		t.Fatalf("defs = %#v", store.defs)
	}
}

func TestWorkflowRunRequiresRunner(t *testing.T) {
	store := newFakeWorkflows()
	env := &Env{Workflows: store, ProjectID: "prj", Workdir: t.TempDir(), Root: t.TempDir()}
	if _, err := workflowCall(t, env, map[string]any{
		"action": "add", "spec": `{"name":"x","steps":[{"type":"shell","command":"true"}]}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := workflowCall(t, env, map[string]any{"action": "run", "workflowId": "x"}); err == nil {
		t.Fatal("expected an error without a runner")
	}
}

func TestWorkflowListWithoutStore(t *testing.T) {
	env := &Env{Workdir: t.TempDir(), Root: t.TempDir()}
	res, err := workflowCall(t, env, map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "No workflows") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestWorkflowRejectsUnknownAction(t *testing.T) {
	if _, _, err := (Workflow{}).Authorize(json.RawMessage(`{"action":"steal"}`)); err == nil {
		t.Fatal("expected an error")
	}
}

func TestWorkflowIsMutating(t *testing.T) {
	if !(Workflow{}).Mutating() {
		t.Fatal("a workflow can write files and run commands, so it must be mutating")
	}
	if (Memory{}).Mutating() {
		t.Fatal("a note is the agent's own state, not a user file")
	}
}
