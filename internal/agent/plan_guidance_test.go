package agent

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/tool"
)

// The prompt asks for a plan before multi-step work and for artifacts at the
// end. The todo half is a door the agent must actually hold: naming a tool it
// does not have is an instruction it can only ignore, and the internal prompts
// used for titles and summaries plan no work at all.
func TestPlanGuidanceFollowsTheTools(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	e := New(cfg, nil, tool.Catalog(nil), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := &fakeHost{id: "s1", workdir: dir}

	withTodo := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read", "todo"}}, "")
	for _, want := range []string{"2–5 step plan", "todo tool", "naming the artifacts"} {
		if !strings.Contains(withTodo, want) {
			t.Errorf("an agent holding todo must be told %q:\n%s", want, withTodo)
		}
	}

	withoutTodo := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "")
	if strings.Contains(withoutTodo, "todo tool") {
		t.Errorf("an agent without the todo tool must not be told to use it:\n%s", withoutTodo)
	}
	if !strings.Contains(withoutTodo, "2–5 step plan") {
		t.Errorf("the plan itself does not depend on the todo tool:\n%s", withoutTodo)
	}

	internal := e.systemPrompt(h, config.Agent{Mode: "internal", Tools: []string{"read", "todo"}}, "")
	for _, unwanted := range []string{"2–5 step plan", "naming the artifacts"} {
		if strings.Contains(internal, unwanted) {
			t.Errorf("an internal prompt plans no work, but carries %q:\n%s", unwanted, internal)
		}
	}
}
