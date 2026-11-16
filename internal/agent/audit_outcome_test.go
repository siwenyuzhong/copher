package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"copher/internal/core"
	"copher/internal/tool"
)

// A remote command's trail is written in two pieces: the gate records the decision
// before anything runs, and the status only exists afterwards. The engine is the one
// place holding both, so these tests are about the join — the report a tool handed back
// has to be filed against the call the gate named, and a host with no trail must not
// have one forced on it.

// outcomeTool is one remote command's shape: it authorises as a remote action and
// reports what the machine answered.
type outcomeTool struct{ code int }

func (outcomeTool) Name() string { return "shell" }
func (outcomeTool) Description() string {
	return "run a command somewhere else"
}
func (outcomeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }

// Mutating so the call runs alone in its own wave: what is under test is the bookkeeping
// around a finished call, not how two of them interleave.
func (outcomeTool) Mutating() bool { return true }
func (outcomeTool) Executes() bool { return true }
func (outcomeTool) Authorize(json.RawMessage) (string, []string, error) {
	return "shell_remote", []string{"prod-web:uptime"}, nil
}
func (o outcomeTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	code := o.code
	return tool.Result{Output: "load average: 0.00", Data: map[string]any{
		tool.AuditArtifact: core.AuditOutcome{ExitCode: &code},
	}}, nil
}

// trailHost is a host that both gates and keeps a record, so a test can see which half
// of the trail arrived through which door.
type trailHost struct {
	*fakeHost
	mu       sync.Mutex
	checks   []core.PermissionCheck
	outcomes map[string]core.AuditOutcome
}

func (h *trailHost) Ask(ctx context.Context, check core.PermissionCheck) (core.Decision, error) {
	h.mu.Lock()
	h.checks = append(h.checks, check)
	h.mu.Unlock()
	return h.fakeHost.Ask(ctx, check)
}

func (h *trailHost) RecordAuditOutcome(_ context.Context, callID string, o core.AuditOutcome) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.outcomes == nil {
		h.outcomes = map[string]core.AuditOutcome{}
	}
	h.outcomes[callID] = o
}

func (h *trailHost) recorded(callID string) (core.AuditOutcome, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	o, ok := h.outcomes[callID]
	return o, ok
}

func (h *trailHost) asked() []core.PermissionCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]core.PermissionCheck(nil), h.checks...)
}

func oneCall(t *testing.T, e *Engine, h core.Host, name, raw string) *core.ToolPart {
	t.Helper()
	p := askCall(name, raw)
	asst := &core.Message{ID: "asst", Role: core.RoleAssistant, Parts: []*core.Part{p}}
	if _, err := e.runTools(context.Background(), h, asst, []*core.Part{p},
		map[string]tool.Tool{name: outcomeTool{code: 3}}, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	return p.Tool
}

// The gate is told which call it is answering for, and the finished call's report is
// filed under that same id: two remote commands in one turn are two rows, and a status
// attached to the wrong one is a trail that lies.
func TestFinishedCallIsFiledUnderTheCallTheGateWrote(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	h := &trailHost{fakeHost: &fakeHost{id: "ses_outcome", workdir: t.TempDir()}}
	tp := oneCall(t, e, h, "shell", `{"command":"uptime","host":"prod-web"}`)
	if tp.State != core.StateDone {
		t.Fatalf("the call did not finish: %s %q", tp.State, tp.Error)
	}

	checks := h.asked()
	if len(checks) != 1 {
		t.Fatalf("want the one gate check, got %+v", checks)
	}
	if checks[0].CallID != tp.CallID {
		t.Fatalf("the permission check does not name the call it decided: %+v, want %s", checks[0], tp.CallID)
	}
	if checks[0].Action != "shell_remote" || len(checks[0].Resources) != 1 {
		t.Fatalf("the check is not the remote command: %+v", checks[0])
	}

	o, ok := h.recorded(tp.CallID)
	if !ok {
		t.Fatalf("nothing was filed for the finished call: %+v", h.outcomes)
	}
	if o.ExitCode == nil || *o.ExitCode != 3 {
		t.Fatalf("the status the machine gave did not reach the trail: %+v", o)
	}
}

// A host with no trail to complete still runs the call: recording an outcome is what a
// session with a database does, not a condition for doing the work.
func TestACallOnAHostWithNoTrailStillRuns(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_no_trail", workdir: t.TempDir()}
	tp := oneCall(t, e, h, "shell", `{"command":"uptime","host":"prod-web"}`)
	if tp.State != core.StateDone || tp.Output == "" {
		t.Fatalf("a host that keeps no trail broke the call: %s %q %q", tp.State, tp.Output, tp.Error)
	}
}

// A tool that ran nothing worth reporting says nothing, and the silence is not an
// outcome: an empty one written onto the row would blank the status column for a
// command whose answer was simply not ours to know.
func TestACallThatReportsNothingLeavesTheRowAlone(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	h := &trailHost{fakeHost: &fakeHost{id: "ses_silent", workdir: t.TempDir()}}
	p := askCall("shell", `{"command":"uptime","host":"prod-web"}`)
	asst := &core.Message{ID: "asst", Role: core.RoleAssistant, Parts: []*core.Part{p}}
	if _, err := e.runTools(context.Background(), h, asst, []*core.Part{p},
		map[string]tool.Tool{"shell": quietTool{}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.recorded(p.Tool.CallID); ok {
		t.Fatalf("a call that reported nothing filed an outcome anyway: %+v", h.outcomes)
	}
	if len(h.asked()) != 1 {
		t.Fatalf("the gate was not asked for the call: %+v", h.checks)
	}
}

// quietTool is the same remote shape with nothing to report afterwards.
type quietTool struct{ outcomeTool }

func (quietTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	return tool.Result{Output: "load average: 0.00"}, nil
}
