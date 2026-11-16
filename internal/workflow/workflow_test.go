package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseJSONCAndDefaults(t *testing.T) {
	raw := []byte(`{
	  // a recipe someone wrote by hand
	  "name": "build-and-test",
	  "description": "compile then prove it",
	  "steps": [
	    {"type": "agent", "prompt": "write the code"},
	    {"type": "verify", "command": "go test ./...", "timeout": "2m"},
	  ],
	}`)
	spec, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name != "build-and-test" {
		t.Fatalf("name = %q", spec.Name)
	}
	if len(spec.Steps) != 2 {
		t.Fatalf("steps = %d", len(spec.Steps))
	}
	if spec.Steps[0].ID != "step-1" || spec.Steps[0].Name != "step-1" {
		t.Fatalf("first step = %#v", spec.Steps[0])
	}
	if spec.Steps[1].Timeout != 2*time.Minute {
		t.Fatalf("timeout = %s", spec.Steps[1].Timeout)
	}
}

func TestParseRejectsBadSpecs(t *testing.T) {
	cases := map[string]string{
		"no name":          `{"steps":[{"type":"shell","command":"true"}]}`,
		"no steps":         `{"name":"x"}`,
		"bad type":         `{"name":"x","steps":[{"type":"magic"}]}`,
		"agent no prompt":  `{"name":"x","steps":[{"type":"agent"}]}`,
		"shell no command": `{"name":"x","steps":[{"type":"shell"}]}`,
		"duplicate id":     `{"name":"x","steps":[{"id":"a","type":"shell","command":"true"},{"id":"a","type":"shell","command":"true"}]}`,
		"negative retries": `{"name":"x","steps":[{"type":"shell","command":"true","retries":-1}]}`,
	}
	for name, raw := range cases {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
}

func TestVerifyCannotContinueOnError(t *testing.T) {
	spec, err := Parse([]byte(`{"name":"x","steps":[{"type":"verify","command":"false","continueOnError":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Steps[0].ContinueOnError {
		t.Fatal("a verify step was allowed to continue past its own failure")
	}
}

func TestLoadSetsPathAndHash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wf.jsonc")
	if err := os.WriteFile(path, []byte(`{"name":"x","steps":[{"type":"shell","command":"true"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := Load(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Path != path || len(spec.Hash) != 64 {
		t.Fatalf("path=%q hash=%q", spec.Path, spec.Hash)
	}
}

func TestDiscover(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, ".copher", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"b.json", "a.jsonc", "ignore.txt"} {
		if err := os.WriteFile(filepath.Join(wf, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %#v", got)
	}
	if got, err := Discover(filepath.Join(dir, "missing")); err != nil || got != nil {
		t.Fatalf("missing dir: %#v, %v", got, err)
	}
}

func shellSpec(commands ...string) *Spec {
	spec := &Spec{Name: "test"}
	for i, c := range commands {
		spec.Steps = append(spec.Steps, Step{
			ID: string(rune('a' + i)), Name: c, Type: StepShell, Command: c,
		})
	}
	return spec
}

func TestRunnerStopsAtFirstFailure(t *testing.T) {
	r := &Runner{Cmd: func(_ context.Context, command, _ string, _ map[string]string) (string, int, error) {
		if command == "fail" {
			return "boom", 1, nil
		}
		return "ok", 0, nil
	}}
	run := r.Run(context.Background(), shellSpec("first", "fail", "never"))
	if run.Status != RunFailed {
		t.Fatalf("status = %q", run.Status)
	}
	if len(run.Steps) != 2 {
		t.Fatalf("ran %d steps, want 2", len(run.Steps))
	}
	if run.Steps[1].Output != "boom" || run.Steps[1].ExitCode != 1 {
		t.Fatalf("second step = %#v", run.Steps[1])
	}
	if !strings.Contains(run.Summary(), "failed") {
		t.Fatalf("summary = %q", run.Summary())
	}
}

func TestRunnerContinueOnError(t *testing.T) {
	spec := shellSpec("fail", "after")
	spec.Steps[0].ContinueOnError = true
	r := &Runner{Cmd: func(_ context.Context, command, _ string, _ map[string]string) (string, int, error) {
		if command == "fail" {
			return "", 1, nil
		}
		return "", 0, nil
	}}
	run := r.Run(context.Background(), spec)
	if run.Status != RunPartial {
		t.Fatalf("status = %q, want partial", run.Status)
	}
	if len(run.Steps) != 2 || run.Steps[1].Status != StepOK {
		t.Fatalf("steps = %#v", run.Steps)
	}
}

func TestVerifyAlwaysStops(t *testing.T) {
	spec := &Spec{Name: "test", Steps: []Step{
		{ID: "v", Type: StepVerify, Command: "false", ContinueOnError: true},
		{ID: "after", Type: StepShell, Command: "true"},
	}}
	r := &Runner{Cmd: func(_ context.Context, command, _ string, _ map[string]string) (string, int, error) {
		if command == "false" {
			return "", 1, nil
		}
		return "", 0, nil
	}}
	run := r.Run(context.Background(), spec)
	if run.Status != RunFailed || len(run.Steps) != 1 {
		t.Fatalf("status=%q steps=%d", run.Status, len(run.Steps))
	}
}

func TestRunnerRetriesAndRecordsAttempts(t *testing.T) {
	var calls int
	r := &Runner{Cmd: func(_ context.Context, _ string, _ string, _ map[string]string) (string, int, error) {
		calls++
		if calls < 3 {
			return "not yet", 1, nil
		}
		return "finally", 0, nil
	}}
	spec := shellSpec("flaky")
	spec.Steps[0].Retries = 2
	run := r.Run(context.Background(), spec)
	if run.Status != RunOK {
		t.Fatalf("status = %q", run.Status)
	}
	if run.Steps[0].Attempts != 3 || calls != 3 {
		t.Fatalf("attempts=%d calls=%d", run.Steps[0].Attempts, calls)
	}
}

func TestRunnerDoesNotRetryTimeout(t *testing.T) {
	var calls int
	r := &Runner{Cmd: func(ctx context.Context, _ string, _ string, _ map[string]string) (string, int, error) {
		calls++
		return "", -1, context.DeadlineExceeded
	}}
	spec := shellSpec("slow")
	spec.Steps[0].Retries = 3
	spec.Steps[0].Timeout = time.Nanosecond
	run := r.Run(context.Background(), spec)
	if run.Status != RunFailed {
		t.Fatalf("status = %q", run.Status)
	}
	if calls != 1 {
		t.Fatalf("called %d times, want 1", calls)
	}
}

func TestRunnerCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &Runner{}
	run := r.Run(ctx, shellSpec("true"))
	if run.Status != RunCanceled {
		t.Fatalf("status = %q", run.Status)
	}
}

func TestAgentStepUsesSpecDefaultsAndMode(t *testing.T) {
	spec := &Spec{
		Name:  "test",
		Agent: "builder",
		Mode:  "acceptEdits",
		Steps: []Step{{ID: "a", Type: StepAgent, Prompt: "do it"}},
	}
	var gotAgent, gotPrompt, gotMode string
	r := &Runner{Agent: func(_ context.Context, agent, prompt, mode string) (string, error) {
		gotAgent, gotPrompt, gotMode = agent, prompt, mode
		return "done", nil
	}}
	run := r.Run(context.Background(), spec)
	if run.Status != RunOK {
		t.Fatalf("status = %q", run.Status)
	}
	if gotAgent != "builder" || gotMode != "acceptEdits" {
		t.Fatalf("agent=%q mode=%q", gotAgent, gotMode)
	}
	if !strings.Contains(gotPrompt, "do it") {
		t.Fatalf("prompt = %q", gotPrompt)
	}
}

func TestAgentStepOverride(t *testing.T) {
	spec := &Spec{Name: "test", Steps: []Step{{
		ID: "a", Type: StepAgent, Prompt: "x", Agent: "reviewer", Mode: "plan",
	}}}
	var gotAgent, gotMode string
	r := &Runner{Agent: func(_ context.Context, agent, _, mode string) (string, error) {
		gotAgent, gotMode = agent, mode
		return "", nil
	}}
	r.Run(context.Background(), spec)
	if gotAgent != "reviewer" || gotMode != "plan" {
		t.Fatalf("agent=%q mode=%q", gotAgent, gotMode)
	}
}

func TestAgentStepWithoutRunnerFails(t *testing.T) {
	r := &Runner{}
	run := r.Run(context.Background(), &Spec{Name: "test", Steps: []Step{{
		ID: "a", Type: StepAgent, Prompt: "x",
	}}})
	if run.Status != RunFailed {
		t.Fatalf("status = %q", run.Status)
	}
	if !strings.Contains(run.Steps[0].Error, "not available") {
		t.Fatalf("error = %q", run.Steps[0].Error)
	}
}

func TestExecCommandExitCodeAndOutput(t *testing.T) {
	out, code, err := ExecCommand(context.Background(), "echo hello; exit 3", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if code != 3 || !strings.Contains(out, "hello") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

func TestExecCommandEnvironment(t *testing.T) {
	out, code, err := ExecCommand(context.Background(), "printf %s \"$COPHER_TEST\"", "", map[string]string{"COPHER_TEST": "value"})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if out != "value" {
		t.Fatalf("out = %q", out)
	}
}

func TestExecCommandUnrunnableIsAnError(t *testing.T) {
	_, code, err := ExecCommand(context.Background(), "true", filepath.Join(t.TempDir(), "missing"), nil)
	if err == nil {
		t.Fatal("expected an error for a missing workdir")
	}
	if code != -1 {
		t.Fatalf("code = %d", code)
	}
}

func TestClipOutputKeepsHeadAndTail(t *testing.T) {
	long := strings.Repeat("a", maxStepOutput) + "MIDDLE" + strings.Repeat("b", maxStepOutput)
	got := clipOutput(long)
	if len(got) >= len(long) {
		t.Fatalf("did not clip: %d", len(got))
	}
	if !strings.Contains(got, "omitted") {
		t.Fatalf("no omission marker: %q", got[:80])
	}
	if !strings.HasPrefix(got, "aaa") || !strings.HasSuffix(got, "bbb") {
		t.Fatal("lost the head or the tail")
	}
}

func TestRunnerRelativeWorkdir(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	var got string
	r := &Runner{
		Workdir: base,
		Cmd: func(_ context.Context, _ string, workdir string, _ map[string]string) (string, int, error) {
			got = workdir
			return "", 0, nil
		},
	}
	spec := shellSpec("true")
	spec.Steps[0].Workdir = "sub"
	r.Run(context.Background(), spec)
	if got != sub {
		t.Fatalf("workdir = %q, want %q", got, sub)
	}
}

var _ = errors.New
