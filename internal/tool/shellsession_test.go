package tool

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/shell"
	"copher/internal/testenv"
)

// shellEnv is a runtime with the persistent shells and terminals wired the way the
// application wires them.
func shellEnv(t *testing.T, dir string) *Env {
	t.Helper()
	testenv.NotOn(t, "windows", "the persistent POSIX shell through the tool layer")
	cfg := config.Default()
	cfg.Root = dir
	env := &Env{
		SessionID:  "ses_1",
		Workdir:    dir,
		Root:       dir,
		Config:     cfg,
		Shells:     shell.NewSessions(),
		Terminals:  shell.NewTerminals(),
		Background: shell.NewBackgrounds(),
	}
	t.Cleanup(func() {
		env.Shells.RemoveAll()
		env.Terminals.RemoveAll()
		env.Background.RemoveAll()
	})
	return env
}

func call(t *testing.T, tr interface {
	Execute(context.Context, *Env, json.RawMessage) (Result, error)
}, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return tr.Execute(ctx, env, raw)
}

func TestShellSessionKeepsItsDirectoryAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	env := shellEnv(t, dir)
	res, err := call(t, ShellSession{}, env, map[string]any{"op": "start"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Output, "Shell sh1 started in ") {
		t.Fatalf("start = %q", res.Output)
	}
	if _, err := call(t, ShellSession{}, env, map[string]any{
		"op": "run", "shellId": "sh1", "command": "export GREETING=hi; cd " + dir,
	}); err != nil {
		t.Fatal(err)
	}
	res, err = call(t, ShellSession{}, env, map[string]any{
		"op": "run", "shellId": "sh1", "command": "pwd; echo $GREETING",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, dir) || !strings.Contains(res.Output, "hi") {
		t.Fatalf("the shell forgot where it was: %q", res.Output)
	}
	if !strings.Contains(res.Output, "exit 0") {
		t.Fatalf("a finished command must report its status: %q", res.Output)
	}
	res, err = call(t, ShellSession{}, env, map[string]any{"op": "list"})
	if err != nil || !strings.Contains(res.Output, "sh1") {
		t.Fatalf("list = %q, %v", res.Output, err)
	}
}

func TestShellSessionPollsACommandThatHasNotFinished(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "start"}); err != nil {
		t.Fatal(err)
	}
	res, err := call(t, ShellSession{}, env, map[string]any{
		"op": "run", "shellId": "sh1", "command": "echo one; sleep 2; echo two", "waitMs": 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "still running") || !strings.Contains(res.Output, "cursor") {
		t.Fatalf("a running command must be pollable: %q", res.Output)
	}
	// Polling with a wait is what turns a busy loop of tool calls into one call.
	res, err = call(t, ShellSession{}, env, map[string]any{
		"op": "poll", "shellId": "sh1", "cursor": 0, "waitMs": 8000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "two") || !strings.Contains(res.Output, "state idle") {
		t.Fatalf("poll = %q", res.Output)
	}
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "kill", "shellId": "sh1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "poll", "shellId": "sh1"}); err == nil {
		t.Fatal("a killed shell is not still addressable")
	}
}

func TestShellSessionWriteReachesTheRunningProgram(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "start"}); err != nil {
		t.Fatal(err)
	}
	// `read` sits on the shell's stdin, which is the same pipe a write goes to.
	if _, err := call(t, ShellSession{}, env, map[string]any{
		"op": "run", "shellId": "sh1", "command": "IFS= read -r line; echo got-$line", "waitMs": 100,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := call(t, ShellSession{}, env, map[string]any{"op": "write", "shellId": "sh1", "input": "answer"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Sent 7 bytes") {
		t.Fatalf("write = %q", res.Output)
	}
	res, err = call(t, ShellSession{}, env, map[string]any{"op": "poll", "shellId": "sh1", "cursor": 0, "waitMs": 8000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "got-answer") {
		t.Fatalf("the program never saw the input: %q", res.Output)
	}
}

func TestShellSessionBoundsAndScope(t *testing.T) {
	dir := t.TempDir()
	env := shellEnv(t, dir)
	env.Config.Shell.MaxSessions = 1
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "start"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "start"}); err == nil {
		t.Fatal("a conversation may not open shells without limit")
	}
	// A shell opened by another conversation is not addressable from here, which only
	// means anything when both conversations share the registry the ids come from.
	shared := shell.NewSessions()
	t.Cleanup(func() { shared.RemoveAll() })
	other := shellEnv(t, dir)
	other.SessionID = "ses_2"
	other.Shells = shared
	env.Shells = shared
	if _, err := call(t, ShellSession{}, other, map[string]any{"op": "start"}); err != nil {
		t.Fatal(err)
	}
	foreign := other.Shells.List("ses_2")[0]
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "run", "shellId": foreign.ID, "command": "id"}); err == nil {
		t.Fatal("one conversation's shell id must not work in another")
	}
}

func TestShellToolRunsInAPersistentShellWhenAsked(t *testing.T) {
	dir := t.TempDir()
	env := shellEnv(t, dir)
	if _, err := call(t, ShellSession{}, env, map[string]any{"op": "start"}); err != nil {
		t.Fatal(err)
	}
	res, err := call(t, Shell{}, env, map[string]any{"command": "cd " + filepath.Join(dir, "sub") + " 2>/dev/null; pwd", "shellId": "sh1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, dir) {
		t.Fatalf("shellId output = %q", res.Output)
	}
	// The point of the mutating route is that a workdir argument cannot silently
	// disagree with the directory the shell is in.
	if _, err := call(t, Shell{}, env, map[string]any{"command": "pwd", "shellId": "sh1", "workdir": dir}); err == nil {
		t.Fatal("workdir would be ignored, so it has to be refused")
	}
}

func TestShellToolUsesTheConfiguredInterpreter(t *testing.T) {
	dir := t.TempDir()
	env := shellEnv(t, dir)
	env.Config.Shell.Interpreter = "/usr/bin/python3"
	if _, err := call(t, Shell{}, env, map[string]any{"command": "echo hi"}); err == nil {
		t.Fatal("an interpreter with no known marker syntax must be refused, not tried")
	}
	env.Config.Shell.Interpreter = "/bin/sh"
	res, err := call(t, Shell{}, env, map[string]any{"command": "echo ${CPHER_MARKER_OK:-fallback}"})
	if err != nil {
		t.Fatal(err)
	}
	// dash expands a parameter default and bash prints the same thing, so the answer
	// only has to prove the command ran through a shell at all.
	if res.Output != "fallback\n" {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestShellToolRefusesAnUnapplicableSandbox(t *testing.T) {
	testenv.NotOn(t, "darwin", "refusing a sandbox the platform cannot apply, which darwin can")
	env := shellEnv(t, t.TempDir())
	env.Config.Shell.Sandbox = "workspace"
	_, err := call(t, Shell{}, env, map[string]any{"command": "echo hi"})
	if err == nil {
		t.Fatal("a command that was asked to be confined must not run free")
	}
	if !strings.Contains(err.Error(), "workspace") {
		t.Fatalf("the refusal must name the requested mode: %v", err)
	}
}

func TestTerminalToolSpawnsAndReadsBack(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	res, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": "/bin/sh", "cols": 90, "rows": 14})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Terminal tr1 running /bin/sh at 90x14") {
		t.Fatalf("spawn = %q", res.Output)
	}
	if _, err := call(t, Terminal{}, env, map[string]any{
		"op": "send", "terminalId": "tr1", "keys": "echo from-pty\n",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	var snap string
	for time.Now().Before(deadline) {
		res, err := call(t, Terminal{}, env, map[string]any{"op": "snapshot", "terminalId": "tr1", "maxBytes": 4096})
		if err != nil {
			t.Fatal(err)
		}
		snap = res.Output
		if strings.Contains(snap, "from-pty") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(snap, "from-pty") {
		t.Fatalf("the program never echoed: %q", snap)
	}
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "resize", "terminalId": "tr1", "cols": 40, "rows": 8}); err != nil {
		t.Fatal(err)
	}
	res, err = call(t, Terminal{}, env, map[string]any{"op": "list"})
	if err != nil || !strings.Contains(res.Output, "tr1") {
		t.Fatalf("list = %q, %v", res.Output, err)
	}
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "kill", "terminalId": "tr1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "snapshot", "terminalId": "tr1"}); err == nil {
		t.Fatal("a killed terminal is not still addressable")
	}
}

func TestTerminalToolBoundsSessions(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.Config.Shell.MaxTerminals = 1
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": "/bin/sh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, Terminal{}, env, map[string]any{"op": "spawn", "command": "/bin/sh"}); err == nil {
		t.Fatal("a conversation may not open terminals without limit")
	}
}

func TestShellSessionAuthorisesTheCommandItRuns(t *testing.T) {
	// The whole point of reporting the command as a shell action is that the
	// dangerous-command rules still apply through a persistent shell.
	raw, err := json.Marshal(map[string]any{"op": "run", "shellId": "sh1", "command": "rm -rf /"})
	if err != nil {
		t.Fatal(err)
	}
	action, resources, err := (ShellSession{}).Authorize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if action != "shell" || len(resources) == 0 || !strings.HasPrefix(resources[0], "rm") {
		t.Fatalf("action %q, resources %v", action, resources)
	}
	// Each command joined by an operator is its own resource, so a rule about one
	// does not silence the other.
	raw, _ = json.Marshal(map[string]any{"op": "run", "shellId": "sh1", "command": "ls; rm -rf /"})
	_, resources, err = (ShellSession{}).Authorize(raw)
	if err != nil || len(resources) != 2 {
		t.Fatalf("resources %v, %v", resources, err)
	}
	for _, op := range []string{"start", "poll", "kill", "list", "write"} {
		raw, _ := json.Marshal(map[string]any{"op": op})
		action, resources, err := (ShellSession{}).Authorize(raw)
		if err != nil || action != "shell" || strings.Join(resources, "") != "session:"+op {
			t.Fatalf("op %q -> %q %v %v", op, action, resources, err)
		}
	}
	// A persistent shell is not a mutating tool, so polling can run beside others.
	if (ShellSession{}).Mutating() || (Terminal{}).Mutating() {
		t.Fatal("polling is not a change")
	}
	if !(Shell{}).Mutating() {
		t.Fatal("a command that may write files stays in the serial batch")
	}
}

func TestShellEnvironmentNamesTheConversation(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	if got := shellEnvironment(env); !strings.Contains(strings.Join(got, "\n"), "COPHER_SESSION=ses_1") {
		t.Fatal("a script has to be able to find its own conversation")
	}
	env.SessionID = ""
	if got := shellEnvironment(env); got != nil {
		t.Fatal("with no conversation there is nothing to name")
	}
}
