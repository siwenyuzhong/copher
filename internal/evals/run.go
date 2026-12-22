//go:build evals

package evals

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/job"
	"copher/internal/quest"
	"copher/internal/session"
	"copher/internal/undo"
)

// Facts is what a run left behind, in the only forms a scenario can assert on
// without reading prose: the tools that were dispatched, the bytes on disk, how
// many provider calls it took and how big they were.
type Facts struct {
	Tools       []string
	ToolErrors  []string
	Final       string
	Compactions int
	Notices     []string
	// UndoFiles is what the scenario's undo took back, when it asked for one.
	UndoFiles []string
	Files     map[string]string
	Stats     stats
	// Failures holds the text of a turn that ended in failure, empty when every
	// turn finished clean.
	Failures []string
	// Job is the record after one scheduler tick, for the scenario that fired.
	Job *core.Job
	// Quest is what the outer loop reported after driving its rounds.
	Quest *quest.Result
}

// run drives one scenario end to end over a real application.
func run(t *testing.T, sc Scenario) *Facts {
	t.Helper()
	dir := t.TempDir()
	writeWorkspace(t, dir, sc.Workspace)

	// Every scenario runs against a private home as well as a private workspace.
	// The system prompt carries the user's installed skills, so a baseline
	// recorded against the machine's ~/.copher/skills changes whenever that
	// directory does — a token count from somebody's laptop is not a regression.
	// The built-in skills still load, so the prompt keeps its shape.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("COPHER_DB", filepath.Join(t.TempDir(), "copher.db"))

	sv := newServer(allSteps(sc))
	t.Cleanup(sv.close)

	cfg := buildConfig(sc, sv.url())
	cfg.Workdir = dir
	cfg.Root = dir
	cfg.Project = config.ProjectID(dir)
	a, err := app.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("%s: app: %v", sc.Name, err)
	}
	t.Cleanup(a.Close)
	reject := sc.Config.AutoDecision == "reject"
	a.Sessions.SetAutoDecision(func(core.PermissionRequest) core.Decision {
		if reject {
			return core.DecisionReject
		}
		return core.DecisionOnce
	})

	ctx := context.Background()
	f := &Facts{}
	if len(sc.Turns) > 0 {
		meta, err := a.Sessions.Create(ctx, session.CreateInput{
			Agent:    agentName(sc),
			Model:    cfg.Model,
			Location: dir,
			Mode:     sc.Config.Mode,
		})
		if err != nil {
			t.Fatalf("%s: create session: %v", sc.Name, err)
		}
		act, err := a.Sessions.Get(ctx, meta.ID)
		if err != nil {
			t.Fatalf("%s: open session: %v", sc.Name, err)
		}
		for i, turn := range sc.Turns {
			fail := askRun(t, act, fmt.Sprintf("p%d", i+1), turn.Prompt, turnDeadline(sc), f)
			if fail != "" {
				f.Failures = append(f.Failures, fail)
			}
		}
		collect(act, f)
		if sc.Assert.Undo != nil {
			res, err := act.Undo(ctx, false)
			if err != nil && !(len(sc.Assert.Undo) == 0 && errors.Is(err, undo.ErrNothing)) {
				f.Failures = append(f.Failures, "undo: "+err.Error())
			}
			f.UndoFiles = append([]string(nil), res.Files...)
		}
	}
	if sc.Config.Job != nil {
		f.Job = fireJob(t, a, sc, ctx, cfg)
	}
	if sc.Config.Quest != nil {
		f.Quest = driveQuest(t, a, sc, ctx, dir, f)
	}

	settle(t, dir, sv, sc.Assert.WaitFor, turnDeadline(sc))
	f.Stats = sv.api.snapshot()
	files, err := readTree(dir)
	if err != nil {
		t.Fatalf("%s: reading the workspace: %v", sc.Name, err)
	}
	f.Files = files
	return f
}

// askRun runs one turn the way the interface does and returns its failure text.
// The turn is over when the session goes idle; anything still running at the
// deadline is stuck rather than slow, because the answers are scripted.
func askRun(t *testing.T, act *session.Actor, id, text string, limit time.Duration, f *Facts) string {
	t.Helper()
	ctx := context.Background()
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer act.Unsubscribe(sub)
	if err := act.Prompt(ctx, core.Prompt{ID: id, Text: text}); err != nil {
		t.Fatalf("prompt %s: %v", id, err)
	}
	failures := ""
	deadline := time.After(limit)
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("subscription closed")
			}
			switch ev.Type {
			case core.EvTurnFailed:
				if d, ok := ev.Data.(map[string]any); ok {
					failures, _ = d["error"].(string)
				}
			case core.EvNotice:
				if d, ok := ev.Data.(map[string]any); ok {
					if s, _ := d["message"].(string); s != "" {
						f.Notices = append(f.Notices, s)
					}
				}
			case core.EvSessionIdle:
				return failures
			}
		case <-deadline:
			t.Fatalf("turn %s did not finish within %s", id, limit)
		}
	}
}

// agentName is the agent the scenario runs as.
func agentName(sc Scenario) string {
	if sc.Config.Agent != "" {
		return sc.Config.Agent
	}
	return "build"
}

func turnDeadline(sc Scenario) time.Duration {
	if sc.Config.Timeout == "" {
		return 60 * time.Second
	}
	d, err := time.ParseDuration(sc.Config.Timeout)
	if err != nil || d <= 0 {
		return 60 * time.Second
	}
	return d
}

// allSteps concatenates every script in the scenario. One endpoint consumes the
// steps in order, so turn two is answered by the steps that follow turn one's, a
// fired job by the steps attached to it, and a quest's second round by whatever is
// left after the first one took its own. A scenario with concurrent children marks
// every step with When, which is what stops a child from taking the parent's answer.
func allSteps(sc Scenario) []Step {
	var out []Step
	for _, tn := range sc.Turns {
		out = append(out, tn.Script...)
	}
	if sc.Config.Job != nil {
		out = append(out, sc.Config.Job.Script...)
	}
	if sc.Config.Quest != nil {
		out = append(out, sc.Config.Quest.Script...)
	}
	return out
}

// buildConfig points a default configuration at the scripted endpoint.
func buildConfig(sc Scenario, url string) *config.Config {
	cfg := config.Default()
	window, output := sc.Config.Context, sc.Config.Output
	if window == 0 {
		window = 128000
	}
	if output == 0 {
		output = 4096
	}
	cfg.Providers = map[string]config.Provider{"eval": {
		Type: "openai", BaseURL: url, APIKey: "k",
		Models: []config.ModelConfig{{ID: "m", Name: "Scripted", Context: window, Output: output}},
	}}
	cfg.Model = "eval/m"
	cfg.SmallModel = "eval/m"
	name := agentName(sc)
	for n, ag := range cfg.Agents {
		ag.Model = cfg.Model
		if n == name {
			ag.Tools = sc.Config.Tools
			ag.DisableTools = sc.Config.DisableTools
			ag.Steps = sc.Config.Steps
			if sc.Config.Prompt != "" {
				ag.Prompt = sc.Config.Prompt
			}
			if sc.Config.Gates != nil && !*sc.Config.Gates {
				// The same two switches a person sets in copher.jsonc, not a harness
				// invention: the gates still run, they just do not apply to this agent.
				off := false
				ag.Verification, ag.Review = &off, &off
			}
		}
		cfg.Agents[n] = ag
	}
	cfg.Permissions = append(cfg.Permissions, sc.Config.Permissions...)
	if sc.Config.Compaction != nil {
		cfg.Compaction = *sc.Config.Compaction
	}
	// The rate-limit ladder is seconds wide in production; a scenario only cares
	// that the turn waits and asks again, so its first pause is milliseconds.
	cfg.Limits.RateWait = 20 * time.Millisecond
	cfg.Undo.Enabled = true
	cfg.Shell.Sandbox = "off"
	if j := sc.Config.Job; j != nil {
		cfg.Jobs.CatchUpDefault = j.CatchUp
		cfg.Jobs.MaxMissedDefault = j.MaxMissed
	}
	return cfg
}

// writeWorkspace puts the scenario's files in place before anything reads them.
func writeWorkspace(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		rel, err := filepath.Rel(dir, full)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("workspace file %q escapes the scenario directory", p)
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// settle holds the measurement until the run has stopped moving, and fails the
// scenario when the workspace never gets what it promised.
//
// Work detached from the turn — a background subagent, a late firing — answers on
// its own clock, so the numbers are taken only after the endpoint has heard nothing
// for a quarter second and every waited-for file exists. Without the quiet window a
// scenario would record whichever half of the work happened to finish first.
func settle(t *testing.T, dir string, sv *server, names []string, limit time.Duration) {
	t.Helper()
	if len(names) == 0 && sv.api.snapshot().Consumed == len(sv.api.steps) {
		return
	}
	var last stats
	quiet := time.Time{}
	for until := time.Now().Add(limit); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if missing := missingFiles(dir, names); len(missing) > 0 {
			last, quiet = sv.api.snapshot(), time.Time{}
			continue
		}
		now := sv.api.snapshot()
		if now.Consumed < len(sv.api.steps) {
			last, quiet = now, time.Time{}
			continue
		}
		if quiet.IsZero() {
			last, quiet = now, time.Now()
			continue
		}
		if now.Calls == last.Calls && now.Consumed == last.Consumed && time.Since(quiet) > 250*time.Millisecond {
			return
		}
		last = now
	}
	if missing := missingFiles(dir, names); len(missing) > 0 {
		t.Fatalf("after %s the workspace still had no %s", limit, strings.Join(missing, ", "))
	}
}

// missingFiles names the awaited files that have not appeared yet.
func missingFiles(dir string, names []string) []string {
	var missing []string
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(n))); err != nil {
			missing = append(missing, n)
		}
	}
	return missing
}

// readTree returns every file under dir by slash-separated relative path.
func readTree(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		// A scenario asserts on the files it created, and a tool that spilled a
		// megabyte of command output is not one of them.
		if info.Size() > 1<<20 {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		out[filepath.ToSlash(rel)] = string(raw)
		return nil
	})
	return out, err
}

// collect reads the finished transcript into the facts a scenario asserts on.
func collect(act *session.Actor, f *Facts) {
	for _, m := range act.Messages() {
		switch m.Role {
		case core.RoleCompaction:
			f.Compactions++
		case core.RoleAssistant:
			for _, p := range m.Parts {
				if p == nil {
					continue
				}
				if p.Tool != nil {
					f.Tools = append(f.Tools, p.Tool.Name)
					if p.Tool.Error != "" {
						f.ToolErrors = append(f.ToolErrors, p.Tool.Name+": "+p.Tool.Error)
					}
					continue
				}
				if p.Type == core.PartText && p.Text != "" {
					f.Final = p.Text
				}
			}
		}
	}
}

// fireJob puts one schedule in the past, ticks the real scheduler once and waits
// for the firing to write its outcome.
func fireJob(t *testing.T, a *app.App, sc Scenario, ctx context.Context, cfg *config.Config) *core.Job {
	t.Helper()
	spec := sc.Config.Job
	j, err := a.Jobs.Create(ctx, core.Job{
		Cron:      spec.Cron,
		Prompt:    spec.Prompt,
		Mode:      sc.Config.Mode,
		Agent:     agentName(sc),
		ProjectID: cfg.Project,
		CatchUp:   spec.CatchUp,
		MaxMissed: spec.MaxMissed,
	}, time.Now())
	if err != nil {
		t.Fatalf("%s: create job: %v", sc.Name, err)
	}
	missed, err := time.ParseDuration(spec.Missed)
	if err != nil || missed <= 0 {
		t.Fatalf("%s: job.missed must be a duration like 3h", sc.Name)
	}
	sched, err := job.ParseCron(j.Cron)
	if err != nil {
		t.Fatalf("%s: job cron: %v", sc.Name, err)
	}
	// Rewinding to a minute the grid really has is what puts the run into its
	// catch-up policy: an arbitrary stamp would not be a schedule anyone slept
	// through. The count of missed minutes comes from the policy's own walk, so a
	// scenario asserts that the arrears were recorded, not how many there were —
	// how many is pinned by the scheduler's fake-clock tests.
	planned, ok := sched.Next(time.Now().UTC().Add(-missed))
	if !ok {
		t.Fatalf("%s: cron %q never fires", sc.Name, j.Cron)
	}
	j.NextRun = planned
	if err := a.Store.SaveJob(ctx, j); err != nil {
		t.Fatalf("%s: rewinding the job: %v", sc.Name, err)
	}
	if a.Jobs.Tick(ctx, time.Now().UTC()) == 0 {
		t.Fatalf("%s: the rewound job was not claimed", sc.Name)
	}
	for until := time.Now().Add(60 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		list, err := a.Jobs.List(ctx, cfg.Project)
		if err != nil {
			t.Fatalf("%s: list jobs: %v", sc.Name, err)
		}
		for i := range list {
			// The lease clears on the way out of a firing, so an unclaimed row with
			// an outcome written is the run ending.
			if list[i].ID == j.ID && list[i].LeaseOwner == "" && !list[i].LastRun.IsZero() {
				got := list[i]
				return &got
			}
		}
	}
	t.Fatalf("%s: the job never reported an outcome", sc.Name)
	return nil
}

// driveQuest runs the outer loop over the scenario's spec: the same driver the
// command line builds, the same judge running the same acceptance commands in the
// scenario's own directory, and the same sessions a scripted endpoint answers. What
// it does not have is a model, so the work each round does is whatever the scenario
// scripted — and whether another round happens is still decided by an exit code.
func driveQuest(t *testing.T, a *app.App, sc Scenario, ctx context.Context, dir string, f *Facts) *quest.Result {
	t.Helper()
	spec := sc.Config.Quest
	path := spec.SpecPath
	if path == "" {
		path = ".copher/spec.jsonc"
	}
	sp, err := quest.Load(questSpecPath(t, sc, dir, path), dir)
	if err != nil {
		t.Fatalf("%s: quest spec: %v", sc.Name, err)
	}
	drv := app.NewQuestDriver(a, app.QuestInput{
		Workdir:     dir,
		Spec:        sp,
		Agent:       agentName(sc),
		Mode:        sc.Config.Mode,
		TurnTimeout: turnDeadline(sc),
	})
	sid, err := drv.EnsureSession(ctx, sp)
	if err != nil {
		t.Fatalf("%s: quest session: %v", sc.Name, err)
	}
	// An approval is a person's yes, so the scenario gives it explicitly rather than
	// having the loop grant itself one: what is being tested is what happens to the
	// commands that are on this list and to the ones that are not.
	for _, cmd := range spec.Approve {
		if err := drv.Approve(ctx, sid, cmd); err != nil {
			t.Fatalf("%s: approving %q: %v", sc.Name, cmd, err)
		}
	}
	j, err := drv.Judge(ctx, sid)
	if err != nil {
		t.Fatalf("%s: quest judge: %v", sc.Name, err)
	}
	r := quest.NewRunner(drv, j, app.QuestConfig(a.Cfg.Quest, sp.Limits),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(n quest.Notice) {
			f.Notices = append(f.Notices, fmt.Sprintf("quest %d/%d: %s", n.Round, n.MaxRounds, n.Text))
		})
	res, err := r.Run(ctx, sp)
	if err != nil {
		t.Fatalf("%s: quest: %v", sc.Name, err)
	}
	return res
}

// questSpecPath resolves the spec file inside the scenario directory. A name that
// walks out of it is refused the same way a workspace file is: the scenario says
// which project is being driven, not which files on this machine may be read.
func questSpecPath(t *testing.T, sc Scenario, dir, path string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(path))
	rel, err := filepath.Rel(dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Fatalf("%s: quest spec %q escapes the scenario directory", sc.Name, path)
	}
	return full
}
