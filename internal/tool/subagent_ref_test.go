package tool

import (
	"context"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// A finished child is more than its text: the parent message must keep the
// session id so a person can still open the child's own transcript after a
// restart, when the live feed that carried it is gone.
func TestSubagentSpawnCarriesChildSessionID(t *testing.T) {
	env := &Env{
		Config: &config.Config{},
		Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
			return core.SpawnResult{SessionID: "ses_child", Text: "done"}, nil
		},
	}
	res, err := call(t, Subagent{}, env, map[string]any{"agent": "explore", "prompt": "look around"})
	if err != nil {
		t.Fatal(err)
	}
	refs := SubagentOf(res.Data)
	if len(refs) != 1 || refs[0].SessionID != "ses_child" || refs[0].Agent != "explore" {
		t.Fatalf("the child session was not carried on the result: %+v", refs)
	}
	if !strings.Contains(res.Output, "done") {
		t.Fatalf("the answer lost the child's text: %s", res.Output)
	}
}

// A fan-out opens several children; every one of them needs its own pointer,
// in task order, so the card can offer a separate door to each.
func TestSubagentFanOutCarriesEveryChildSessionID(t *testing.T) {
	env := &Env{
		Config: &config.Config{},
		Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
			t.Fatal("a fan-out must go through SpawnAll")
			return core.SpawnResult{}, nil
		},
		SpawnAll: func(_ context.Context, tasks []core.SubagentTask, _ core.SpawnOptions) ([]core.SpawnOutcome, error) {
			out := make([]core.SpawnOutcome, len(tasks))
			for i, tk := range tasks {
				out[i] = core.SpawnOutcome{Task: tk, Result: core.SpawnResult{
					SessionID: "ses_child_" + tk.Agent, Text: "answered",
				}}
			}
			return out, nil
		},
	}
	res, err := call(t, Subagent{}, env, map[string]any{
		"tasks": []any{
			map[string]any{"agent": "explore", "prompt": "one"},
			map[string]any{"agent": "plan", "prompt": "two"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	refs := SubagentOf(res.Data)
	if len(refs) != 2 || refs[0].SessionID != "ses_child_explore" || refs[1].SessionID != "ses_child_plan" {
		t.Fatalf("the fan-out lost a child session: %+v", refs)
	}
}

// A child that never opened a session has nothing to point at; an empty artifact
// would leave a dead button on the card.
func TestSubagentSpawnWithoutSessionHasNoPointer(t *testing.T) {
	env := &Env{
		Config: &config.Config{},
		Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
			return core.SpawnResult{Text: "done"}, nil
		},
	}
	res, err := call(t, Subagent{}, env, map[string]any{"agent": "explore", "prompt": "look"})
	if err != nil {
		t.Fatal(err)
	}
	if len(SubagentOf(res.Data)) != 0 {
		t.Fatalf("a child with no session still left a pointer: %+v", res.Data)
	}
}
