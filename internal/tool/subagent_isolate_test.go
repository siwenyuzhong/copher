package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// The schema is the only place an argument is allowed to exist: the agent layer
// refuses a call whose arguments it cannot name. So `isolate` has to be in the
// document at both levels, or the tool would ignore whichever one the model wrote.
func TestSubagentSchemaDeclaresIsolate(t *testing.T) {
	var doc struct {
		Properties struct {
			Isolate map[string]any `json:"isolate"`
			Tasks   struct {
				Items struct {
					Properties map[string]any `json:"properties"`
				} `json:"items"`
			} `json:"tasks"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(Subagent{}.Schema(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Properties.Isolate == nil {
		t.Fatal("a single call cannot ask for isolation")
	}
	if doc.Properties.Tasks.Items.Properties["isolate"] == nil {
		t.Fatal("a fan-out cannot ask for it per task")
	}
}

// What an isolated child did only exists as a patch, and a patch the caller never
// sees is work thrown away: the answer has to carry both the bytes to apply and the
// things the format could not hold.
func TestSubagentReturnsTheIsolatedPatch(t *testing.T) {
	patch := "*** Begin Patch\n*** Add File: a.go\n+package a\n*** End Patch"
	env := &Env{
		Config: &config.Config{},
		Spawn: func(_ context.Context, _, _ string, opts core.SpawnOptions) (core.SpawnResult, error) {
			if !opts.Isolate {
				t.Error("the child was not told to work somewhere else")
			}
			return core.SpawnResult{Text: "done", Patch: patch, PatchNotes: []string{"writable mode skipped on x.sh"}}, nil
		},
	}
	res, err := call(t, Subagent{}, env, map[string]any{
		"agent": "general", "prompt": "write it", "isolate": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"done", "patch tool", patch, "writable mode"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("the answer lost %q:\n%s", want, res.Output)
		}
	}
	// A child that changed nothing is not a child whose patch is missing: say nothing
	// about a patch rather than invite the caller to go look for one.
	env.Spawn = func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		return core.SpawnResult{Text: "looked, wrote nothing"}, nil
	}
	res, err = call(t, Subagent{}, env, map[string]any{"agent": "general", "prompt": "read it"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "patch") {
		t.Fatalf("a shared-directory child was told about a patch it has no business applying:\n%s", res.Output)
	}
}

// A fan-out answers per task, and each task's work is a patch of its own: two
// children mean two applications, in the order the caller chooses.
func TestSubagentFanOutReturnsEachPatch(t *testing.T) {
	env := &Env{
		Config: &config.Config{},
		Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
			panic("a fan-out goes through SpawnAll")
		},
		SpawnAll: func(_ context.Context, tasks []core.SubagentTask, opts core.SpawnOptions) ([]core.SpawnOutcome, error) {
			out := make([]core.SpawnOutcome, len(tasks))
			for i, tk := range tasks {
				if !tk.Isolate {
					t.Errorf("task %d lost its isolation flag", i+1)
				}
				out[i] = core.SpawnOutcome{Task: tk, Result: core.SpawnResult{
					Text:  "answered " + tk.Prompt,
					Patch: "*** Begin Patch\n*** Add File: " + tk.Agent + ".txt\n+x\n*** End Patch",
				}}
			}
			return out, nil
		},
	}
	res, err := call(t, Subagent{}, env, map[string]any{
		"tasks": []any{
			map[string]any{"agent": "general", "prompt": "one", "isolate": true},
			map[string]any{"agent": "general", "prompt": "two", "isolate": true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"answered one", "answered two", "general.txt", "patch tool"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("the fan-out answer lost %q:\n%s", want, res.Output)
		}
	}
	if strings.Count(res.Output, "*** Begin Patch") != 2 {
		t.Fatalf("the two children did not come back as two patches:\n%s", res.Output)
	}
}

// A background run ends in a notice, and a notice is not a turn anyone can apply a
// patch in. Refusing is the honest answer; running it shared and staying silent would
// leave the caller believing its siblings were kept apart.
func TestBackgroundSubagentCannotBeIsolated(t *testing.T) {
	env := &Env{
		Config: &config.Config{},
		Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
			t.Error("a refused delegation must not run")
			return core.SpawnResult{}, nil
		},
	}
	_, err := call(t, Subagent{}, env, map[string]any{
		"agent": "general", "prompt": "go", "background": true, "isolate": true,
	})
	if err == nil || !strings.Contains(err.Error(), "patch") {
		t.Fatalf("background isolation was accepted: %v", err)
	}
}
