package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/shell"
)

const backgroundReadWaitMax = 10 * time.Second

// Background is the door back onto the commands the model started and walked away
// from: their output is read here and they are stopped here. Its listing covers the
// persistent shells and the terminals too, so a kill is aimed at a name the model can
// see rather than at a guess — and a detached command with no handle on it is one
// that can only ever be waited for or outlived.
type Background struct{}

func (Background) Name() string { return "background" }
func (Background) Description() string {
	return "See and stop the long-running work of this conversation. op=list shows detached commands (the shell tool's background=true) and background waits (long sleep calls) with state and exit reason, plus persistent shells and terminals. op=read returns a command's output since a cursor, waiting waitMs if it is still running; a wait reports whether its timer is still pending. op=kill stops a command and everything it started, or cancels a wait. Only the caller's own conversation can be read or killed. Finished work keeps its recent output until a newer one needs the room."
}
func (Background) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"op":{"type":"string","enum":["list","read","kill"]},
		"id":{"type":"string","description":"The bgN id op=list reported"},
		"cursor":{"type":"integer"},
		"waitMs":{"type":"integer","description":"Maximum time to wait for new output or completion (max 10000 ms)"},
		"maxBytes":{"type":"integer"}},"required":["op"]}`)
}

// Mutating is false: listing and reading change nothing, and a kill stops a process
// the model itself started rather than touching the workspace, so the call may run in
// the parallel wave beside the file tools. It is still authorised as a shell action,
// which is what keeps it out of plan mode.
func (Background) Mutating() bool { return false }

// Executes is true: op=kill runs a signal against another process and op=read shows
// output that came from one. A front door with nobody behind it has to treat that as
// execution rather than as a read.
func (Background) Executes() bool { return true }

func (Background) Authorize(in json.RawMessage) (string, []string, error) {
	var a backgroundInput
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	switch a.Op {
	case "list", "read", "kill", "":
		return "shell", []string{"background:" + a.Op}, nil
	default:
		return "", nil, fmt.Errorf("unknown op %q", a.Op)
	}
}

type backgroundInput struct {
	Op     string `json:"op"`
	ID     string `json:"id"`
	Cursor int64  `json:"cursor"`
	WaitMS int    `json:"waitMs"`
	Max    int    `json:"maxBytes"`
}

func (Background) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a backgroundInput
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if env.Background == nil {
		return Result{}, errors.New("background commands are not configured")
	}
	switch a.Op {
	case "list", "":
		return backgroundList(env)
	case "read":
		return backgroundRead(ctx, env, a)
	case "kill":
		return backgroundKill(env, a)
	default:
		return Result{}, fmt.Errorf("unknown op %q", a.Op)
	}
}

func emitBackgroundUpdate(env *Env, b *shell.Background) {
	if env.Notify == nil || b == nil {
		return
	}
	env.Notify(core.EvBackgroundUpdated, map[string]any{
		"sessionID": env.SessionID,
		"task":      b.Info(),
	})
}

// backgroundFinished hands a task's final state to the host's follow-up hook. It
// is separate from emitBackgroundUpdate because a person watching the desktop
// already gets the notice while the conversation itself has gone quiet: nothing
// in a finished task starts the turn that reads its output.
func backgroundFinished(env *Env, b *shell.Background) {
	if env.BackgroundDone == nil || b == nil {
		return
	}
	env.BackgroundDone(b.Info())
}

// own reports whether a command belongs to this conversation. Reading another
// session's log or killing its server is not a stronger claim than naming its id.
func backgroundOwn(env *Env, id string) (*shell.Background, error) {
	if id == "" {
		return nil, errors.New("id is required; op=list shows the ids")
	}
	b, err := env.Background.Get(id)
	if err != nil {
		return nil, err
	}
	if b.Scope != env.SessionID {
		return nil, fmt.Errorf("%s belongs to another session", b.ID)
	}
	return b, nil
}

// backgroundState renders what a command is doing, in the words a model acts on:
// a finished one is worth its exit reason, not just the word "exited".
func backgroundState(b *shell.Background) string {
	if b.State() == shell.BgRunning {
		return "running"
	}
	switch b.Kind() {
	case shell.ExitError:
		return "failed: " + clipLines(oneLine(b.Detail()), 120)
	case shell.ExitTimeout:
		return "killed: the timeout was reached"
	case shell.ExitKilled:
		return "killed"
	default:
		return "finished"
	}
}

// oneLine keeps a process's error text from splitting a listing row.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func backgroundList(env *Env) (Result, error) {
	all := env.Background.List(env.SessionID)
	var b strings.Builder
	running, finished := 0, 0
	for _, want := range []string{shell.TaskCommand, shell.TaskWait} {
		var tasks []*shell.Background
		for _, task := range all {
			kind := task.TaskKind
			if kind == "" {
				kind = shell.TaskCommand
			}
			if kind == want {
				tasks = append(tasks, task)
			}
		}
		if want == shell.TaskCommand {
			b.WriteString("Background commands:\n")
		} else {
			b.WriteString("\nBackground waits:\n")
		}
		if len(tasks) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, task := range tasks {
			age := time.Since(task.Started).Round(time.Second)
			state := backgroundState(task)
			if task.State() == shell.BgRunning {
				running++
				left := time.Until(task.Started.Add(task.Timeout)).Round(time.Second)
				if left < 0 {
					left = 0
				}
				if want == shell.TaskWait {
					fmt.Fprintf(&b, "  %s  waiting  %s ago  %s left  %s\n",
						task.ID, age, left, commandTitle(task.Command))
				} else {
					fmt.Fprintf(&b, "  %s  running pid %d  %s ago  %s of its %s left  %s\n",
						task.ID, task.PID, age, left, task.Timeout.Round(time.Second), commandTitle(task.Command))
				}
				continue
			}
			finished++
			if want == shell.TaskWait {
				fmt.Fprintf(&b, "  %s  %s  (%s)\n", task.ID, state, commandTitle(task.Command))
			} else {
				fmt.Fprintf(&b, "  %s  pid %d  %s  (%d bytes of output kept)\n", task.ID, task.PID, state, task.Bytes())
			}
		}
	}
	if env.Shells != nil {
		shells := env.Shells.List(env.SessionID)
		fmt.Fprintf(&b, "\nPersistent shells (%d):\n", len(shells))
		if len(shells) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, s := range shells {
			fmt.Fprintf(&b, "  %s  %s pid %d  %s\n", s.ID, s.State(), s.Pid(), s.Cwd())
		}
	}
	if env.Terminals != nil {
		ts := env.Terminals.List(env.SessionID)
		fmt.Fprintf(&b, "\nTerminals (%d):\n", len(ts))
		if len(ts) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, t := range ts {
			fmt.Fprintf(&b, "  %s  %s pid %d\n", t.ID, t.State(), t.Pid())
		}
	}
	// The limit is stated because hitting it is the one thing the model can do about
	// a refused command, and because "3 running" without a ceiling reads as free.
	fmt.Fprintf(&b, "\n%d running in this conversation (limit %d), %d finished ones still readable, %d tasks in total across all conversations.",
		running, env.Config.Shell.MaxBackground, finished, env.Background.Count())
	b.WriteString("\nFinished work is forgotten when a newer one needs the room, so read it before starting another. Commands and waits are stopped with op=kill; shells and terminals answer to their own tools.")
	return Result{Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes)}, nil
}

func backgroundRead(ctx context.Context, env *Env, a backgroundInput) (Result, error) {
	b, err := backgroundOwn(env, a.ID)
	if err != nil {
		return Result{}, err
	}
	max := a.Max
	if max <= 0 || max > env.Config.Shell.SessionOutputBytes {
		max = env.Config.Shell.SessionOutputBytes
	}
	text, next, dropped, state := b.Read(a.Cursor, max)
	// Waiting only makes sense while the command is still running; a finished one is
	// not going to produce anything new while the model watches.
	if wait := time.Duration(a.WaitMS) * time.Millisecond; wait > 0 && state == shell.BgRunning {
		if wait > backgroundReadWaitMax {
			wait = backgroundReadWaitMax
		}
		if err := b.Wait(ctx, wait); err != nil {
			return Result{}, err
		}
		text, next, dropped, state = b.Read(a.Cursor, max)
	}
	var out strings.Builder
	out.WriteString(strings.TrimRight(text, "\n"))
	if dropped > 0 {
		fmt.Fprintf(&out, "\n\n... (%d bytes no longer kept) ...\n", dropped)
	}
	fmt.Fprintf(&out, "\ncursor %d, %s", next, backgroundState(b))
	if readAt := b.ReadAt(); !readAt.IsZero() {
		fmt.Fprintf(&out, ", resultReadAt %s", readAt.Format(time.RFC3339Nano))
	}
	if state == shell.BgRunning {
		out.WriteString("\nStill running. Read again with this cursor, or wait longer.")
	} else if b.TaskKind == shell.TaskWait {
		out.WriteString("\nThe wait is done.")
	} else {
		out.WriteString("\nRead again only if more output is expected; the command is done.")
	}
	return Result{Output: clamp(env, out.String(), env.Config.Limits.ToolOutputBytes)}, nil
}

func backgroundKill(env *Env, a backgroundInput) (Result, error) {
	b, err := backgroundOwn(env, a.ID)
	if err != nil {
		return Result{}, err
	}
	// The kill takes the whole process group down, so a command that started a server
	// does not leave the server behind — which is the usual reason a model asks. It
	// goes through the registry because a stopped command is one more finished log,
	// and the bound is what keeps the ring from growing without end.
	if !env.Background.Kill(b) {
		return Result{Output: fmt.Sprintf("%s had already %s.", b.ID, strings.ToLower(backgroundState(b)))}, nil
	}
	emitBackgroundUpdate(env, b)
	if b.TaskKind == shell.TaskWait {
		return Result{Output: fmt.Sprintf("Cancelled background wait %s: %s.", b.ID, commandTitle(b.Command))}, nil
	}
	return Result{Output: fmt.Sprintf("Killed %s (pid %d and everything it started): %s.", b.ID, b.PID, commandTitle(b.Command))}, nil
}
