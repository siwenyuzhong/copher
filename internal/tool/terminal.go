package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/shell"
)

// Terminal runs a program on a real pseudo-terminal, for the ones that behave
// differently without one: they check whether standard output is a terminal, colour
// their work, or read keystrokes instead of lines.
type Terminal struct{}

// keystrokeSettle is how long a send waits for a machine to answer before the range it
// drew is recorded. It is a bound, not a pause: the wait ends at the first byte, so an
// ordinary echo costs the round trip, and only a keystroke that produces nothing costs the
// whole window. Long enough for a shell over a link with some distance in it, short enough
// that a model typing into a dead screen is not held.
const keystrokeSettle = 800 * time.Millisecond

func (Terminal) Name() string { return "terminal" }
func (Terminal) Description() string {
	return "Run an interactive program on a pseudo-terminal. Ops: spawn (a command line, run through the configured interpreter), send (keystrokes), snapshot (what it last drew), read (raw bytes since cursor), resize, wait, kill, list, attach (watch a live session this conversation did not open, which is read-only and asks about the machine it is on). A snapshot is the stripped tail of what the program wrote, so a full-screen program that repaints in place comes back as text rather than as a redrawn screen. A terminal opened on a remote host returns text with the escape sequences and the command markers taken out of it: the page a person watches keeps them, the model does not need them."
}
func (Terminal) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"op":{"type":"string","enum":["spawn","send","snapshot","read","resize","wait","kill","list","attach"]},
		"terminalId":{"type":"string"},
		"command":{"type":"string"},
		"host":{"type":"string","description":"For spawn: open this declared remote machine over ssh instead of a local shell"},
		"keys":{"type":"string"},
		"cwd":{"type":"string"},
		"cols":{"type":"integer"},
		"rows":{"type":"integer"},
		"waitMs":{"type":"integer"},
		"cursor":{"type":"integer"},
		"maxBytes":{"type":"integer"}
	},"required":["op"]}`)
}

// Mutating is false: reading what a program drew is not a change, and a snapshot
// must be able to run beside other tools. Only spawn and send execute anything, and
// both are authorised as shell actions.
func (Terminal) Mutating() bool { return false }

// Executes is true for the same reason: spawn and send run a program.
func (Terminal) Executes() bool { return true }

type terminalInput struct {
	Op         string `json:"op"`
	TerminalID string `json:"terminalId"`
	Command    string `json:"command"`
	Host       string `json:"host"`
	Keys       string `json:"keys"`
	Cwd        string `json:"cwd"`
	Cols       int    `json:"cols"`
	Rows       int    `json:"rows"`
	WaitMS     int    `json:"waitMs"`
	Cursor     int64  `json:"cursor"`
	Max        int    `json:"maxBytes"`
}

func (t Terminal) Authorize(in json.RawMessage) (string, []string, error) {
	var a terminalInput
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	switch a.Op {
	case "spawn":
		if host := strings.TrimSpace(a.Host); host != "" {
			if strings.TrimSpace(a.Command) == "" {
				// An interactive shell on another machine is not one command: anything
				// can be typed into it afterwards, and the person who agreed to open it
				// is the only check the far side gets. It is therefore never quiet, under
				// any name, and the resource says what it is rather than naming a command
				// that was never run.
				return policy.ActionShellRemoteOpaque, []string{policy.RemoteResource(host, "interactive shell")}, nil
			}
			action, resources, _ := policy.AuthorizeRemote(host, a.Command)
			return action, resources, nil
		}
		if strings.TrimSpace(a.Command) == "" {
			return "", nil, errors.New("command is required for spawn")
		}
		return "shell", policy.ShellSegments(a.Command), nil
	case "send":
		return "shell", []string{"terminal:send"}, nil
	case "attach":
		// Watching is weighed where it can be: the argument is a terminal id, and which
		// machine that id is a live shell on is only known with the registry in hand, so
		// the static layer says "a terminal read" and attach itself puts the machine in
		// front of the rule. Same arrangement as send.
		return "shell", []string{"terminal:attach"}, nil
	case "snapshot", "read", "list", "wait", "resize", "kill", "":
		return "shell", []string{"terminal:" + a.Op}, nil
	default:
		return "", nil, fmt.Errorf("unknown op %q", a.Op)
	}
}

func (t Terminal) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a terminalInput
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if env.Terminals == nil {
		return Result{}, errors.New("terminals are not configured")
	}
	wait := time.Duration(a.WaitMS) * time.Millisecond
	if wait < 0 {
		wait = 0
	}
	switch a.Op {
	case "spawn":
		return terminalSpawn(ctx, env, a)
	case "send":
		return terminalSend(ctx, env, a)
	case "snapshot":
		return terminalSnapshot(ctx, env, a, wait)
	case "read":
		return terminalRead(env, a)
	case "resize":
		return terminalResize(env, a)
	case "wait":
		return terminalWait(ctx, env, a, wait)
	case "kill":
		return terminalKill(ctx, env, a)
	case "list":
		return terminalList(env)
	case "attach":
		return terminalAttach(ctx, env, a, wait)
	default:
		return Result{}, fmt.Errorf("unknown op %q", a.Op)
	}
}

// terminalOf looks a terminal up and refuses one that belongs to another
// conversation.
func terminalOf(env *Env, id string) (*shell.Terminal, error) {
	t, err := env.Terminals.Get(id)
	if err != nil {
		return nil, err
	}
	if t.Scope != env.SessionID {
		return nil, fmt.Errorf("terminal %s belongs to another session", id)
	}
	return t, nil
}

func terminalSpawn(ctx context.Context, env *Env, a terminalInput) (Result, error) {
	cwd := env.Workdir
	if a.Cwd != "" {
		p, err := resolve(env, a.Cwd)
		if err != nil {
			return Result{}, err
		}
		cwd = p
	}
	cols, rows := a.Cols, a.Rows
	if limit := env.Config.Shell.MaxTerminals; limit > 0 && len(env.Terminals.List(env.SessionID)) >= limit {
		return Result{}, fmt.Errorf("this session already has %d terminals; kill one first", limit)
	}
	opt := shell.SpawnOptions{
		Scope: env.SessionID,
		Cwd:   cwd,
		Cols:  cols,
		Rows:  rows,
	}
	if host := strings.TrimSpace(a.Host); host != "" {
		// A remote terminal is one ssh session held open on a pseudo-terminal, which
		// is what makes it watchable: the bytes the far side draws arrive on the same
		// ring a local terminal uses, so a person reading the terminal page is seeing
		// the server's own output rather than a summary of it written afterwards.
		if a.Cwd != "" {
			return Result{}, errors.New("cwd is a path on this machine; run cd inside the remote shell instead")
		}
		plan, err := remoteTerminalPlan(ctx, env, host, a.Command)
		if err != nil {
			return Result{}, err
		}
		prog, target := plan.prog, plan.target
		if cols <= 0 {
			cols = env.Config.RemoteView().TerminalCols
		}
		if rows <= 0 {
			rows = env.Config.RemoteView().TerminalRows
		}
		opt.Program = &prog
		opt.Host = target.alias
		opt.RemoteSession = plan.Session
		opt.Cols, opt.Rows = cols, rows
		opt.Cwd = ""
	} else {
		l, err := shell.LauncherFor(env.Config.Shell.Interpreter)
		if err != nil {
			return Result{}, err
		}
		// A terminal is one program on one pseudo-terminal, so the machine is named on
		// the spawn rather than carried by a launcher: there is no command-by-command
		// protocol here for the launcher to apply a boundary to.
		m, err := env.containerMachine(ctx, cwd)
		if err != nil {
			return Result{}, err
		}
		opt.Command = a.Command
		opt.Launcher = l
		opt.Sandbox = env.sandbox()
		opt.Container = m
	}
	t, err := env.Terminals.Spawn(ctx, opt)
	if err != nil {
		return Result{}, err
	}
	// The first read is what tells the caller whether the program is at a prompt or
	// already gone, so a short wait is worth it here.
	if err := t.Wait(ctx, 700*time.Millisecond); err != nil {
		return Result{}, err
	}
	c, r := t.Size()
	where := a.Command
	advice := ""
	if t.Host != "" {
		// A remote login shell has no command line to name, and the thing worth saying
		// instead is how it is being held open: a shell inside a far-side session survives
		// this connection and a bare one does not, which changes what a person waiting for
		// a long build should do next.
		if where == "" {
			if t.RemoteSession != "" {
				where = "an interactive shell on " + t.Host + ", kept open in its session " + t.RemoteSession
			} else {
				where = "an interactive shell on " + t.Host + ", which ends with this connection"
			}
		} else {
			where = t.Host + ": " + where
		}
		// A login shell that is gone by the time the first read comes back never became a
		// session. ssh prints why in its own vocabulary, and whoever reads a spawn line has
		// not seen that print, so the state of the credentials on this machine is said here
		// rather than left inside the screen. A terminal that was given a program to run
		// finishes on purpose, so this is only about the one that was asked to stay open.
		if a.Command == "" && t.State() == shell.StateExited {
			if rt, err := resolveRemote(env, t.Host); err == nil {
				advice = credentialNote(ctx, env, rt)
			}
		}
	}
	// A session a person can attach to is only useful if they know the command, so the
	// answer gives it. The takeover happens on the server, where the work is, rather than
	// through a protocol designed here for forwarding keystrokes.
	guidance := ""
	if t.RemoteSession != "" {
		guidance = "\nIt survives this connection: run `tmux attach -t " + t.RemoteSession +
			"` on " + t.Host + " to watch or take over, and `tmux kill-session -t " + t.RemoteSession + "` to end it."
	}
	if advice != "" {
		guidance += "\n" + advice
	}
	// A session opened on another machine is the trail's pointer to it: everything this
	// call moved on the raw stream sits between the first byte and wherever the ring
	// has got to by the time the prompt came back. The bytes themselves are not copied
	// into the row — the page a person watches is fed the same stream, and a copy in
	// the database would be a second version of the evidence that nothing keeps in
	// step. A local terminal is left out of the row: its entry only exists when
	// something was weighed, and what was weighed was a command on this machine.
	data := map[string]any{TerminalArtifact: terminalRef(t, 0, t.End())}
	if t.Host != "" {
		data[AuditArtifact] = core.AuditOutcome{
			TerminalID: t.ID, OffsetStart: 0, OffsetEnd: t.End(),
			HostLog: hostLogFor(env.Config.RemoteView()), RemoteSession: t.RemoteSession,
		}
	}
	return Result{Output: fmt.Sprintf("Terminal %s running %s at %dx%d (pid %d).%s\n%s",
		t.ID, where, c, r, t.Pid(), guidance, tail(t, 4<<10)), Data: data}, nil
}

func terminalSend(ctx context.Context, env *Env, a terminalInput) (Result, error) {
	t, err := terminalOf(env, a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	keys := a.Keys
	if keys == "" {
		return Result{}, errors.New("keys are required for send")
	}
	// One driver at a time. A person who took the keyboard from the page is not going
	// to be typed over, and the model is told so in words it can act on rather than
	// left to wonder why its keystrokes did not land.
	if env.Terminals.Drive(t.ID) == shell.DrivePage {
		return Result{}, errors.New("terminal " + t.ID + " is being typed into from the terminal page; ask the user to hand it back before sending keystrokes")
	}
	// Keystrokes that end a line are a command. Everything else — a name typed so far,
	// an arrow key, Ctrl-C — is motion in a prompt the far side has not accepted yet, and
	// weighing it would ask a person to approve a string that says nothing about what will
	// run. Where the command is a machine other than this one, the line is put to the same
	// rule as a shell call on it would be, because the permission layer was handed a
	// terminal id and could not know which server it names.
	submits := strings.ContainsAny(keys, "\n\r")
	if t.Host != "" && submits {
		// Keys arrive as the JSON string the caller wrote, so control characters are
		// spelled with the escapes JSON itself provides ("\\u001b" for Escape) and the line
		// the far shell is about to accept is readable here.
		line := strings.TrimSpace(strings.TrimRight(keys, "\r\n"))
		if line != "" {
			if err := gateRemote(ctx, env, t.Host, line); err != nil {
				return Result{}, err
			}
		}
	}
	env.Terminals.TakeDrive(t.ID, shell.DriveAgent)
	before := t.End()
	if err := t.Send(keys); err != nil {
		return Result{Output: "terminal " + t.ID + ": " + err.Error()}, nil
	}
	// Where the screen has got to. A machine on the other end of a network answers a
	// keystroke a round trip later than this one does, so the range that names what the
	// keystroke did is taken after the wait rather than at the moment of writing it; a
	// local program has echoed by the time the call comes back, and holding a keystroke for
	// the length of a network timeout would be paying for a distance that is not there.
	after := t.End()
	if t.Host != "" {
		after = t.Settle(ctx, before, keystrokeSettle)
	}
	data := map[string]any{TerminalArtifact: terminalRef(t, before, after)}
	if t.Host != "" {
		data[AuditArtifact] = core.AuditOutcome{
			TerminalID: t.ID, OffsetStart: before, OffsetEnd: after,
			HostLog: hostLogFor(env.Config.RemoteView()), RemoteSession: t.RemoteSession,
		}
	}
	return Result{Output: fmt.Sprintf("Sent %d bytes to %s.", len(keys), t.ID), Data: data}, nil
}

func terminalSnapshot(ctx context.Context, env *Env, a terminalInput, wait time.Duration) (Result, error) {
	t, err := terminalOf(env, a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	if wait > 0 {
		if err := t.Wait(ctx, wait); err != nil {
			return Result{}, err
		}
	}
	max := a.Max
	if max <= 0 {
		max = 8 << 10
	}
	return Result{Output: clamp(env, driveNotice(env, t)+tail(t, max), env.Config.Limits.ToolOutputBytes)}, nil
}

func terminalRead(env *Env, a terminalInput) (Result, error) {
	t, err := terminalOf(env, a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	text, next, dropped, state := t.Read(a.Cursor, a.Max)
	// The cursor is an offset into the raw stream, which is what a person seeking back
	// to a moment on the terminal page needs, so the bytes are projected after the read
	// rather than replaced in it.
	if t.Host != "" {
		text = projectForModel(t, shell.StripSequences(text))
	}
	var b strings.Builder
	b.WriteString(driveNotice(env, t))
	b.WriteString(text)
	if dropped > 0 {
		fmt.Fprintf(&b, "\n... (%d bytes no longer kept) ...\n", dropped)
	}
	fmt.Fprintf(&b, "\ncursor %d, state %s\n", next, state)
	return Result{Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes)}, nil
}

func terminalResize(env *Env, a terminalInput) (Result, error) {
	t, err := terminalOf(env, a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	if err := t.Resize(a.Cols, a.Rows); err != nil {
		return Result{}, err
	}
	return Result{Output: fmt.Sprintf("Terminal %s is now %dx%d.", t.ID, a.Cols, a.Rows)}, nil
}

func terminalWait(ctx context.Context, env *Env, a terminalInput, wait time.Duration) (Result, error) {
	t, err := terminalOf(env, a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	if wait <= 0 {
		wait = env.Config.Shell.RunWait()
	}
	if err := t.Wait(ctx, wait); err != nil {
		return Result{}, err
	}
	if t.State() != shell.StateExited {
		return Result{Output: fmt.Sprintf("Terminal %s is still running after %s.", t.ID, truncateDuration(wait))}, nil
	}
	return Result{Output: fmt.Sprintf("Terminal %s exited.\n%s", t.ID, tail(t, 4<<10))}, nil
}

func terminalKill(ctx context.Context, env *Env, a terminalInput) (Result, error) {
	t, err := terminalOf(env, a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	// A terminal whose far side holds the work in a session of its own needs two things
	// ended, and the second is a change on a machine that the call's own argument never
	// named: closing the local connection leaves a tmux session running a shell there
	// until somebody finds it by hand. So the session is ended too, and asked about under
	// the same rule any other command on that host is, because "kill the terminal" was
	// agreed to as a local act and this is not one.
	if t.RemoteSession != "" {
		cmd, err := shell.TmuxKillCommand(t.RemoteSession)
		if err != nil {
			return Result{}, err
		}
		if err := gateRemote(ctx, env, t.Host, cmd); err != nil {
			return Result{}, err
		}
		if _, err := runPlain(ctx, env, t.Host, cmd); err != nil {
			return Result{}, fmt.Errorf("terminal %s was closed here, but %s would not end its session %s: %w",
				t.ID, t.Host, t.RemoteSession, err)
		}
	}
	env.Terminals.Remove(t.ID)
	return Result{Output: fmt.Sprintf("Terminal %s killed.", t.ID)}, nil
}

func terminalList(env *Env) (Result, error) {
	list := env.Terminals.List(env.SessionID)
	if len(list) == 0 {
		return Result{Output: "No terminals."}, nil
	}
	var b strings.Builder
	for _, t := range list {
		c, r := t.Size()
		// Which machine a session is on is part of the row: a conversation holding one
		// local shell and two remote ones cannot otherwise act on the right one.
		where := ""
		if t.Host != "" {
			where = "  on " + t.Host
		}
		fmt.Fprintf(&b, "%s  %-8s pid %-7d %dx%d%s\n", t.ID, t.State(), t.Pid(), c, r, where)
	}
	fmt.Fprintf(&b, "%d alive in this conversation, %d in total", len(list), env.Terminals.Count())
	return Result{Output: b.String()}, nil
}

// terminalAttach looks at a live session this conversation did not open.
//
// A terminal is the one thing in the toolset that keeps running after the call that made
// it, so there is something to look at: an agent driving a build on a server, a monitor
// left open on purpose, another conversation's shell. Whether that is worth an ask splits
// on the machine rather than on the conversation. Another session's local program is
// refused outright — the output belongs to that conversation and nothing in it needs a
// second reader. Another session's remote shell is the case the page exists for: the work
// is happening on a server somebody approved reaching, and a person watching it is the
// point, so the host is asked about once and the answer can be kept.
func terminalAttach(ctx context.Context, env *Env, a terminalInput, wait time.Duration) (Result, error) {
	if strings.TrimSpace(a.TerminalID) == "" {
		return Result{}, errors.New("terminalId is required for attach")
	}
	t, err := env.Terminals.Get(a.TerminalID)
	if err != nil {
		return Result{}, err
	}
	own := t.Scope == env.SessionID
	if !own {
		if t.Host == "" {
			return Result{}, fmt.Errorf("terminal %s belongs to another session", t.ID)
		}
		if err := gateAttach(ctx, env, t); err != nil {
			return Result{}, err
		}
	}
	if wait > 0 {
		if err := t.Wait(ctx, wait); err != nil {
			return Result{}, err
		}
	}
	max := a.Max
	if max <= 0 {
		max = 8 << 10
	}
	// The offsets are taken after the wait: what a watcher is pointed at is the screen as
	// it looked when the watcher looked, not as it looked when the call arrived.
	end := t.End()
	where := "this machine"
	if t.Host != "" {
		where = t.Host
	}
	who := "your own session on " + where
	if !own {
		who = where + ", opened by " + t.Scope
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Watching terminal %s (%s, %s) read-only.\n", t.ID, who, t.State())
	if note := driveNotice(env, t); note != "" {
		b.WriteString(note)
	}
	b.WriteString(tail(t, max))
	if !own {
		// A reader who does not know they cannot type writes keystrokes into a session
		// that is not theirs and reads the refusal as a broken tool.
		b.WriteString("\n(the keyboard is not yours: the conversation that opened this terminal drives it, or a person who took it from the terminal page)")
	}
	return Result{
		Output: clamp(env, b.String(), env.Config.Limits.ToolOutputBytes),
		Data: map[string]any{
			TerminalArtifact: terminalRef(t, 0, end),
			// The row the gate wrote for the watch gets the same pointer the card does:
			// a trail that says "looked at prod-web" without saying which session and
			// which bytes is answering a question nobody asked.
			AuditArtifact: core.AuditOutcome{
				TerminalID: t.ID, OffsetStart: 0, OffsetEnd: end,
				HostLog: hostLogFor(env.Config.RemoteView()), RemoteSession: t.RemoteSession,
			},
		},
	}, nil
}

// gateAttach puts a live view of another machine in front of the permission layer.
//
// The resource names the terminal rather than a command because a command is not what is
// being looked at, and it carries the host because a yes given about the staging box is
// not an answer about production. A host-wide `{attach_remote, "prod-web:*", allow}` is
// therefore the thing a team writes when it wants its agent to watch builds on one
// machine, and it says nothing about any other.
func gateAttach(ctx context.Context, env *Env, t *shell.Terminal) error {
	if env.Ask == nil {
		return nil
	}
	d, err := env.Ask(ctx, core.PermissionCheck{
		Action:    policy.ActionAttachRemote,
		Resources: []string{policy.RemoteResource(t.Host, "terminal "+t.ID)},
		Title:     "watch terminal " + t.ID + " on " + t.Host + " (opened by " + t.Scope + ")",
		CallID:    env.CallID,
	})
	if err != nil {
		return err
	}
	if d == core.DecisionReject {
		return fmt.Errorf("watching terminal %s on %s was refused", t.ID, t.Host)
	}
	return nil
}

// terminalRef is the pointer a call leaves at the bytes it moved or looked at.
//
// The range is named rather than the text repeated: the ring behind a terminal holds the
// control sequences a renderer needs and a transcript does not, and a copy of a server's
// screen in a chat line goes stale the moment the screen does.
func terminalRef(t *shell.Terminal, from, to int64) core.TerminalRef {
	cols, rows := t.Size()
	return core.TerminalRef{
		TerminalID: t.ID, Scope: t.Scope, Host: t.Host, State: string(t.State()),
		RemoteSession: t.RemoteSession, OffsetStart: from, OffsetEnd: to,
		Columns: cols, Rows: rows, StartedAt: t.Started,
	}
}

// driveNotice is the line a model sees before output it did not cause.
//
// A terminal whose keyboard was taken from the page produces a screen the agent cannot
// explain from its own actions, and a conclusion drawn from that is wrong in a way that
// looks perfectly reasonable from inside the transcript. Saying so is the whole of the
// fix; the bytes themselves must not be hidden, because a person watching would then see
// something the model does not.
func driveNotice(env *Env, t *shell.Terminal) string {
	if env == nil || env.Terminals == nil || env.Terminals.Drive(t.ID) != shell.DrivePage {
		return ""
	}
	return "[the terminal page is driving this session: the output below includes keystrokes that are not yours]\n"
}

// tail is the last thing a terminal drew, which is the only part worth showing: a
// program that has been running for an hour has more history than a reply needs.
func tail(t *shell.Terminal, max int) string {
	snap := projectForModel(t, t.Snapshot(max))
	if snap == "" {
		return "(no output yet)"
	}
	return snap
}

// projectForModel is the second of the two projections a remote terminal's bytes
// need.
//
// The terminal page is fed the raw stream, because a person watching a server has to
// see the screen the server draws, and because that stream is the evidence kept in the
// audit. A model gets neither: the boundary markers are our own bookkeeping rather than
// anything the machine said, and a transcript of a screenful of cursor movement is not
// something it can read.
//
// A snapshot arrives already rendered — it is a screen, not a stream — so only the
// markers come out of it here. `read` is the raw stream and strips everything
// non-textual before it, at its own call site.
//
// A local terminal is left alone. Its bytes came from this machine, the tool's contract
// says `read` returns what was written, and the sequences a model has to wade through
// there are the ones its own commands asked for.
func projectForModel(t *shell.Terminal, s string) string {
	if t == nil || t.Host == "" || s == "" {
		return s
	}
	return shell.StripSentinels(s)
}
