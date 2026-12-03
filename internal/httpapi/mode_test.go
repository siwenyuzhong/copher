package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// Plan is the one mode that is also a persona. The window asks for it with a PATCH
// carrying nothing but a mode, so the read-only agent has to come with it — a client
// that had to name the agent too would be a second implementation of the same rule,
// and the one that forgot would offer the model write tools the gate then refuses.

func TestPatchingTheModeToPlanMakesTheSessionReadOnly(t *testing.T) {
	a := newJobAPI(t, nil)
	s := createSessionAs(a, a.owner)
	before := s.Agent
	if before == "" || before == config.AgentPlan {
		t.Fatalf("a fresh session should start on a writing agent, got %q", before)
	}
	ctx := context.Background()

	var patched core.Session
	a.must(http.MethodPatch, "/api/sessions/"+s.ID, a.owner, map[string]any{"mode": core.ModePlan}, &patched)
	if patched.Mode != core.ModePlan {
		t.Fatalf("mode after PATCH = %q, want %q", patched.Mode, core.ModePlan)
	}
	if patched.Agent != config.AgentPlan {
		t.Fatalf("agent after PATCH mode=plan = %q, want %q", patched.Agent, config.AgentPlan)
	}
	if patched.PlanReturn != before {
		t.Fatalf("PlanReturn = %q, want the agent it left (%q)", patched.PlanReturn, before)
	}

	// The response is a copy; the policy behind it is what actually refuses the tools.
	actor, err := a.app.Sessions.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := actor.Ask(ctx, core.PermissionCheck{Action: "edit", Resources: []string{"main.go"}, Title: "write"}); err == nil {
		t.Fatalf("plan mode let an edit through (%v)", d)
	}
	if d, err := actor.Ask(ctx, core.PermissionCheck{Action: "shell", Resources: []string{"ls"}, Title: "run"}); err == nil {
		t.Fatalf("plan mode let a shell command through (%v)", d)
	}

	// Leaving hands the session back to the agent it ran before, not to a default.
	// A fresh value each time: planReturn carries `omitempty`, so decoding into the
	// same variable would keep the previous request's value and read as a leak.
	var back core.Session
	a.must(http.MethodPatch, "/api/sessions/"+s.ID, a.owner, map[string]any{"mode": core.ModeDefault}, &back)
	if back.Mode != core.ModeDefault {
		t.Fatalf("mode after leaving plan = %q", back.Mode)
	}
	if back.Agent != before {
		t.Fatalf("agent after leaving plan = %q, want %q", back.Agent, before)
	}
	if back.PlanReturn != "" {
		t.Fatalf("PlanReturn after leaving plan = %q, want cleared", back.PlanReturn)
	}
}

// A mode the window does not know must not leave the session half-updated: the mode
// is refused before anything else in the body is applied.
func TestAnUnknownModeIsRefusedWithoutTouchingTheAgent(t *testing.T) {
	a := newJobAPI(t, nil)
	s := createSessionAs(a, a.owner)

	code, body := a.call(http.MethodPatch, "/api/sessions/"+s.ID, a.owner,
		map[string]any{"mode": "nonsense", "agent": config.AgentPlan})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown mode = %d: %s", code, body)
	}

	var got core.Session
	a.must(http.MethodGet, "/api/sessions/"+s.ID, a.owner, nil, &got)
	if got.Agent != s.Agent {
		t.Fatalf("a rejected mode still moved the agent to %q", got.Agent)
	}
}
