package quest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/shell"
)

// The judge is the reason a quest is not a longer chat. Everything it says comes from
// running something or reading a table: the model's own claim that the work is finished
// never reaches a Verdict, because a loop whose exit condition is the prisoner's opinion
// about the exit condition has no exit condition.
//
// Two sources of truth are read. The acceptance commands have to leave 0 behind — which
// is only meaningful because a person approved each one before it ran, since they were
// written into a file that may have arrived from elsewhere. And the task ledger has to be
// empty, which is what stops "the tests pass" from standing in for "the project is done"
// when nothing was tested because nothing was written.

// CommandResult is one acceptance command's evidence.
type CommandResult struct {
	Cmd string `json:"cmd"`
	// Exit is the process code. Skipped commands carry -1: "did not run" must not be
	// drawable as "ran and said 0", which is what an absent field would invite.
	Exit int `json:"exit"`
	// Output is the head and tail of the combined stream, clipped to the budget. A
	// failing command's message is the whole content of the next round's prompt.
	Output string `json:"output,omitempty"`
	// Skipped says the command did not run. Reason says which gate stopped it: a
	// command nobody approved, one a policy denied outright, or one the judge could
	// not start.
	Skipped bool   `json:"skipped,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Verdict is what the outer loop branches on.
type Verdict struct {
	Done bool `json:"done"`
	// Commands keeps every entry of spec.acceptance.commands in order, run or not:
	// the list is what a person reads to see how far the quest got.
	Commands []CommandResult `json:"commands"`
	// Open is the ledger's unfinished half; Ready is the subset of it whose blockers
	// are cleared, which is the honest answer to "what could be worked on now".
	Open  []core.Task `json:"open,omitempty"`
	Ready []core.Task `json:"ready,omitempty"`
	// Signature is the progress fingerprint. Two rounds that produce the same one mean
	// nothing changed that the judge can see, which is the stall the loop refuses to
	// keep paying for.
	Signature string `json:"signature"`
	// Reason names the state in one token so a log line and a Result can both say why
	// the loop is where it is.
	Reason string `json:"reason"`
	// Unapproved lists the commands still lacking a person's yes. They are on the
	// verdict and not only in the reason because the way past this stop is to approve
	// them, and that needs the list.
	Unapproved []string `json:"unapproved,omitempty"`
}

// Judge reads the two sources of truth. The seams are function fields so the same
// judge can be pointed at a real project with a real shell in production and at a
// table of fake exit codes in a test: what must not be faked is the arithmetic,
// because pass = exit 0 is the whole contract.
type Judge struct {
	// Root is where the commands run and what the sandbox is drawn around.
	Root string
	// Interpreter, SandboxMode, AllowNet and SandboxNetGate carry shell configuration
	// through: an acceptance command that escaped the boundary the tool's own commands
	// get would make the quiet path the loud one.
	Interpreter string
	SandboxMode string
	AllowNet    bool
	// SandboxNetGate names which of strict mode's two network gates the acceptance
	// commands get, so a quest cannot end up with a *wider* gate than the shell tool
	// the same session would have used.
	SandboxNetGate string
	OutputLimit    int
	Check          func(action string, resources []string) policy.Effect
	Tasks          func(ctx context.Context, sessionID string) ([]core.Task, error)
	DiffStat       func(ctx context.Context) (int64, error)
	Run            func(ctx context.Context, command string, timeout time.Duration) (int, string, error)
}

// Evaluate runs the acceptance commands and reads the ledger for one round.
//
// A command that has not been approved stops the whole evaluation rather than being
// quietly left out: the loop must not spin while an unexamined claim of success sits at
// the end of the list, and it must not decide for itself that the commands it was
// allowed to run are the ones that matter.
func (j *Judge) Evaluate(ctx context.Context, spec *Spec, sessionID string) (*Verdict, error) {
	if j.Check == nil {
		return nil, errors.New("quest: judge has no policy to ask")
	}
	verdict := &Verdict{Reason: ReasonSatisfied}
	for _, cmd := range spec.Acceptance.Commands {
		switch j.Check("acceptance", []string{cmd}) {
		case policy.Allow:
			exit, out, err := j.execute(ctx, cmd, spec.Acceptance.Timeout)
			if err != nil {
				verdict.Commands = append(verdict.Commands, CommandResult{Cmd: cmd, Exit: -1, Skipped: true, Reason: "could-not-run", Output: err.Error()})
				verdict.Reason = ReasonExecError
				continue
			}
			verdict.Commands = append(verdict.Commands, CommandResult{Cmd: cmd, Exit: exit, Output: out})
		case policy.Deny:
			verdict.Commands = append(verdict.Commands, CommandResult{Cmd: cmd, Exit: -1, Skipped: true, Reason: "policy-deny"})
			verdict.Unapproved = append(verdict.Unapproved, cmd)
			verdict.Reason = ReasonPolicyDeny
		default: // Ask: nobody has said yes to this command yet.
			verdict.Commands = append(verdict.Commands, CommandResult{Cmd: cmd, Exit: -1, Skipped: true, Reason: "unapproved"})
			verdict.Unapproved = append(verdict.Unapproved, cmd)
			verdict.Reason = ReasonUnapproved
		}
	}
	if len(verdict.Unapproved) > 0 {
		// Nothing below this line can be trusted: with a command unread, "done" would
		// be a report from a judge that did not look.
		sig, err := j.signature(ctx, verdict, sessionID)
		if err != nil {
			return nil, err
		}
		verdict.Signature = sig
		return verdict, nil
	}

	if j.Tasks != nil {
		tasks, err := j.Tasks(ctx, sessionID)
		if err != nil {
			return nil, fmt.Errorf("quest: reading the task ledger: %w", err)
		}
		verdict.Open, verdict.Ready = splitTasks(tasks)
	}
	sig, err := j.signature(ctx, verdict, sessionID)
	if err != nil {
		return nil, err
	}
	verdict.Signature = sig

	for _, c := range verdict.Commands {
		if !c.Skipped && c.Exit != 0 {
			verdict.Reason = ReasonCommandsFailed
			return verdict, nil
		}
	}
	if len(verdict.Open) > 0 {
		verdict.Reason = ReasonTasksOpen
		return verdict, nil
	}
	// Every command left 0 and nothing is owed: this is the only way a quest ends.
	verdict.Done = true
	return verdict, nil
}

// Reasons a verdict is what it is. They are strings rather than an enum because they
// travel into a JSON event and a person reads them.
const (
	ReasonSatisfied      = "satisfied"
	ReasonCommandsFailed = "commands-failed"
	ReasonTasksOpen      = "tasks-open"
	ReasonUnapproved     = "unapproved"
	ReasonPolicyDeny     = "policy-deny"
	ReasonExecError      = "could-not-run"
)

// execute runs one command for its full timeout or until ctx ends, and reports the exit
// code with the clipped output. A non-zero code is a result, not an error: the judge's
// job is to record that a command failed, and only a command it could not start at all
// comes back as an error.
func (j *Judge) execute(ctx context.Context, command string, timeout time.Duration) (int, string, error) {
	if j.Run != nil {
		return j.Run(ctx, command, timeout)
	}
	return j.runShell(ctx, command, timeout)
}

func (j *Judge) runShell(ctx context.Context, command string, timeout time.Duration) (int, string, error) {
	l, err := shell.LauncherFor(j.Interpreter)
	if err != nil {
		return 0, "", err
	}
	sb := shell.NewSandbox(j.SandboxMode, j.Root, j.AllowNet).WithNetGate(j.SandboxNetGate)
	// The refusal to build the boundary is the answer, not a warning beside the
	// output: an acceptance command that was meant to be confined and ran free is a
	// quest that tested something else than it reported.
	exe, args, err := l.SandboxOneShot(sb, command)
	if err != nil {
		return 0, "", err
	}
	one := j.OutputLimit
	if one <= 0 {
		one = 64 << 10
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, args...)
	cmd.Dir = j.Root
	cmd.Env = shell.WithUTF8Locale(os.Environ())
	buf := &capBuffer{max: one}
	cmd.Stdout, cmd.Stderr = buf, buf
	shell.SetProcGroup(cmd)
	// The deadline takes the whole group down: a test suite that started a server and
	// then hung must not leave that server behind, round after round.
	cmd.Cancel = func() error {
		shell.KillGroup(cmd)
		return nil
	}
	err = cmd.Run()
	out := buf.String()
	if runCtx.Err() != nil && err != nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return -1, out, fmt.Errorf("command timed out after %s", timeout)
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), out, nil
		}
		return -1, out, err
	}
	return 0, out, nil
}

// signature is the fingerprint of "where this project stands". It is built from the
// command results and the ledger, because those are the two things the loop acts on: a
// change that moves neither is not progress the quest can see.
//
// The working tree enters as a byte count rather than content. Formatting, a reordered
// import, a rewritten comment all shift diff text without shifting the state of the
// work, and a loop that called that progress would never notice it was stuck.
func (j *Judge) signature(ctx context.Context, v *Verdict, sessionID string) (string, error) {
	h := sha256.New()
	for _, c := range v.Commands {
		fmt.Fprintf(h, "cmd\x00%s\x00%d\x00%s\n", c.Cmd, c.Exit, c.Reason)
	}
	var diffBytes int64
	if j.DiffStat != nil {
		n, err := j.DiffStat(ctx)
		if err != nil {
			// A repository that cannot be read is not a change of state, so the
			// fingerprint goes on without it and says so in its own note.
			fmt.Fprintf(h, "diff\x00unreadable\n")
		} else {
			diffBytes = n
			fmt.Fprintf(h, "diff\x00%d\n", diffBytes)
		}
	}
	if j.Tasks != nil && len(v.Unapproved) == 0 {
		tasks, err := j.Tasks(ctx, sessionID)
		if err != nil {
			return "", fmt.Errorf("quest: reading the task ledger: %w", err)
		}
		// Commands come back in spec order and tasks in their stored position, and
		// neither is reordered by anything here, so the digest of the same state is
		// always the same string without sorting it.
		for _, t := range tasks {
			fmt.Fprintf(h, "task\x00%s\x00%s\n", t.ID, t.Status)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// splitTasks is the ledger read two ways: what is still owed, and of that, what may
// actually be started. A blocker that is not done is not a suggestion here — the round
// that names a blocked task asks for work that cannot finish, which is how a stall looks.
//
// Ten lines, copied rather than extracted from the todo tool: pulling a shared helper
// out of internal/tool to save them would make the quest depend on a renderer.
func splitTasks(tasks []core.Task) (open, ready []core.Task) {
	status := make(map[string]string, len(tasks))
	for _, t := range tasks {
		status[t.ID] = t.Status
	}
	for _, t := range tasks {
		if t.Status == core.TaskDone || t.Status == core.TaskSkipped {
			continue
		}
		open = append(open, t)
		block := false
		for _, id := range t.BlockedBy {
			if s := status[id]; s != core.TaskDone && s != core.TaskSkipped {
				block = true
				break
			}
		}
		if !block {
			ready = append(ready, t)
		}
	}
	return open, ready
}

// capBuffer keeps the head and the tail of a stream inside a byte budget. The reason
// both ends survive is that a test's setup is at the top and its summary is at the
// bottom, and the middle is the run of passing cases nobody needs in a prompt.
type capBuffer struct {
	max   int
	head  []byte
	tail  []byte
	total int
}

func (b *capBuffer) Write(p []byte) (int, error) {
	n := len(p)
	b.total += n
	if b.max <= 0 {
		return n, nil
	}
	keep := b.max / 2
	if keep < 1 {
		keep = 1
	}
	if len(b.head) < keep {
		take := min(keep-len(b.head), len(p))
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	if len(p) > 0 {
		b.tail = append(b.tail, p...)
		if len(b.tail) > b.max-keep {
			b.tail = append([]byte(nil), b.tail[len(b.tail)-(b.max-keep):]...)
		}
	}
	return n, nil
}

func (b *capBuffer) String() string {
	if b.total <= len(b.head)+len(b.tail) {
		return string(append(append([]byte(nil), b.head...), b.tail...))
	}
	dropped := b.total - len(b.head) - len(b.tail)
	return fmt.Sprintf("%s\n\n[判断输出被截断：中间 %d 字节省略]\n\n%s",
		strings.TrimRight(string(b.head), "\n"), dropped, strings.TrimLeft(string(b.tail), "\n"))
}
