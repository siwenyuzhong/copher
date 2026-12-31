package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/shell"
)

// Shell executes a command in the user's shell.
type Shell struct{}

// orphanPipeGrace bounds how long Wait keeps draining output after the command
// itself exited while something it backgrounded still holds the pipes. Without
// it exec's Cancel is already disarmed at that point and an interrupt or deadline
// reaches no process at all.
const orphanPipeGrace = 2 * time.Second

func (Shell) Name() string { return "shell" }
func (Shell) Description() string {
	return "Run a shell command in the working directory. A foreground call waits until the command exits; use background=true for servers, watchers, builds, tests, downloads and anything else expected to take more than about 30 seconds, then read or stop it with the background tool. Do not use sleep to wait for a long command: start it in the background and check its output instead. Prefer workdir over cd. Set shellId to run in a persistent shell instead, which keeps its directory and environment between calls. Set host to run on a declared remote machine over ssh: reading a server stays as quiet as reading a file, and anything that writes to it is put to the person first. Timeouts: foreground defaults to 2m and is capped by limits.toolTimeout (default 5m) — a larger request is clamped, so a download that needs longer belongs in background=true with an explicit timeout, which is not capped by limits.toolTimeout."
}
func (Shell) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"command":{"type":"string"},"workdir":{"type":"string"},"host":{"type":"string","description":"Run on this declared remote machine over ssh instead of on this one"},"timeout":{"type":"integer","description":"Timeout in milliseconds. Foreground: default 2m, capped by limits.toolTimeout (default 5m). Background: default 2m, may be set much higher for long downloads/clones; not capped by limits.toolTimeout."},"background":{"type":"boolean","description":"Run detached and return immediately. Use for servers, watchers, builds, tests, downloads and other work expected to take more than about 30 seconds. Read or stop it later with the background tool."},"shellId":{"type":"string","description":"Run in this persistent shell instead of a new process"}},"required":["command"]}`)
}
func (Shell) Mutating() bool { return true }

// Steerable is the soft mode: a running command is the one piece of work where
// an interruption has a graded answer. SIGINT lets the program stop what it
// started, flush what it has, and say something on the way out — the call stays
// alive to read that, which is exactly what the model needs to know that the
// user changed the plan. Killing the group is the deadline's answer, not this
// one. Persistent shells (shellId) and terminals keep their own semantics and
// are not interrupted mid-command: the steer waits for their step boundary.
func (Shell) Steerable() string { return SteerSoft }
func (Shell) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Command string `json:"command"`
		Host    string `json:"host"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", nil, fmt.Errorf("command is required")
	}
	if host := strings.TrimSpace(a.Host); host != "" {
		// A command on another machine is asked about under its own actions, with the
		// host named inside every resource. Both halves are load-bearing: an approval
		// given while a person was looking at a staging box must not become the answer
		// for the same command on production, and a stored `shell` approval cannot
		// reach a remote request at all, because the actions are different ones.
		action, resources, _ := policy.AuthorizeRemote(host, a.Command)
		return action, resources, nil
	}
	// The same guarantee has to hold when the model types `ssh prod ...` into the
	// local line instead of naming the host in its argument. One spelling is not
	// more trustworthy than the other, and a side door that skips the inventory's
	// labels, per-machine approvals and bypass floor makes the inventory decoration.
	if action, resources, ok := routeTransports(a.Command); ok {
		return action, resources, nil
	}
	return "shell", policy.ShellSegments(a.Command), nil
}

// routeTransports authorizes a compound local line by its parts. A segment whose
// head reaches another machine — through ssh, scp, sftp or rsync, with or without
// sshpass or a privilege wrapper in front — is put to the person under the same
// remote actions and the same host-named resources as the identical command typed
// through the `host` argument.
//
// The whole call takes the worst answer its segments deserve, local ones included:
// `ssh prod uptime && rm -rf out/` may not ride in under the first half's quiet
// read. Local segments stay in the resource list so the person reads everything
// the approval covers, though a configured `{shell, "rm *", deny}` is answered by
// the remote ask instead, which is never looser.
//
// ok is false when no segment reaches out, and the line keeps the plain local
// answer it has always had.
func routeTransports(command string) (string, []string, bool) {
	worst := policy.ActionShellRemoteRead
	seen := map[string]bool{}
	var resources []string
	add := func(items []string) {
		for _, r := range items {
			if r != "" && !seen[r] {
				seen[r] = true
				resources = append(resources, r)
			}
		}
	}
	raise := func(action string) {
		if remoteActionRank(action) > remoteActionRank(worst) {
			worst = action
		}
	}
	found := false
	for _, seg := range policy.ShellSegments(command) {
		host, remote, label, _, isTransport := policy.RemoteTransport(seg)
		if !isTransport {
			if risk, _ := policy.Classify(seg); risk != policy.RiskReadOnly {
				if risk == policy.RiskOpaque {
					raise(policy.ActionShellRemoteOpaque)
				} else {
					raise(policy.ActionShellRemote)
				}
			}
			add([]string{seg})
			continue
		}
		found = true
		if remote == "" {
			// An interactive ssh, or bytes moving between machines whose direction
			// the line does not settle: the effect cannot be judged from its text,
			// so it asks. The resource names the machine and the credential-free
			// line — the password sshpass was handed is never part of what gets
			// stored with an approval.
			raise(policy.ActionShellRemoteOpaque)
			add([]string{policy.RemoteResource(host, label)})
			continue
		}
		action, rs, _ := policy.AuthorizeRemote(host, remote)
		raise(action)
		add(rs)
	}
	if !found {
		return "", nil, false
	}
	return worst, resources, true
}

// remoteActionRank orders the three remote actions by how much they have to be
// asked about, so a line that mixes a quiet read with an unreadable write gets
// the write's answer.
func remoteActionRank(action string) int {
	switch action {
	case policy.ActionShellRemoteRead:
		return 0
	case policy.ActionShellRemote:
		return 1
	default:
		return 2
	}
}

// shellInput is the decoded argument set.
type shellInput struct {
	Command    string   `json:"command"`
	Workdir    string   `json:"workdir"`
	Host       string   `json:"host"`
	Timeout    int      `json:"timeout"`
	Background flexBool `json:"background"`
	ShellID    string   `json:"shellId"`
}

// flexBool is a bool that also reads the string spellings a model writes —
// "True" from Python habits, "false", "1". A strict decode fails the whole call
// over the spelling, and the retry tends to reach for nohup and `&` instead,
// which leaves orphaned servers behind. The value's meaning is never in doubt;
// only its JSON type was wrong.
type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	var native bool
	if err := json.Unmarshal(data, &native); err == nil {
		*b = flexBool(native)
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "yes", "on":
			*b = true
		case "false", "0", "no", "off", "":
			*b = false
		default:
			return fmt.Errorf("background must be a boolean, got %q", s)
		}
		return nil
	}
	var n float64
	if err := json.Unmarshal(data, &n); err == nil {
		*b = n != 0
		return nil
	}
	return fmt.Errorf("background must be a boolean, got %s", data)
}

func (t Shell) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a shellInput
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(a.Host) != "" {
		return shellOnHost(ctx, env, a)
	}
	// A line that reaches a declared machine through a bare ssh goes through that
	// machine's pipeline, credentials and all — the approval this call already got
	// named the host, and the saved secret is the answer the local ssh never had.
	if r, note, ok := reroutedRemote(env, a); ok {
		res, err := shellOnHost(ctx, env, r)
		if strings.TrimSpace(res.Output) != "" {
			res.Output = note + "\n" + res.Output
		} else {
			res.Output = note
		}
		return res, err
	}
	wd := env.Workdir
	if a.Workdir != "" {
		p, err := resolve(env, a.Workdir)
		if err != nil {
			return Result{}, err
		}
		wd = p
	}
	l, err := shell.LauncherFor(env.Config.Shell.Interpreter)
	if err != nil {
		return Result{}, err
	}
	if a.ShellID != "" {
		return shellInSession(ctx, env, a)
	}
	timeout := time.Duration(a.Timeout) * time.Millisecond
	if timeout <= 0 {
		timeout = env.Config.Limits.ShellTimeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	// A foreground call is also bounded by the per-tool ceiling, which the model
	// cannot see from inside the call. Clamping here makes the deadline that fires
	// the one reported: a requested timeout above the cap would otherwise run past
	// it and come back labelled with a number the model never asked for.
	requested := timeout
	if !a.Background && env.Config.Limits.ToolTimeout > 0 && timeout > env.Config.Limits.ToolTimeout {
		timeout = env.Config.Limits.ToolTimeout
	}
	// The launcher is where the boundary is decided: inside a container it already
	// carries the machine and the deadline the command is given in there, and on
	// the host env.sandbox hands back the process profile the configuration names.
	// Asking the launcher for the argv either way is what keeps a command that was
	// supposed to be isolated from silently arriving unisolated.
	cl, err := env.container(ctx, l, wd, timeout)
	if err != nil {
		return Result{}, err
	}
	exe, args, err := cl.SandboxOneShot(env.sandbox(), a.Command)
	if err != nil {
		// A command that was supposed to be confined must not run unconfined, so the
		// refusal is the answer rather than a warning beside the output. The reason
		// is already in the error: which boundary was asked for, and why it failed.
		return Result{}, err
	}
	limit := env.Config.Limits.ToolOutputBytes
	if a.Background {
		return shellInBackground(ctx, env, a, exe, args, wd, env.sandbox(), timeout)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	cmd := exec.CommandContext(runCtx, exe, args...)
	cmd.Dir = wd
	cmd.Env = shell.WithUTF8Locale(append(os.Environ(), "COPHER_SESSION="+env.SessionID))
	sink := newOutSink(limit)
	cmd.Stdout = sink
	cmd.Stderr = sink
	shell.SetProcGroup(cmd)
	// The deadline has to take the whole group down rather than just the shell, or a
	// command that started a server leaves the server behind as an orphan.
	cmd.Cancel = func() error {
		shell.KillGroup(cmd)
		return nil
	}
	// exec disarms Cancel the moment the direct child exits: Wait takes the watch
	// result first, so a background orphan holding the output pipes parks Wait
	// forever and a later cancel (interrupt, deadline) kills nothing. Bound the
	// orphan drain as the last resort; the watcher below is the layer that fires
	// while the pipes are still held.
	cmd.WaitDelay = orphanPipeGrace

	// Start and Wait rather than Run, because the steer watcher has to exist
	// between them: the command must be running for its group to receive the
	// signal, and the call must keep waiting after one. CommandContext's own
	// Cancel only fires when runCtx ends — steering must not end the call, so
	// this watches the wake generations directly and leaves the deadline to the
	// context it was always wired to.
	err = cmd.Start()
	if err == nil {
		stop := make(chan struct{})
		go func() {
			select {
			case <-stop:
			case <-runCtx.Done():
				shell.KillGroup(cmd)
			}
		}()
		if env.SteerWake != nil {
			wstop := make(chan struct{})
			defer close(wstop)
			go func() {
				for {
					wake := env.SteerWake()
					select {
					case <-wstop:
						return
					case <-wake:
						shell.InterruptGroup(cmd)
					}
				}
			}()
		}
		err = cmd.Wait()
		close(stop)
	}
	ctxErr := runCtx.Err()
	cancel()
	out := sink.result(env)
	if ctxErr == context.DeadlineExceeded {
		msg := fmt.Sprintf("command timed out after %s and was stopped", timeout)
		if requested > timeout {
			msg += fmt.Sprintf(" (requested %s was capped by limits.toolTimeout=%s)", requested, timeout)
		}
		msg += "; if it is a server or another process that does not exit on its own, run it with background=true instead of waiting for it — a background command accepts a larger timeout and is not capped by limits.toolTimeout"
		return Result{Output: clamp(env, out, limit)}, errors.New(msg)
	}
	if err != nil {
		if errors.Is(err, exec.ErrWaitDelay) {
			// The command itself exited; only processes it backgrounded kept the
			// output pipes open past the grace. They are detached now, not stopped:
			// saying so is what keeps the model from believing a server died with
			// the call, or from waiting on a pipe that will never close.
			note := fmt.Sprintf("\n(command exited; background process(es) it left behind kept the output open and were detached after %s — they are still running. Use background=true for servers and other processes that do not exit on their own.)", orphanPipeGrace)
			return Result{Output: clamp(env, out+note, limit)}, nil
		}
		code := -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
			if code < 0 && ee.ProcessState != nil {
				// A negative code is the shape of a signal. "exit -1" tells
				// the model nothing; the state's own string — "signal:
				// interrupt" — tells it the group received the stop the user
				// asked for, which is the difference between retrying the
				// command and reading the steering message.
				return Result{Output: clamp(env, out, limit)},
					fmt.Errorf("command terminated (%s): %s", ee.ProcessState.String(), clipLines(out, 800))
			}
		}
		return Result{Output: clamp(env, out, limit)},
			fmt.Errorf("command failed (exit %d): %s", code, clipLines(out, 800))
	}
	if strings.TrimSpace(out) == "" {
		out = "(no output)"
	}
	return Result{Output: clamp(env, out, limit)}, nil
}

// shellInBackground hands a command to the registry of detached commands, which is
// what lets it be read back and stopped later instead of being a pid inside a line
// of text. The registry drops the turn's context on purpose: a command asked to
// outlive the turn that started it would otherwise be killed as soon as the answer
// is in.
func shellInBackground(ctx context.Context, env *Env, a shellInput, exe string, args []string, wd string, sb *shell.Sandbox, timeout time.Duration) (Result, error) {
	if env.Background == nil {
		return Result{}, errors.New("background commands are not configured")
	}
	// A completion notice is read by a person, not by the model, so it gets the
	// smaller of the two budgets and the preview leaves room for its own truncation
	// notice. The registry keeps its own ring, which is what the model reads.
	sink := newOutSink(4000)
	b, err := env.Background.Start(ctx, shell.BackgroundOptions{
		Scope:   env.SessionID,
		Command: a.Command,
		Exe:     exe,
		Args:    args,
		Dir:     wd,
		Env:     shell.WithUTF8Locale(append(os.Environ(), "COPHER_SESSION="+env.SessionID)),
		Timeout: timeout,
		Output:  sink,
		Ring:    env.Config.Shell.SessionOutputBytes,
		Max:     env.Config.Shell.MaxBackground,
		Sandbox: sb,
	})
	if err != nil {
		sink.discard()
		return Result{}, err
	}
	emitBackgroundUpdate(env, b)
	go func() {
		// The wait is detached like the command: the notice belongs to the
		// conversation, not to the turn that happened to start it.
		_ = b.Wait(context.WithoutCancel(ctx), 0)
		emitBackgroundUpdate(env, b)
		// After the update, never before: the listing a person and the next turn
		// read must already say the task is finished, so a follow-up that starts
		// here cannot find it still marked running.
		backgroundFinished(env, b)
		level, status := "info", "finished"
		switch b.Kind() {
		case shell.ExitTimeout:
			level, status = "error", fmt.Sprintf("killed: the %s limit was reached", timeout)
		case shell.ExitError:
			level, status = "error", "exited with error: "+b.Detail()
		case shell.ExitKilled:
			// The model asked for this, so it is news rather than a failure.
			status = "killed"
		}
		// A notice is only a block in the transcript when it carries a body, so the
		// command's own output goes in one rather than in an extra field. The handle
		// shares the first line with how it ended rather than trailing the preview:
		// the preview is the part that gets truncated, and a notice that lost the name
		// of the log it is summarising leaves the reader nothing to ask for.
		if env.Notify != nil {
			title := "后台命令已结束：" + commandTitle(a.Command)
			env.Notify(core.EvNotice, map[string]any{
				"level": level, "message": title, "title": title,
				"body": clamp(env, fmt.Sprintf("%s (%s)\n%s",
					status, b.ID, sink.result(env)), 4<<10),
			})
		} else {
			sink.discard()
		}
	}()
	return Result{Output: fmt.Sprintf("Started background command %s (pid %d): %s, bounded by %s. Read it with the background tool (op=read, id=%s), stop it with op=kill.",
		b.ID, b.PID, a.Command, timeout, b.ID)}, nil
}

// shellInSession runs the command in a shell that stays alive, which is what makes
// a cd or an exported variable matter for the next call. The shell tool is
// mutating, so a command sent here cannot overlap with an edit the way the
// non-mutating shell_session tool's can.
func shellInSession(ctx context.Context, env *Env, a shellInput) (Result, error) {
	if env.Shells == nil {
		return Result{}, errors.New("persistent shells are not configured")
	}
	if a.Workdir != "" {
		return Result{}, errors.New("a persistent shell keeps its own directory: run cd in it instead of passing workdir")
	}
	s, err := env.Shells.Get(a.ShellID)
	if err != nil {
		return Result{}, err
	}
	if s.Scope != env.SessionID {
		return Result{}, fmt.Errorf("shell %s belongs to another session", s.ID)
	}
	wait := time.Duration(a.Timeout) * time.Millisecond
	if a.Background {
		// Handed over and left running: the shell keeps the process, so the caller
		// polls it instead of waiting out a timeout here.
		wait = 0
	} else if wait <= 0 {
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

// commandTitle names a command in a notice without letting its own newlines turn
// the notice head into several lines.
func commandTitle(cmd string) string {
	line := strings.TrimSpace(cmd)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i] + " …"
	}
	if r := []rune(line); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return line
}

func clipLines(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// cappedBuffer keeps the head and tail of a stream within a byte budget.
type cappedBuffer struct {
	mu    sync.Mutex
	max   int
	head  []byte
	tail  []byte
	total int
}

func newCappedBuffer(max int) *cappedBuffer {
	if max <= 0 {
		max = 64 << 10
	}
	return &cappedBuffer{max: max}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += n
	half := b.max / 2
	if len(b.head) < half {
		k := half - len(b.head)
		if k > len(p) {
			k = len(p)
		}
		b.head = append(b.head, p[:k]...)
		p = p[k:]
	}
	if len(p) > 0 {
		b.tail = append(b.tail, p...)
		if len(b.tail) > b.max-half {
			b.tail = b.tail[len(b.tail)-(b.max-half):]
		}
	}
	return n, nil
}

func (b *cappedBuffer) String() string {
	return b.render("")
}

// over reports whether the stream outgrew the budget, which is the point where
// only a saved copy can still answer "what did the rest say".
func (b *cappedBuffer) over() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total > b.max
}

// render builds the preview. path names the file that holds the bytes head and
// tail dropped; without it the notice can only count them.
func (b *cappedBuffer) render(path string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.total <= b.max {
		return string(b.head) + string(b.tail)
	}
	return string(b.head) + noteFor(b.total-len(b.head)-len(b.tail), path) + string(b.tail)
}

// outSink collects a command's output twice over: a capped preview in memory and
// the full bytes on disk. The preview throws the middle away as it is written, so
// without the file there would be nothing left to hand back for a long output.
type outSink struct {
	buf  *cappedBuffer
	file *os.File
}

func newOutSink(budget int) *outSink {
	s := &outSink{buf: newCappedBuffer(previewBudget(budget))}
	// A file that cannot be created costs the spill, not the command.
	if f, err := os.CreateTemp("", "copher-out-*"); err == nil {
		s.file = f
	}
	return s
}

func (s *outSink) Write(p []byte) (int, error) {
	n, err := s.buf.Write(p)
	if s.file != nil {
		if _, ferr := s.file.Write(p); ferr != nil {
			s.file.Close()
			s.file = nil
		}
	}
	return n, err
}

// result closes the sink and returns the text to hand on: the preview, with the
// spilled file named in its notice whenever the command outgrew the preview.
func (s *outSink) result(env *Env) string {
	if s.file == nil {
		return s.buf.render("")
	}
	name := s.file.Name()
	over := s.buf.over()
	s.file.Close()
	s.file = nil
	path := ""
	if over {
		path = spillFile(env, name)
	}
	os.Remove(name)
	return s.buf.render(path)
}

// discard releases the sink when nobody is going to read the preview.
func (s *outSink) discard() {
	if s.file != nil {
		name := s.file.Name()
		s.file.Close()
		s.file = nil
		os.Remove(name)
	}
}
