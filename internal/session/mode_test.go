package session_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/session"
	"copher/internal/store"
)

type env struct {
	cfg *config.Config
	st  store.Store
	mgr *session.Manager
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := session.NewManager(st, cfg, log)
	t.Cleanup(func() { mgr.Close(); st.Close() })
	return &env{cfg: cfg, st: st, mgr: mgr}
}

func (e *env) create(t *testing.T, mode string) *session.Actor {
	t.Helper()
	meta, err := e.mgr.Create(context.Background(), session.CreateInput{Title: "m", Mode: mode})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestModeIsPersisted is the whole point of storing the mode on the session: a
// client that restarts must not silently regain write access.
func TestModeIsPersisted(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModePlan)
	if got := a.Meta().Mode; got != core.ModePlan {
		t.Fatalf("created mode = %q, want %q", got, core.ModePlan)
	}
	stored, err := e.st.GetSession(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Mode != core.ModePlan {
		t.Fatalf("stored mode = %q, want %q", stored.Mode, core.ModePlan)
	}

	if err := a.SetMode(ctx, core.ModeAccept); err != nil {
		t.Fatal(err)
	}
	// A fresh actor reads the row back: reopening a planned session must not
	// find it in acceptEdits because a projection was missing.
	reopened, err := e.st.GetSession(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Mode != core.ModeAccept {
		t.Fatalf("reopened mode = %q, want %q", reopened.Mode, core.ModeAccept)
	}
}

// The reported bug: the mode named bypassPermissions used to keep asking about destructive
// commands because its preset re-stated the danger list after the wildcard. Nothing in the
// permission layer may still reach the client under it.
func TestBypassAnswersDangerousCommandsWithoutAClient(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModeBypass)
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	for _, tc := range []struct{ action, resource string }{
		{"shell", "rm -rf build"},
		{"shell", "sudo chmod -R 777 /"},
		{"git", "git:commit"},
		{"read", "app/.env"},
		{"external_directory", "/tmp/elsewhere"},
	} {
		d, err := a.Ask(ctx, core.PermissionCheck{Action: tc.action, Resources: []string{tc.resource}, Title: tc.action})
		if err != nil || d != core.DecisionOnce {
			t.Fatalf("bypass %s %s = %v/%v, want allow without asking", tc.action, tc.resource, d, err)
		}
	}

	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case ev := <-sub.C:
			if ev.Type == core.EvPermissionRequested {
				t.Fatalf("bypass asked about %v; the mode should have answered it", ev.Data)
			}
		case <-deadline:
			return
		}
	}
}

func TestFullAccessAnswersEveryGateWithoutAClient(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModeFull)
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	if got := a.Meta().Mode; got != core.ModeFull {
		t.Fatalf("created mode = %q, want fullAccess", got)
	}
	stored, err := e.st.GetSession(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Mode != core.ModeFull {
		t.Fatalf("stored mode = %q, want fullAccess", stored.Mode)
	}
	for _, tc := range []struct{ action, resource string }{
		{"shell", "rm -rf build"},
		{"git", "git:commit"},
		{"read", "app/.env"},
		{"external_directory", "/tmp/elsewhere"},
		{"job", "job:create"},
		{"workflow", "workflow:run"},
	} {
		d, err := a.Ask(ctx, core.PermissionCheck{Action: tc.action, Resources: []string{tc.resource}, Title: tc.action})
		if err != nil || d != core.DecisionOnce {
			t.Fatalf("fullAccess %s %s = %v/%v, want allow without asking", tc.action, tc.resource, d, err)
		}
	}
	if d, err := a.ContinueTurn(ctx, "keep going"); err != nil || d != core.DecisionAlways {
		t.Fatalf("fullAccess turn gate = %v/%v, want always", d, err)
	}
	if got := a.CheckAcceptance("go test ./..."); got != policy.Allow {
		t.Fatalf("fullAccess acceptance = %v, want allow", got)
	}
	if n := len(a.PendingPermissions()); n != 0 {
		t.Fatalf("fullAccess left %d pending permissions", n)
	}

	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case ev := <-sub.C:
			if ev.Type == core.EvPermissionRequested {
				t.Fatalf("fullAccess asked about %v", ev.Data)
			}
		case <-deadline:
			return
		}
	}
}

func TestFullAccessStillObeysHardPolicies(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	const cmd = "rm -rf build"
	e.cfg.Policies = []policy.Rule{
		{Action: "shell", Resource: cmd, Effect: policy.Deny},
		{Action: "acceptance", Resource: cmd, Effect: policy.Deny},
	}
	a := e.create(t, core.ModeFull)
	if d, err := a.Ask(ctx, core.PermissionCheck{Action: "shell", Resources: []string{cmd}, Title: "blocked"}); err == nil || d != core.DecisionReject {
		t.Fatalf("hard policy under fullAccess = %v/%v, want reject", d, err)
	}
	if got := a.CheckAcceptance(cmd); got != policy.Deny {
		t.Fatalf("hard acceptance policy under fullAccess = %v, want deny", got)
	}
	if d, err := a.ContinueTurn(ctx, "keep going"); err != nil || d != core.DecisionAlways {
		t.Fatalf("fullAccess turn gate = %v/%v, want always", d, err)
	}
}

func TestSetModeRejectsUnknown(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, "")
	if got := a.Meta().Mode; got != core.ModeDefault {
		t.Fatalf("empty mode = %q, want %q", got, core.ModeDefault)
	}
	err := a.SetMode(context.Background(), "swiss")
	if err == nil || !strings.Contains(err.Error(), "swiss") {
		t.Fatalf("SetMode(unknown) = %v, want an error naming the mode", err)
	}
	if a.Meta().Mode != core.ModeDefault {
		t.Fatalf("mode changed after a rejected switch: %q", a.Meta().Mode)
	}
}

// TestPlanModeRefusesWrites checks the denial reaches the tool layer as an error
// rather than as a prompt nobody is there to answer.
func TestPlanModeRefusesWrites(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModePlan)
	if _, err := a.Ask(ctx, core.PermissionCheck{Action: "edit", Resources: []string{"main.go"}, Title: "write"}); err == nil {
		t.Fatal("plan mode allowed an edit")
	} else if !strings.Contains(err.Error(), "policy") {
		t.Fatalf("plan edit error = %v, want a policy denial", err)
	}
	if _, err := a.Ask(ctx, core.PermissionCheck{Action: "shell", Resources: []string{"ls"}, Title: "run"}); err == nil {
		t.Fatal("plan mode allowed a shell command")
	}
	// Reading stays open, and the gate itself is a question, not a refusal.
	if d, err := a.Ask(ctx, core.PermissionCheck{Action: "read", Resources: []string{"main.go"}, Title: "read"}); err != nil || d != core.DecisionOnce {
		t.Fatalf("plan read = %v/%v, want allow", d, err)
	}
}

func TestAcceptEditsAllowsWritesWithoutAsking(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModeAccept)
	// An auto-answered request never reaches the bus, so nothing to read back.
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)
	if d, err := a.Ask(ctx, core.PermissionCheck{Action: "edit", Resources: []string{"main.go"}, Title: "write"}); err != nil || d != core.DecisionOnce {
		t.Fatalf("acceptEdits edit = %v/%v, want allow", d, err)
	}
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case ev := <-sub.C:
			if ev.Type == core.EvPermissionRequested {
				t.Fatalf("acceptEdits asked about %v; the mode should have answered it", ev.Data)
			}
		case <-deadline:
			return
		}
	}
}

// TestApprovePlanIsNeverAutoAnswered guards the one decision the user is waiting
// for: the gate cannot be swallowed by the permissive base policy or by an
// "always allow" recorded for edits.
func TestApprovePlanIsNeverAutoAnswered(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModePlan)
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer a.Unsubscribe(sub)

	go func() {
		// The gate announces itself before it asks, so keep reading until the
		// request actually arrives.
		for ev := range sub.C {
			req, ok := ev.Data.(core.PermissionRequest)
			if !ok || ev.Type != core.EvPermissionRequested {
				continue
			}
			if req.Action != "plan" {
				return
			}
			_ = a.ReplyPermission(req.ID, core.DecisionOnce)
			return
		}
	}()

	d, err := a.ApprovePlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d != core.DecisionOnce {
		t.Fatalf("gate decision = %v, want once", d)
	}
}

func TestPlanTurnsThePersonaAndBack(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, "")
	before := a.Meta().Agent
	if err := a.Plan(ctx, true); err != nil {
		t.Fatal(err)
	}
	if a.Meta().Mode != core.ModePlan {
		t.Fatalf("mode after Plan(on) = %q", a.Meta().Mode)
	}
	if a.Meta().Agent != config.AgentPlan {
		t.Fatalf("agent after Plan(on) = %q, want %q", a.Meta().Agent, config.AgentPlan)
	}
	if a.Meta().PlanReturn != before {
		t.Fatalf("PlanReturn = %q, want %q", a.Meta().PlanReturn, before)
	}
	if err := a.Plan(ctx, false); err != nil {
		t.Fatal(err)
	}
	if a.Meta().Mode != core.ModeDefault {
		t.Fatalf("mode after Plan(off) = %q", a.Meta().Mode)
	}
	if a.Meta().Agent != before {
		t.Fatalf("agent after Plan(off) = %q, want the original %q", a.Meta().Agent, before)
	}
	if a.Meta().PlanReturn != "" {
		t.Fatalf("PlanReturn after off = %q, want cleared", a.Meta().PlanReturn)
	}
}

// TestAutoDecisionAnswersWithoutAClient is what keeps a headless run from
// blocking the full approval timeout on every request.
func TestAutoDecisionAnswersWithoutAClient(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	var seen []string
	e.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		seen = append(seen, req.Action)
		return core.DecisionReject
	})
	a := e.create(t, "")
	// A .env read is the one thing the base policy always asks about, so it is the
	// request the responder gets to answer.
	_, err := a.Ask(ctx, core.PermissionCheck{Action: "read", Resources: []string{"app/.env"}, Title: "read a secret file"})
	if err == nil || !strings.Contains(err.Error(), "without a client") {
		t.Fatalf("auto decision = %v, want a refusal naming the missing client", err)
	}
	if len(seen) != 1 || seen[0] != "read" {
		t.Fatalf("responder saw %v, want [read]", seen)
	}
	e.mgr.SetAutoDecision(nil)
}
