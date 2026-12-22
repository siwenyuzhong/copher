package agent_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// The whole permission chain through the real engine: a YOLO parent delegates to a
// child that runs a shell command — the kind of call the default mode floors behind
// a question. The child inherits bypassPermissions, so its policy answers Allow
// before any question is formed. The auto-decision responder is the tripwire: it is
// only reached when a policy says Ask, so a single call means the child asked even
// though the parent trusted everything. parkRunner proves the session layer; this
// proves the engine actually runs the child under that inherited policy.
func TestYOLOSubagentShellNeverAsksThroughTheEngine(t *testing.T) {
	h := newHarness(t)
	// build needs the budget to open a child at all.
	ag := h.cfg.Agents["build"]
	ag.SubagentDepth = 1
	h.cfg.Agents["build"] = ag

	var asked atomic.Int32
	h.mgr.SetAutoDecision(func(core.PermissionRequest) core.Decision {
		asked.Add(1)
		return core.DecisionOnce
	})
	// Capture the delegated session id straight from the spawn the engine makes.
	var childID atomic.Value
	childID.Store("")
	h.eng.SetSpawner(func(ctx context.Context, parent core.Session, name, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
		res, err := h.mgr.Spawn(ctx, parent, name, prompt, opts)
		if res.SessionID != "" {
			childID.Store(res.SessionID)
		}
		return res, err
	})

	ctx := context.Background()
	parent, err := h.mgr.Create(ctx, session.CreateInput{
		Title: "yolo-parent", Agent: "build", Mode: core.ModeBypass})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}

	// The child's brief is itself an explicit tool call, so the offline provider
	// drives a real shell round-trip inside the delegated session.
	childBrief := `[[tool]] shell {"command":"touch yolo-child-marker"}`
	brief := `[[tool]] subagent {"agent":"general","prompt":` + jsonString(childBrief) + `}`
	if err := a.Prompt(ctx, core.Prompt{Text: brief}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("parent never settled: %v", err)
	}

	if n := asked.Load(); n != 0 {
		t.Fatalf("the YOLO child asked %d time(s); bypassPermissions must answer before any question", n)
	}

	id, _ := childID.Load().(string)
	if id == "" {
		t.Fatal("no subagent session was created")
	}
	child, err := h.mgr.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if child.Meta().Mode != core.ModeBypass {
		t.Fatalf("child mode = %q, want inherited bypassPermissions", child.Meta().Mode)
	}
	ran := false
	for _, m := range child.Messages() {
		for _, p := range m.Parts {
			if p.Tool != nil && p.Tool.Name == "shell" && p.Tool.State == core.StateDone {
				ran = true
			}
		}
	}
	if !ran {
		t.Fatal("the child's shell command never completed")
	}
}

// The contrast that keeps the tripwire honest: under the default mode the same
// delegated shell command IS a question. If this also counted zero, the YOLO test
// above would be passing for the wrong reason.
func TestDefaultSubagentShellDoesAskThroughTheEngine(t *testing.T) {
	h := newHarness(t)
	ag := h.cfg.Agents["build"]
	ag.SubagentDepth = 1
	h.cfg.Agents["build"] = ag

	var asked atomic.Int32
	h.mgr.SetAutoDecision(func(core.PermissionRequest) core.Decision {
		asked.Add(1)
		return core.DecisionOnce
	})
	var childID atomic.Value
	childID.Store("")
	h.eng.SetSpawner(func(ctx context.Context, parent core.Session, name, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
		res, err := h.mgr.Spawn(ctx, parent, name, prompt, opts)
		if res.SessionID != "" {
			childID.Store(res.SessionID)
		}
		return res, err
	})

	ctx := context.Background()
	parent, err := h.mgr.Create(ctx, session.CreateInput{
		Title: "ask-parent", Agent: "build", Mode: core.ModeDefault})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	childBrief := `[[tool]] shell {"command":"touch ask-child-marker"}`
	brief := `[[tool]] subagent {"agent":"general","prompt":` + jsonString(childBrief) + `}`
	if err := a.Prompt(ctx, core.Prompt{Text: brief}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("parent never settled: %v", err)
	}
	if asked.Load() == 0 {
		t.Fatal("the default-mode child never asked; the tripwire is not wired to the gate")
	}
	id, _ := childID.Load().(string)
	child, err := h.mgr.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if child.Meta().Mode != core.ModeDefault {
		t.Fatalf("child mode = %q, want inherited default", child.Meta().Mode)
	}
}

func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
