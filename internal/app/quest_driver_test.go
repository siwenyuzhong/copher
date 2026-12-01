package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/provider"
	"copher/internal/quest"
)

// recorder is the offline provider with a memory: it answers exactly like
// provider.Fake and keeps every request, which is the only way to see what the
// turn was actually told.
type recorder struct {
	mu      sync.Mutex
	systems []string
	texts   []string
	inner   *provider.Fake
}

func (r *recorder) ID() string { return "rec" }

func (r *recorder) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	r.mu.Lock()
	r.systems = append(r.systems, req.System)
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Role + "\n" + m.Text + "\n")
	}
	r.texts = append(r.texts, b.String())
	r.mu.Unlock()
	return r.inner.Stream(ctx, req)
}

func (r *recorder) sawSystem(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.systems {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func (r *recorder) sawText(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.texts {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// The unit tests in internal/quest hand the loop a driver made of a table of exit
// codes. This one wires the loop to the parts that own a real session: the store,
// the manager, the engine, the policy, the shell. It is the only place the seams
// between them are checked, and every one of them failed silently at least once
// while the quest was being built.
func TestQuestRoundRunsAgainstARealSession(t *testing.T) {
	cfg := fakeCfg(t)
	// fakeCfg goes through config.Default(), which does not resolve a project: the
	// quest binds its session to a project, so the test resolves it the way Load would.
	cfg.Root = cfg.Workdir
	cfg.Project = config.ProjectID(cfg.Root)
	a := newTestApp(t, cfg)
	rec := &recorder{inner: provider.NewFake("rec")}
	a.Providers.Register(rec, config.Provider{
		Type:   "fake",
		Models: []config.ModelConfig{{ID: "quest", Name: "Quest"}},
	})

	ctx := context.Background()
	specPath := filepath.Join(cfg.Root, ".copher", "spec.jsonc")
	if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const gate = `test -f made.txt`
	raw := []byte(`{"goal":"make the file the gate asks for",` +
		`"requirements":"the file must exist and be non-empty",` +
		`"acceptance":{"commands":["` + gate + `"]},` +
		`"tasks":[{"subject":"write it"},{"subject":"check it","blockedBy":["write it"]}],` +
		`"limits":{"maxRounds":1}}`)
	if err := os.WriteFile(specPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := quest.Load("", cfg.Root)
	if err != nil {
		t.Fatal(err)
	}

	drv := NewQuestDriver(a, QuestInput{
		Workdir:     cfg.Workdir,
		Spec:        spec,
		Model:       "rec/quest",
		TurnTimeout: 60 * time.Second,
	})
	sid, err := drv.EnsureSession(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	act, err := a.Sessions.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	meta := act.Meta()
	if meta.Agent != "build" || meta.Mode != core.ModeAccept {
		t.Errorf("quest session came up as agent %q mode %q: the per-turn evidence gates are on for build only", meta.Agent, meta.Mode)
	}
	if meta.Quest == nil || meta.Quest.Spec != spec.Path {
		t.Fatalf("session does not carry the quest binding: %+v", meta.Quest)
	}
	if meta.Title != `quest: .copher/spec.jsonc` {
		t.Errorf("title is %q", meta.Title)
	}

	// The trust boundary, through the door a real command comes in by: nothing is
	// Allow until a person has said yes, and the judge refuses to look.
	j, err := drv.Judge(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if got := act.CheckAcceptance(gate); got != policy.Ask {
		t.Fatalf("an unapproved command checks as %v, want Ask", got)
	}
	v, err := j.Evaluate(ctx, spec, sid)
	if err != nil {
		t.Fatal(err)
	}
	if v.Reason != quest.ReasonUnapproved || len(v.Unapproved) != 1 {
		t.Fatalf("judge on an unapproved spec: reason %q unapproved %v", v.Reason, v.Unapproved)
	}

	if err := drv.Approve(ctx, sid, gate); err != nil {
		t.Fatal(err)
	}
	// Approving has to reach the live policy, not only the table: a command the
	// running session still would not execute is a quest that stops forever.
	if got := act.CheckAcceptance(gate); got != policy.Allow {
		t.Fatalf("after approval the command checks as %v, want Allow", got)
	}
	v, err = j.Evaluate(ctx, spec, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Commands) != 1 || v.Commands[0].Skipped {
		t.Fatalf("the approved command did not run: %+v", v.Commands)
	}
	// The file does not exist, so this is the shell's answer rather than a stubbed one.
	if v.Commands[0].Exit == 0 {
		t.Fatalf("the gate passed with nothing written: %+v", v.Commands[0])
	}
	if v.Reason != quest.ReasonCommandsFailed || v.Done {
		t.Fatalf("verdict after a red command: reason %q done %v", v.Reason, v.Done)
	}

	// The approval is a row in the project's approvals, which is what makes it
	// survive the process: a quest resumed tomorrow does not ask again.
	apps, err := a.Store.ListApprovals(ctx, cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	var stored bool
	for _, ap := range apps {
		if ap.Action == "acceptance" && ap.Resource == gate {
			stored = true
		}
	}
	if !stored {
		t.Fatalf("approval is not in the store: %+v", apps)
	}

	qcfg := QuestConfig(cfg.Quest, spec.Limits)
	if qcfg.MaxRounds != 1 {
		t.Fatalf("the spec's own limit did not win over the configuration: %+v", qcfg)
	}
	rnd := quest.NewRunner(drv, j, qcfg, discardLogger(), nil)
	res, err := rnd.Run(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != quest.StatusMaxRounds || res.Rounds != 1 {
		t.Fatalf("loop with one round allowed: status %q rounds %d", res.Status, res.Rounds)
	}
	if res.SessionID != sid {
		t.Errorf("result names session %q, want %q", res.SessionID, sid)
	}
	if res.Usage.Input <= 0 {
		t.Errorf("no usage came back from the round: %+v", res.Usage)
	}

	// The ledger the spec seeds is the cross-round state, so it has to be in the
	// store under this session and linked by id, not by the subject a person wrote.
	tasks, err := a.Store.ListTasks(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("seeded %d tasks, want 2: %+v", len(tasks), tasks)
	}
	if tasks[0].Subject != "write it" || tasks[1].Subject != "check it" {
		t.Errorf("the ledger lost the spec's order: %q, %q", tasks[0].Subject, tasks[1].Subject)
	}
	if len(tasks[1].BlockedBy) != 1 || tasks[1].BlockedBy[0] != tasks[0].ID {
		t.Errorf("blockedBy was not resolved to the blocker's id: %+v", tasks[1].BlockedBy)
	}

	// What the model was told: the spec rides in the system prompt, so it is the
	// stable prefix, and the round's prompt carries only what the judge found red.
	if !rec.sawSystem("<quest_spec") {
		t.Error("the system prompt never carried the quest spec")
	}
	if !rec.sawText(gate) {
		t.Error("no request carried the failing acceptance command")
	}
	if !rec.sawText("write it") {
		t.Error("no request named the open ledger entry the round was asked to close")
	}

	// The turn's own ending is readable afterwards, from the durable event: this is
	// how a loop knows whether a round ran out of ideas or out of room.
	var reason string
	evs, err := a.Store.Events(ctx, sid, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == core.EvTurnFinished {
			data, _ := ev.Data.(map[string]any)
			reason, _ = data["reason"].(string)
		}
	}
	if reason != core.TurnReasonClean {
		t.Errorf("turn.finished reason is %q, want %q", reason, core.TurnReasonClean)
	}

	// Stopping writes the state down where the next process can read it back.
	saved, err := a.Store.GetSession(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Quest == nil || saved.Quest.Status != quest.StatusMaxRounds || saved.Quest.Round != 1 {
		t.Fatalf("the loop's state was not persisted: %+v", saved.Quest)
	}

	// A second driver for the same spec must join the session that already holds the
	// ledger, because a fresh session would start a fresh — empty — task list.
	again := NewQuestDriver(a, QuestInput{Workdir: cfg.Workdir, Spec: spec, Model: "rec/quest"})
	sid2, err := again.EnsureSession(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if sid2 != sid {
		t.Errorf("the quest opened a second session %q instead of reusing %q", sid2, sid)
	}
}

// bypassPermissions is the widest setting the policy has, and it is the one place a
// quest's trust boundary can quietly dissolve: the preset answers every action with
// `{*, *, Allow}`, so a judge that asked `Check("acceptance", cmd)` under that mode
// would report Allow for a command nobody had ever looked at — and then run repository
// text in this machine's shell. This test is the hole, found by running the real `-yolo`
// command and watching an unapproved gate execute.
func TestQuestBypassStillRequiresAcceptanceApproval(t *testing.T) {
	cfg := fakeCfg(t)
	cfg.Root = cfg.Workdir
	cfg.Project = config.ProjectID(cfg.Root)
	a := newTestApp(t, cfg)
	ctx := context.Background()

	specPath := filepath.Join(cfg.Root, ".copher", "spec.jsonc")
	if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const gate = `test -f made.txt`
	if err := os.WriteFile(specPath, []byte(`{"goal":"make the file the gate asks for",`+
		`"acceptance":{"commands":["`+gate+`"]},"limits":{"maxRounds":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := quest.Load("", cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	drv := NewQuestDriver(a, QuestInput{Workdir: cfg.Workdir, Spec: spec, Mode: core.ModeBypass})
	sid, err := drv.EnsureSession(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	act, err := a.Sessions.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if act.Meta().Mode != core.ModeBypass {
		t.Fatalf("session mode is %q, want the widest one the test is about", act.Meta().Mode)
	}

	// First: the mode really is in force, or the rest of this proves nothing. An action
	// with no rule of its own is answered for the caller instead of asked. The timeout is
	// the failure signal — a mode that did not widen anything would leave this waiting.
	askCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if d, err := act.Ask(askCtx, core.PermissionCheck{Action: "shell", Resources: []string{"echo hi"}, Title: "bypass is in force"}); err != nil || d != core.DecisionOnce {
		t.Fatalf("bypassPermissions did not answer an ordinary shell action: %v, %v", d, err)
	}

	// Second: the acceptance gate does not inherit that answer.
	if got := act.CheckAcceptance(gate); got != policy.Ask {
		t.Fatalf("under bypassPermissions an unapproved command checks as %v, want Ask", got)
	}
	j, err := drv.Judge(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	v, err := j.Evaluate(ctx, spec, sid)
	if err != nil {
		t.Fatal(err)
	}
	if v.Reason != quest.ReasonUnapproved || len(v.Unapproved) != 1 || len(v.Commands) != 1 || !v.Commands[0].Skipped {
		t.Fatalf("bypass bought a round and ran the gate: %+v", v)
	}

	// And the door that does open it is still the approval record.
	if err := drv.Approve(ctx, sid, gate); err != nil {
		t.Fatal(err)
	}
	if got := act.CheckAcceptance(gate); got != policy.Allow {
		t.Fatalf("after approval the command checks as %v, want Allow", got)
	}
}

func TestQuestFullAccessRunsAcceptanceWithoutApproval(t *testing.T) {
	cfg := fakeCfg(t)
	cfg.Root = cfg.Workdir
	cfg.Project = config.ProjectID(cfg.Root)
	a := newTestApp(t, cfg)
	ctx := context.Background()

	specPath := filepath.Join(cfg.Root, ".copher", "spec.jsonc")
	if err := os.MkdirAll(filepath.Dir(specPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const gate = `test -f made.txt`
	if err := os.WriteFile(specPath, []byte(`{"goal":"make the file the gate asks for",`+
		`"acceptance":{"commands":["`+gate+`"]},"limits":{"maxRounds":1}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := quest.Load("", cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	drv := NewQuestDriver(a, QuestInput{Workdir: cfg.Workdir, Spec: spec, Mode: core.ModeFull})
	sid, err := drv.EnsureSession(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	act, err := a.Sessions.Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if act.Meta().Mode != core.ModeFull {
		t.Fatalf("session mode = %q, want fullAccess", act.Meta().Mode)
	}
	if got := act.CheckAcceptance(gate); got != policy.Allow {
		t.Fatalf("fullAccess acceptance = %v, want allow without approval", got)
	}
	j, err := drv.Judge(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	v, err := j.Evaluate(ctx, spec, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Commands) != 1 || v.Commands[0].Skipped {
		t.Fatalf("fullAccess did not run the acceptance command: %+v", v)
	}
	if v.Reason != quest.ReasonCommandsFailed || v.Commands[0].Exit == 0 {
		t.Fatalf("the missing file should fail the gate: %+v", v)
	}
}
