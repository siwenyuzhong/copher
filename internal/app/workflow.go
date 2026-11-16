package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/workflow"
)

// WorkflowRunner builds the executor the CLI uses for a recipe. Agent steps share
// one child session for the whole run: a recipe is a sequence about one piece of
// work, and giving each step a fresh conversation would throw away the context the
// previous step just built.
//
// The default mode is acceptEdits, not the ordinary default. An agent step runs with
// nobody at the keyboard — there is no prompt to answer — so the choice is between
// saying that up front and having every step time out waiting for a person who is not
// there. The person who asked for the run is the one accepting its edits.
func (a *App) WorkflowRunner(workdir, agent, mode, model string) *workflow.Runner {
	if agent == "" {
		agent = "build"
	}
	if mode == "" {
		mode = core.ModeAccept
	}
	if workdir == "" {
		workdir = a.Cfg.Workdir
	}
	var sid string

	return &workflow.Runner{
		Cmd: func(ctx context.Context, command, stepWorkdir string, env map[string]string) (string, int, error) {
			wd := stepWorkdir
			if wd == "" {
				wd = workdir
			} else if !filepath.IsAbs(wd) {
				wd = filepath.Join(workdir, wd)
			}
			return workflow.ExecCommand(ctx, command, wd, env)
		},
		Log:     a.Log,
		Workdir: workdir,
		Agent: func(ctx context.Context, stepAgent, prompt, stepMode string) (string, error) {
			if stepAgent == "" {
				stepAgent = agent
			}
			if stepMode == "" {
				stepMode = mode
			}
			if sid == "" {
				meta, err := a.Sessions.Create(ctx, session.CreateInput{
					Agent:    stepAgent,
					Mode:     stepMode,
					Model:    model,
					Title:    "workflow",
					Location: workdir,
				})
				if err != nil {
					return "", err
				}
				sid = meta.ID
			}
			act, err := a.Sessions.Get(ctx, sid)
			if err != nil {
				return "", err
			}
			// A step that names its own agent or mode changes the shared session for
			// this step; the next step's own defaults put it back. These are durable,
			// broadcast properties, so a person watching the workflow sees the switch.
			if stepAgent != "" && stepAgent != act.Meta().Agent {
				if err := act.SetAgent(ctx, stepAgent); err != nil {
					return "", fmt.Errorf("workflow agent %q: %w", stepAgent, err)
				}
			}
			if stepMode != "" && stepMode != act.Meta().Mode {
				if err := act.SetMode(ctx, stepMode); err != nil {
					return "", fmt.Errorf("workflow mode %q: %w", stepMode, err)
				}
			}
			if model != "" && model != act.Meta().Model {
				act.SetModel(model)
			}
			if err := a.Sessions.Prompt(ctx, sid, core.Prompt{Text: prompt, Delivery: "queue"}); err != nil {
				return "", err
			}
			timeout := a.Cfg.Limits.TurnTimeout
			if timeout <= 0 {
				// limits.turnTimeout's own default, for the same reason the quest
				// round uses it: a step reported as hung because the watcher gave
				// up early is a worse report than the turn taking too long.
				timeout = 60 * time.Minute
			}
			if err := a.Sessions.Wait(ctx, sid, timeout); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return "", fmt.Errorf("workflow step was still running after %s", timeout)
				}
				return "", err
			}
			return lastReply(act)
		},
	}
}
