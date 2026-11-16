package tool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"copher/internal/codemode"
	"copher/internal/config"
	"copher/internal/testenv"
)

// fakeAgent is what the engine would hand a script: the tools this agent and mode
// allow, and a Run that stands in for the full gate.
type fakeAgent struct {
	tools   []Tool
	calls   []string
	rejects map[string]bool
}

func (f *fakeAgent) env() *Env {
	cfg := config.Default()
	cfg.Workdir = "/work"
	cfg.Root = cfg.Workdir
	env := &Env{SessionID: "ses_1", Workdir: cfg.Workdir, Config: cfg}
	env.Allowed = func() []Tool { return f.tools }
	env.Run = func(ctx context.Context, name string, input json.RawMessage) (Result, error) {
		f.calls = append(f.calls, name)
		if f.rejects[name] {
			return Result{}, errors.New("the user rejected this tool call")
		}
		for _, t := range f.tools {
			if t.Name() == name {
				return t.Execute(ctx, env, input)
			}
		}
		return Result{}, errors.New("tool " + name + " is not enabled for this agent")
	}
	return env
}

// scriptTool is an in-memory tool a script can call, with the shape a real one has.
type scriptTool struct {
	name     string
	mutating bool
	executes bool
	text     string
}

func (s scriptTool) Name() string        { return s.name }
func (s scriptTool) Description() string { return "test tool " + s.name }
func (s scriptTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
}
func (s scriptTool) Mutating() bool { return s.mutating }
func (s scriptTool) Executes() bool { return s.executes }
func (s scriptTool) Authorize(json.RawMessage) (string, []string, error) {
	return s.name, []string{"x"}, nil
}
func (s scriptTool) Execute(context.Context, *Env, json.RawMessage) (Result, error) {
	return Result{Output: s.text}, nil
}

func requireNode(t *testing.T) {
	t.Helper()
	if _, ok := codemode.Available(); !ok {
		testenv.Skip(t, "node is not installed", "codemode execution")
	}
}

func toolNames(list []codemode.ToolInfo) string {
	var out []string
	for _, info := range list {
		out = append(out, info.Name)
	}
	return strings.Join(out, ",")
}

func TestExecuteOnlyOffersReadOnlyToolsByDefault(t *testing.T) {
	agent := &fakeAgent{tools: []Tool{
		scriptTool{name: "read", text: "file bytes"},
		scriptTool{name: "write", mutating: true},
		scriptTool{name: "shell", mutating: true, executes: true},
		scriptTool{name: "shell_session", executes: true},
	}}
	host := &codeHost{env: agent.env()}
	got := host.List()
	if len(got) != 1 || got[0].Name != "read" {
		t.Fatalf("default proxied set = %v, want only read", toolNames(got))
	}
}

func TestExecuteRefusesAWriteUntilTheOperatorNamesIt(t *testing.T) {
	requireNode(t)
	agent := &fakeAgent{tools: []Tool{
		scriptTool{name: "read", text: "file bytes"},
		scriptTool{name: "write", mutating: true, text: "wrote it"},
	}}
	env := agent.env()

	if _, err := (Execute{}).Execute(context.Background(), env,
		json.RawMessage(`{"code":"await tools.write({path: 'a'});"}`)); err == nil {
		t.Fatal("a script called write with no allowTools entry")
	}
	if len(agent.calls) != 0 {
		t.Errorf("the refused call still reached the gate: %v", agent.calls)
	}

	env.Config.CodeMode.AllowTools = []string{"write"}
	env.Config.CodeMode.Timeout = 15 * time.Second
	res, err := (Execute{}).Execute(context.Background(), env,
		json.RawMessage(`{"code":"const t = await tools.write({path: 'a'}); console.log(t);"}`))
	if err != nil {
		t.Fatalf("after allowTools: %v (%s)", err, res.Output)
	}
	if !strings.Contains(res.Output, "wrote it") {
		t.Errorf("output = %q", res.Output)
	}
	if strings.Join(agent.calls, ",") != "write" {
		t.Errorf("calls = %v", agent.calls)
	}
}

// A permission decision made against the inner call has to surface through the
// script, not be swallowed by it: the script is the caller, and the user is the
// one who said no.
func TestADeniedInnerCallSurfacesToTheScript(t *testing.T) {
	requireNode(t)
	agent := &fakeAgent{
		tools:   []Tool{scriptTool{name: "read", text: "bytes"}},
		rejects: map[string]bool{"read": true},
	}
	env := agent.env()
	env.Config.CodeMode.Timeout = 15 * time.Second
	res, err := (Execute{}).Execute(context.Background(), env,
		json.RawMessage(`{"code":"await tools.read({path: 'a'});"}`))
	if err == nil {
		t.Fatal("a rejected tool call should fail the script")
	}
	if !strings.Contains(err.Error(), "rejected") {
		t.Errorf("error = %v", err)
	}
	if !strings.Contains(res.Output, "tools called: read") {
		t.Errorf("the refused call should still be visible in the summary: %q", res.Output)
	}
}

func TestExecuteNeverCallsItself(t *testing.T) {
	agent := &fakeAgent{tools: []Tool{
		Execute{},
		scriptTool{name: "read", text: "bytes"},
	}}
	host := &codeHost{env: agent.env()}
	if strings.Contains(toolNames(host.List()), "execute") {
		t.Fatal("a script may not start another script")
	}
}

func TestExecuteReportsConsoleAndExportedValue(t *testing.T) {
	requireNode(t)
	agent := &fakeAgent{tools: []Tool{scriptTool{name: "read", text: "hello"}}}
	env := agent.env()
	env.Config.CodeMode.Timeout = 15 * time.Second
	res, err := (Execute{}).Execute(context.Background(), env, json.RawMessage(`{"code":
"const t = await tools.read({ path: 'a' });\nconsole.log('got', t);\nexport default { count: t.length };"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for _, want := range []string{"tools called: read", "got hello", `"count":5`} {
		if !strings.Contains(res.Output, want) {
			t.Errorf("output is missing %q:\n%s", want, res.Output)
		}
	}
}

func TestExecuteHonoursAShorterBudgetButNotALongerOne(t *testing.T) {
	requireNode(t)
	agent := &fakeAgent{tools: []Tool{scriptTool{name: "read", text: "x"}}}
	env := agent.env()
	env.Config.CodeMode.Timeout = time.Second
	env.Config.CodeMode.MaxTimeout = 2 * time.Second

	// An unparseable sleep is enough: what is under test is which deadline the run
	// was given, and the script that exceeds it must come back as a timeout.
	_, err := (Execute{}).Execute(context.Background(), env, json.RawMessage(
		`{"code":"await new Promise(r => setTimeout(r, 4000));","timeoutMs":60000}`))
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("a script asking for 60s must still be cut off by the configured ceiling: %v", err)
	}
}

func TestExecuteNeedsCode(t *testing.T) {
	agent := &fakeAgent{}
	if _, err := (Execute{}).Execute(context.Background(), agent.env(), json.RawMessage(`{}`)); err == nil {
		t.Error("empty code should be refused before node is started")
	}
	if _, _, err := (Execute{}).Authorize(json.RawMessage(`{"code":"  "}`)); err == nil {
		t.Error("blank code is not a permission request")
	}
}

func TestExecuteWithoutARuntimeIsNotSilentlyEmpty(t *testing.T) {
	cfg := config.Default()
	env := &Env{Config: cfg, Workdir: cfg.Workdir}
	_, err := (Execute{}).Execute(context.Background(), env, json.RawMessage(`{"code":"1"}`))
	if err == nil || !strings.Contains(err.Error(), "not wired") {
		t.Errorf("error = %v", err)
	}
}
