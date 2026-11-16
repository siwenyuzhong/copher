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
)

// A planning agent is the one that most wants an index: it has to know what a large
// file declares before it can say where a change belongs, and reading the whole file
// is the one thing it cannot afford. So the outline tool has to be offered in plan
// mode and has to get through the gate on the strength of its "read" action — while
// the same session still cannot write a byte.
func TestPlanModeCanOutlineButNotWrite(t *testing.T) {
	h := newHarness(t)
	// The turn ends by proposing a plan, which is a question; refusing it is what
	// lets the test wait for the turn instead of for a user who will never answer.
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision { return core.DecisionReject })
	dir := t.TempDir()
	src := "package main\n\nfunc helper() {}\n\ntype Config struct {\n\tName string\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "big.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "outline", Location: dir, Mode: core.ModePlan})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] get_file_outline {"path":"big.go"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	var tp *core.ToolPart
	for _, m := range a.Messages() {
		for _, part := range m.Parts {
			if part.Tool != nil && part.Tool.Name == "get_file_outline" {
				tp = part.Tool
			}
		}
	}
	if tp == nil {
		t.Fatal("the planning agent was never given the outline tool")
	}
	if tp.State != core.StateDone {
		t.Fatalf("a read-action tool was stopped by the gate: %+v", tp)
	}
	// Which of the two sources produced the list is the tool's own business, and the
	// answer says it either way.
	for _, want := range []string{"big.go", "helper", "Config"} {
		if !strings.Contains(tp.Output, want) {
			t.Fatalf("%q is missing from the answer:\n%s", want, tp.Output)
		}
	}
	if !strings.Contains(tp.Output, "text scan") && !strings.Contains(tp.Output, "language server") {
		t.Fatalf("the answer never said where the outline came from:\n%s", tp.Output)
	}

	// The same session still cannot write: being allowed to look is not being
	// allowed to change.
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] write {"path":"big.go","content":"rewritten"}`}); err != nil {
		t.Fatal(err)
	}
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	var wp *core.ToolPart
	for _, m := range a.Messages() {
		for _, part := range m.Parts {
			if part.Tool != nil && part.Tool.Name == "write" {
				wp = part.Tool
			}
		}
	}
	if wp == nil {
		t.Fatal("the planning agent's write call never reached the log")
	}
	if wp.State != core.StateError || !strings.Contains(wp.Error, "permission denied by policy") {
		t.Fatalf("plan mode did not deny the write: %+v", wp)
	}
	if got := readStr(t, filepath.Join(dir, "big.go")); got != src {
		t.Fatalf("the denied write changed the file anyway: %q", got)
	}
}
