package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// The gate has to be proven from the outside: a check that silently never fires is
// indistinguishable from a check that works, and every unit test would still pass.
// These turns run the real loop with the gate switched on for the build agent —
// it is opt-in since the turn's natural end became the answer itself.

const gateMark = "[系统] 本回合改动了"

// gateDemands counts the times the runtime sent this turn back for evidence.
func gateDemands(msgs []*core.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role != core.RoleSynthetic {
			continue
		}
		for _, p := range m.Parts {
			if p.Type == core.PartText && strings.Contains(p.Text, gateMark) {
				n++
			}
		}
	}
	return n
}

func runGateTurn(t *testing.T, prompt string) (h *harness, msgs []*core.Message, evs []string) {
	t.Helper()
	h = newHarness(t)
	on, off := true, false
	ag := h.cfg.Agents["build"]
	ag.Verification = &on
	ag.Review = &off
	h.cfg.Agents["build"] = ag
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "gate", Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := startCollect(a)
	if c == nil {
		t.Fatal("subscribe")
	}
	if err := a.Prompt(ctx, core.Prompt{Text: prompt}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	return h, a.Messages(), c.types()
}

// A change with no check behind it is held at the exit and asked for one.
func TestGateDemandsEvidenceAfterAnUnverifiedChange(t *testing.T) {
	_, msgs, evs := runGateTurn(t, `[[tool]] write {"path":"a.txt","content":"changed\n"}`)
	got := gateDemands(msgs)
	if got == 0 {
		t.Fatalf("the turn changed a file, ran no check and was never challenged; messages=%d", len(msgs))
	}
	if got > 2 {
		t.Fatalf("the gate fired %d times, want at most the built-in 2 rounds", got)
	}
	// The demand is visible on the bus, so the user sees why the turn kept going.
	var noticed bool
	for _, e := range evs {
		if e == core.EvNotice {
			noticed = true
		}
	}
	if !noticed {
		t.Fatalf("no notice event: %v", evs)
	}
	// Being challenged must not undo the work: the file the turn wrote is still there.
	var wrote bool
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Tool != nil && p.Tool.Name == "write" && p.Tool.State == core.StateDone {
				wrote = true
			}
		}
	}
	if !wrote {
		t.Fatal("the write itself did not complete")
	}
}

// Running the suite is what satisfies the gate, and the turn ends right after.
func TestGateIsSatisfiedByATestCommand(t *testing.T) {
	_, msgs, _ := runGateTurn(t, `[[tool]] shell {"command":"go test ./..."}`)
	if got := gateDemands(msgs); got != 0 {
		t.Fatalf("go test is acceptance evidence; the gate demanded %d more rounds", got)
	}
}

// A turn that read and never wrote has nothing to verify. Without this the gate
// would hold every question about the codebase at the exit asking for a test.
func TestGateStaysQuietWhenNothingChanged(t *testing.T) {
	_, msgs, _ := runGateTurn(t, `[[tool]] glob {"pattern":"*"}`)
	if got := gateDemands(msgs); got != 0 {
		t.Fatalf("a read-only turn was held for evidence %d times", got)
	}
}

// The bound is what keeps the gate from becoming the thing that never converges:
// one round means exactly one challenge, then the turn is allowed to end as it is.
func TestGateRoundsAreBoundedByConfiguration(t *testing.T) {
	h, msgs, _ := runGateTurn(t, `[[tool]] write {"path":"a.txt","content":"changed\n"}`)
	if h.cfg.Verification.MaxRounds != 2 {
		t.Fatalf("default maxRounds = %d, want 2", h.cfg.Verification.MaxRounds)
	}
	if got := gateDemands(msgs); got != 2 {
		t.Fatalf("gate fired %d times with maxRounds=2, want exactly 2", got)
	}
}

// Off means off: the turn ends at its first text answer, exactly as it did before
// the gate existed. This is the assertion every pre-existing test relies on.
func TestGateOffEndsTheTurnUnchallenged(t *testing.T) {
	h := newHarness(t)
	off := false
	ag := h.cfg.Agents["build"]
	ag.Verification = &off
	h.cfg.Agents["build"] = ag

	ctx := context.Background()
	dir := t.TempDir()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "gate off", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] write {"path":"a.txt","content":"changed\n"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := gateDemands(a.Messages()); got != 0 {
		t.Fatalf("the gate is off for this agent and still fired %d times", got)
	}
	// And the write still happened, so the gate is not what makes changes land.
	body, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "changed\n" {
		t.Fatalf("file = %q", body)
	}
}

// A call the permission layer refused never reached the tool, so the turn changed
// nothing and neither gate has anything to ask about. This is the one case where
// reading the tool's *name* instead of its outcome was wrong: the gate would hold a
// turn at the exit demanding that it verify changes it was not allowed to make, which
// costs a step and teaches the model that the answer to a refusal is more prose.
func TestGateStaysQuietWhenTheWriteWasRefused(t *testing.T) {
	h := newHarness(t)
	// Nobody is watching, and this responder says no: the refusal has to come from the
	// permission layer, before the tool runs, which is what the gate must not see as a
	// change.
	h.mgr.SetAutoDecision(func(core.PermissionRequest) core.Decision { return core.DecisionReject })
	ctx := context.Background()
	dir := t.TempDir()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "refused", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] write {"path":"a.txt","content":"changed\n"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	msgs := a.Messages()
	if got := gateDemands(msgs); got != 0 {
		t.Fatalf("the write was refused and the gate still demanded evidence %d times", got)
	}
	var denied bool
	for _, m := range msgs {
		if m.Role == core.RoleSynthetic {
			t.Fatalf("a turn that changed nothing got a synthetic demand: %q", m.Parts[0].Text)
		}
		for _, p := range m.Parts {
			if p.Tool != nil && p.Tool.State == core.StateError {
				denied = true
			}
		}
	}
	if !denied {
		t.Fatal("the write was not refused, so this test asserted nothing")
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err == nil {
		t.Fatal("the refused write landed anyway")
	}
}

// A project whose gate is a command the built-in list does not know still gets
// enforced: the configuration is what makes the pattern theirs.
func TestGateHonoursConfiguredCommands(t *testing.T) {
	h := newHarness(t)
	h.cfg.Verification.Commands = []string{`\bscripts/check\.sh\b`}
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "custom gate", Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] shell {"command":"scripts/check.sh"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := gateDemands(a.Messages()); got != 0 {
		t.Fatalf("the configured command is evidence and was ignored: %d demands", got)
	}
}
