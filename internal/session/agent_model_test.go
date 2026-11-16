package session_test

import (
	"context"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// The desktop composer has a model chip and a row of agents (build / explore /
// general / plan). Picking a model then changing agent must keep the model: the
// bundled agents say nothing about which model they want, so an agent switch has
// no business handing the session back the global default.
func TestAgentSwitchKeepsTheChosenModel(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)

	a := e.create(t, "")
	if a.Meta().Model != e.cfg.Model {
		t.Fatalf("a new session should open on the resolved default, got %q want %q", a.Meta().Model, e.cfg.Model)
	}

	picked := "fake/echo2"
	fake := e.cfg.Providers["fake"]
	fake.Models = append(fake.Models, config.ModelConfig{ID: "echo2", Name: "Echo two", Context: 128000, Output: 8192})
	e.cfg.Providers["fake"] = fake
	a.SetModel(picked)
	if a.Meta().Model != picked {
		t.Fatalf("SetModel did not stick: %q", a.Meta().Model)
	}

	for _, name := range []string{"explore", "plan", "general"} {
		if _, ok := e.cfg.Agent(name); !ok {
			t.Fatalf("the default config lost agent %q", name)
		}
		if e.cfg.Agents[name].Model != "" {
			t.Fatalf("agent %q now pins a model (%q); this test is about agents that do not", name, e.cfg.Agents[name].Model)
		}
		if err := a.SetAgent(ctx, name); err != nil {
			t.Fatalf("SetAgent(%q): %v", name, err)
		}
		if got := a.Meta().Model; got != picked {
			t.Fatalf("switching to %q moved the model to %q, want the user's %q", name, got, picked)
		}
	}
	if a.Meta().Agent != "general" {
		t.Fatalf("agent = %q, want general", a.Meta().Agent)
	}
}

// The other half: an agent whose model the config actually authored is allowed to
// move the session, because that pin is a decision somebody made on purpose.
func TestAgentWithAnAuthoredModelMovesTheSession(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	plan := e.cfg.Agents["plan"]
	plan.Model = "fake/echo"
	e.cfg.Agents["plan"] = plan

	a := e.create(t, "")
	a.SetModel("fake/echo")
	other := e.cfg.Model
	if other == "fake/echo" {
		t.Skip("the default model is the pinned one; nothing to distinguish")
	}
	a.SetModel(other)

	if err := a.SetAgent(ctx, "plan"); err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Model; got != "fake/echo" {
		t.Fatalf("an agent pinning fake/echo left the model at %q", got)
	}

	// Coming back to an agent with no opinion keeps the pin rather than resetting to
	// the global default: the session's model is the user's, and nothing here would
	// know the user's own choice to restore it.
	build := e.cfg.Agents["build"]
	if build.Model != "" {
		t.Fatalf("build pins %q in the default config; this walk-through needs it unset", build.Model)
	}
	if err := a.SetAgent(ctx, "build"); err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Model; got != "fake/echo" {
		t.Fatalf("switching back to an opinionless agent rewrote the model to %q", got)
	}
}

// A plan-mode toggle is an agent swap underneath (actor.planMode walks to the plan
// agent and back), so it must not be able to move the model either.
func TestPlanModeToggleKeepsTheChosenModel(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, "")
	picked := a.Meta().Model
	if e.cfg.Agents["plan"].Model != "" {
		t.Fatalf("the default plan agent pins %q; this test is about a plan agent with no model of its own", e.cfg.Agents["plan"].Model)
	}

	if err := a.SetMode(ctx, core.ModePlan); err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Model; got != picked {
		t.Fatalf("entering plan mode moved the model to %q, want %q", got, picked)
	}
	if err := a.SetMode(ctx, core.ModeDefault); err != nil {
		t.Fatal(err)
	}
	if got := a.Meta().Model; got != picked {
		t.Fatalf("leaving plan mode moved the model to %q, want %q", got, picked)
	}
}
