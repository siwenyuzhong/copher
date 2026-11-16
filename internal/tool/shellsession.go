package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"copher/internal/policy"
	"copher/internal/shell"
)

// ShellSession drives the command shells that stay alive between tool calls, so a
// directory change or an exported variable is still there in the next turn and a
// long-running program can be polled instead of being waited on.
type ShellSession struct{}

func (ShellSession) Name() string { return "shell_session" }
func (ShellSession) Description() string {
	return "Control a persistent shell. Ops: start (open one), run (a command in it, waiting waitMs), poll (output since cursor), write (input to a running program), kill, list. The shell keeps its directory and environment between calls, and a command that has not finished keeps running so the turn can move on. A program that insists on a terminal needs the terminal tool."
}
func (ShellSession) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"op":{"type":"string","enum":["start","run","poll","write","kill","list"]},
		"shellId":{"type":"string"},
		"command":{"type":"string"},
		"input":{"type":"string"},
		"cwd":{"type":"string"},
		"waitMs":{"type":"integer"},
		"cursor":{"type":"integer"},
		"maxBytes":{"type":"integer"}
	},"required":["op"]}`)
}

// Mutating is false on purpose: polling must be able to run beside other tools
// rather than in the serial mutating batch, and the command inside is still
// authorised as a shell action, so the dangerous-command rules keep working.
func (ShellSession) Mutating() bool { return false }

// Executes is true: a shell that reports itself as un-mutating because polling is
// a read still runs whatever it was given.
func (ShellSession) Executes() bool { return true }

// shellSessionInput is the decoded argument set.
type shellSessionInput struct {
	Op      string `json:"op"`
	ShellID string `json:"shellId"`
	Command string `json:"command"`
	Input   string `json:"input"`
	Cwd     string `json:"cwd"`
	WaitMS  int    `json:"waitMs"`
	Cursor  int64  `json:"cursor"`
	Max     int    `json:"maxBytes"`
}

// Authorize reports a command as the shell action it is, split into segments the
// same way the shell tool splits it, so a rule that blocks "rm -rf" blocks it here
// too. The bookkeeping ops carry their own name instead.
func (t ShellSession) Authorize(in json.RawMessage) (string, []string, error) {
	var a shellSessionInput
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Op == "run" {
		if strings.TrimSpace(a.Command) == "" {
			return "", nil, errors.New("command is required for run")
		}
		return "shell", policy.ShellSegments(a.Command), nil
	}
	switch a.Op {
	case "start", "poll", "write", "kill", "list", "":
		return "shell", []string{"session:" + a.Op}, nil
	default:
		return "", nil, fmt.Errorf("unknown op %q", a.Op)
	}
}

func (t ShellSession) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a shellSessionInput
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if env.Shells == nil {
		return Result{}, errors.New("persistent shells are not configured")
	}
	wait := time.Duration(a.WaitMS) * time.Millisecond
	if wait < 0 {
		wait = 0
	}

	switch a.Op {
	case "start":
		return shellSessionStart(ctx, env, a)
	case "run":
		return shellSessionRun(ctx, env, a, wait)
	case "poll":
		return shellSessionPoll(ctx, env, a, wait)
	case "write":
		return shellSessionWrite(env, a)
	case "kill":
		return shellSessionKill(env, a)
	case "list":
		return shellSessionList(env)
	default:
		return Result{}, fmt.Errorf("unknown op %q", a.Op)
	}
}

func shellSessionStart(ctx context.Context, env *Env, a shellSessionInput) (Result, error) {
	cwd := env.Workdir
	if a.Cwd != "" {
		p, err := resolve(env, a.Cwd)
		if err != nil {
			return Result{}, err
		}
		cwd = p
	}
	if limit := env.Config.Shell.MaxSessions; limit > 0 && len(env.Shells.List(env.SessionID)) >= limit {
		return Result{}, fmt.Errorf("this session already has %d shells; kill one first", limit)
	}
	l, err := shell.LauncherFor(env.Config.Shell.Interpreter)
	if err != nil {
		return Result{}, err
	}
	// A session shell gets no container-side deadline: it is opened once and used
	// for many commands, each of which waits on its own, so the only timeout here
	// would be one that killed the shell between calls.
	cl, err := env.container(ctx, l, cwd, 0)
	if err != nil {
		return Result{}, err
	}
	s, err := env.Shells.Start(ctx, shell.Options{
		Scope:    env.SessionID,
		Cwd:      cwd,
		Env:      shellEnvironment(env),
		Launcher: cl,
		Ring:     env.Config.Shell.SessionOutputBytes,
		Sandbox:  env.sandbox(),
	})
	if err != nil {
		return Result{}, err
	}
	return Result{Output: fmt.Sprintf("Shell %s started in %s (pid %d).", s.ID, s.Cwd(), s.Pid())}, nil
}

func shellSessionRun(ctx context.Context, env *Env, a shellSessionInput, wait time.Duration) (Result, error) {
	s, err := env.Shells.Get(a.ShellID)
	if err != nil {
		return Result{}, err
	}
	if s.Scope != env.SessionID {
		return Result{}, fmt.Errorf("shell %s belongs to another session", s.ID)
	}
	if wait <= 0 {
		wait = env.Config.Shell.RunWait()
	}
	res, err := s.Run(ctx, a.Command, wait)
	if err != nil {
		// A shell that died mid-command is a result the model can act on: the next
		// step is to start another one, not to fail the turn.
		return Result{Output: "shell " + s.ID + ": " + err.Error()}, nil
	}
	return formatSessionResult(env, s, res, wait), nil
}

// formatSessionResult is what a command in a live shell reports: what it printed,
// the status its marker line carried, and the cursor a later poll continues from.
func formatSessionResult(env *Env, s *shell.Session, res *shell.Result, waited time.Duration) Result {
	var b strings.Builder
	b.WriteString(strings.TrimRight(res.Output, "\n"))
	if res.Dropped > 0 {
		fmt.Fprintf(&b, "\n\n... (%d bytes no longer kept) ...\n", res.Dropped)
	}
	if res.Running {
		fmt.Fprintf(&b, "\n\nstill running after %s: poll shellId %s with cursor %d\n",
			truncateDuration(waited), s.ID, res.Cursor)
	} else {
		fmt.Fprintf(&b, "\n\nexit %d, cwd %s, cursor %d\n", res.Exit, s.Cwd(), res.Cursor)
	}
	return Result{Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes)}
}

func shellSessionPoll(ctx context.Context, env *Env, a shellSessionInput, wait time.Duration) (Result, error) {
	s, err := env.Shells.Get(a.ShellID)
	if err != nil {
		return Result{}, err
	}
	if s.Scope != env.SessionID {
		return Result{}, fmt.Errorf("shell %s belongs to another session", s.ID)
	}
	text, next, dropped, state := s.Read(a.Cursor, a.Max)
	// Waiting only makes sense while the shell is busy: an idle shell produces
	// nothing new on its own, and a poll that "helpfully" slept would just delay
	// the model.
	if wait > 0 && state == shell.StateRunning {
		if err := s.WaitIdle(ctx, wait); err != nil {
			return Result{}, err
		}
		text, next, dropped, state = s.Read(a.Cursor, a.Max)
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(text, "\n"))
	if dropped > 0 {
		fmt.Fprintf(&b, "\n\n... (%d bytes no longer kept) ...\n", dropped)
	}
	fmt.Fprintf(&b, "\ncursor %d, state %s", next, state)
	if state != shell.StateRunning {
		fmt.Fprintf(&b, ", exit %d", s.Exit())
	}
	b.WriteString("\n")
	return Result{Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes)}, nil
}

func shellSessionWrite(env *Env, a shellSessionInput) (Result, error) {
	s, err := env.Shells.Get(a.ShellID)
	if err != nil {
		return Result{}, err
	}
	if s.Scope != env.SessionID {
		return Result{}, fmt.Errorf("shell %s belongs to another session", s.ID)
	}
	text := a.Input
	if text != "" && !strings.HasSuffix(text, "\n") {
		// Without the newline the waiting program never sees a complete line.
		text += "\n"
	}
	if err := s.Write(text); err != nil {
		return Result{Output: "shell " + s.ID + ": " + err.Error()}, nil
	}
	return Result{Output: fmt.Sprintf("Sent %d bytes to %s.", len(text), s.ID)}, nil
}

func shellSessionKill(env *Env, a shellSessionInput) (Result, error) {
	s, err := env.Shells.Get(a.ShellID)
	if err != nil {
		return Result{}, err
	}
	if s.Scope != env.SessionID {
		return Result{}, fmt.Errorf("shell %s belongs to another session", s.ID)
	}
	env.Shells.Remove(s.ID)
	return Result{Output: fmt.Sprintf("Shell %s killed.", s.ID)}, nil
}

func shellSessionList(env *Env) (Result, error) {
	list := env.Shells.List(env.SessionID)
	if len(list) == 0 {
		return Result{Output: "No persistent shells."}, nil
	}
	var b strings.Builder
	for _, s := range list {
		fmt.Fprintf(&b, "%s  %-8s pid %-7d %s\n", s.ID, s.State(), s.Pid(), s.Cwd())
	}
	fmt.Fprintf(&b, "%d alive in this conversation, %d in total", len(list), env.Shells.Count())
	return Result{Output: b.String()}, nil
}

// shellEnvironment is the environment a new shell starts with: this process's, plus
// the conversation ID, so a script can find its way back to the right session.
func shellEnvironment(env *Env) []string {
	if env.SessionID == "" {
		return nil
	}
	return shell.WithUTF8Locale(append(os.Environ(), "COPHER_SESSION="+env.SessionID))
}

func truncateDuration(d time.Duration) string {
	if d >= time.Minute {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	return fmt.Sprintf("%.0fms", d.Seconds()*1000)
}
