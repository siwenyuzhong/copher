package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"copher/internal/id"
)

// Run states.
const (
	RunOK       = "ok"
	RunPartial  = "partial"
	RunFailed   = "failed"
	RunCanceled = "canceled"
)

// Step states.
const (
	StepOK      = "ok"
	StepFailed  = "failed"
	StepSkipped = "skipped"
)

// maxStepOutput is how much of a command's output a run keeps. A failing test can
// print megabytes; the run is read by a person and by a model, and neither needs the
// middle of a log that the command already wrote to disk.
const maxStepOutput = 16 << 10

// CommandRunner runs one shell/verify step. It returns the combined output, the exit
// code and an error for a failure to run at all. A non-zero exit code is not itself an
// error: it is the step failing, which the runner records.
type CommandRunner func(ctx context.Context, command, workdir string, env map[string]string) (output string, exitCode int, err error)

// AgentRunner runs one agent step and returns the child's reply. The mode is the
// permission mode the step asked for, empty meaning the spec's or the caller's.
type AgentRunner func(ctx context.Context, agent, prompt, mode string) (string, error)

// Runner executes workflows. Both halves are injected so the package can be tested
// without a session manager or a shell, and so the CLI and the tool can run the same
// recipe against the surface they actually have.
type Runner struct {
	Cmd   CommandRunner
	Agent AgentRunner
	Log   *slog.Logger
	// Workdir is the base a step's relative workdir is resolved against. Empty
	// leaves the command in this process's working directory, which is the right
	// default for a runner built by a test.
	Workdir string
}

// StepResult is what one step left behind.
type StepResult struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Type     string    `json:"type"`
	Status   string    `json:"status"`
	Attempts int       `json:"attempts"`
	ExitCode int       `json:"exitCode,omitempty"`
	Output   string    `json:"output,omitempty"`
	Error    string    `json:"error,omitempty"`
	Started  time.Time `json:"startedAt"`
	Finished time.Time `json:"finishedAt"`
}

// Run is one execution of a recipe.
type Run struct {
	ID         string       `json:"id"`
	WorkflowID string       `json:"workflowID,omitempty"`
	Name       string       `json:"name"`
	ProjectID  string       `json:"projectID,omitempty"`
	Status     string       `json:"status"`
	Started    time.Time    `json:"startedAt"`
	Finished   time.Time    `json:"finishedAt"`
	Steps      []StepResult `json:"steps"`
	Error      string       `json:"error,omitempty"`
}

// Run executes spec in order and stops at the first failure the spec did not say to
// continue past. It never returns an error for a failed step: a failed step is a
// recorded fact, and a caller that wants an exit status reads Run.Status.
func (r *Runner) Run(ctx context.Context, spec *Spec) Run {
	run := Run{
		ID:      id.New("wfr"),
		Name:    spec.Name,
		Status:  RunOK,
		Started: time.Now().UTC(),
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
	for _, st := range spec.Steps {
		if err := ctx.Err(); err != nil {
			run.Status = RunCanceled
			run.Error = err.Error()
			break
		}
		res := r.runStep(ctx, spec, st)
		run.Steps = append(run.Steps, res)
		if res.Status == StepOK {
			continue
		}
		// A verify step is the recipe's red line: continuing past it would turn the
		// run into a report about work that was already known to be broken.
		if st.Type == StepVerify || !st.ContinueOnError {
			run.Status = RunFailed
			run.Error = fmt.Sprintf("step %s (%s) failed", st.ID, st.Type)
			break
		}
		run.Status = RunPartial
	}
	if run.Status == RunOK {
		for _, res := range run.Steps {
			if res.Status == StepFailed {
				run.Status = RunPartial
				break
			}
		}
	}
	run.Finished = time.Now().UTC()
	return run
}

func (r *Runner) runStep(ctx context.Context, spec *Spec, st Step) StepResult {
	res := StepResult{
		ID:      st.ID,
		Name:    st.Name,
		Type:    st.Type,
		Status:  StepOK,
		Started: time.Now().UTC(),
	}
	attempts := st.Retries + 1
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	var lastOutput string
	var lastExit int
	for i := 0; i < attempts; i++ {
		res.Attempts = i + 1
		actx := ctx
		cancel := func() {}
		if st.Timeout > 0 {
			actx, cancel = context.WithTimeout(ctx, st.Timeout)
		}
		var output string
		var exit int
		var err error
		switch st.Type {
		case StepAgent:
			output, err = r.runAgent(actx, spec, st)
		case StepShell, StepVerify:
			output, exit, err = r.runCommand(actx, st)
		default:
			err = fmt.Errorf("unknown step type %q", st.Type)
		}
		cancel()
		lastOutput, lastExit, lastErr = output, exit, err
		if err == nil && exit == 0 {
			res.Status = StepOK
			res.Output = clipOutput(output)
			res.ExitCode = exit
			res.Finished = time.Now().UTC()
			return res
		}
		// A timeout or a cancelled parent will not improve with another attempt.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			break
		}
		r.Log.Debug("workflow step failed, retrying", "workflow", spec.Name, "step", st.ID,
			"attempt", i+1, "of", attempts, "err", err)
	}
	res.Status = StepFailed
	res.Output = clipOutput(lastOutput)
	res.ExitCode = lastExit
	if lastErr != nil {
		res.Error = lastErr.Error()
	} else if lastExit != 0 {
		res.Error = fmt.Sprintf("exit %d", lastExit)
	} else {
		res.Error = "step failed"
	}
	res.Finished = time.Now().UTC()
	return res
}

func (r *Runner) runAgent(ctx context.Context, spec *Spec, st Step) (string, error) {
	if r.Agent == nil {
		return "", errors.New("agent steps are not available in this runner")
	}
	agent := st.Agent
	if agent == "" {
		agent = spec.Agent
	}
	mode := st.Mode
	if mode == "" {
		mode = spec.Mode
	}
	return r.Agent(ctx, agent, spec.StepPrompt(st), mode)
}

func (r *Runner) runCommand(ctx context.Context, st Step) (string, int, error) {
	cmd := r.Cmd
	if cmd == nil {
		cmd = ExecCommand
	}
	workdir := st.Workdir
	if workdir == "" {
		workdir = r.Workdir
	} else if !filepath.IsAbs(workdir) && r.Workdir != "" {
		workdir = filepath.Join(r.Workdir, workdir)
	}
	return cmd(ctx, st.Command, workdir, st.Env)
}

// ExecCommand is the default CommandRunner: `sh -c` with the step's environment
// added to this process's. It is exported so a caller can wrap it — adding a
// sandbox, a log, or a different shell — without reimplementing the exit-code
// convention.
func ExecCommand(ctx context.Context, command, workdir string, env map[string]string) (string, int, error) {
	c := exec.CommandContext(ctx, "sh", "-c", command)
	if workdir != "" {
		c.Dir = workdir
	}
	c.Env = os.Environ()
	for k, v := range env {
		c.Env = append(c.Env, k+"="+v)
	}
	out, err := c.CombinedOutput()
	text := string(out)
	if err == nil {
		return text, 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return text, exit.ExitCode(), nil
	}
	// The command never ran (no sh, bad Dir), which is different from a command
	// that ran and failed.
	return text, -1, err
}

// clipOutput keeps the head and the tail of a long output: the beginning says what
// the command was doing, the end says why it stopped, and the middle is what the
// command's own log file is for.
func clipOutput(s string) string {
	if len(s) <= maxStepOutput {
		return s
	}
	half := maxStepOutput / 2
	return s[:half] + fmt.Sprintf("\n… (%d bytes omitted) …\n", len(s)-maxStepOutput) + s[len(s)-half:]
}

// Summary is the one-screen account a CLI prints and a tool returns. It names each
// step, how it ended, and the first failing output that matters.
func (r Run) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", r.Name, r.Status)
	if !r.Finished.IsZero() {
		fmt.Fprintf(&b, " (%s)", r.Finished.Sub(r.Started).Round(time.Millisecond))
	}
	b.WriteString("\n")
	for _, st := range r.Steps {
		fmt.Fprintf(&b, "  %-8s %-6s %s", st.Status, st.Type, st.ID)
		if st.Attempts > 1 {
			fmt.Fprintf(&b, " (attempt %d)", st.Attempts)
		}
		if st.Error != "" {
			fmt.Fprintf(&b, " — %s", st.Error)
		}
		b.WriteString("\n")
	}
	if r.Error != "" {
		fmt.Fprintf(&b, "stopped: %s\n", r.Error)
	}
	return strings.TrimRight(b.String(), "\n")
}
