package agent

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/skills"
	"copher/internal/tool"
)

// The index is a line per skill on every turn, so only an agent that can open one pays
// for it. An internal prompt is handed a list of doors with no handle for any of them.
func TestSkillIndexFollowsTheTool(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	sc, err := skills.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Index() == "" {
		t.Fatal("the shipped skills must leave the index with something to say")
	}
	e := New(cfg, nil, tool.Catalog(nil), sc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := &fakeHost{id: "s1", workdir: dir}

	holding := config.Agent{Mode: "primary", Tools: []string{"read", "skill"}}
	if got := e.systemPrompt(h, holding, ""); !strings.Contains(got, "<available_skills>") {
		t.Fatalf("an agent holding the skill tool must be told what is installed:\n%s", got)
	}
	withoutTool := config.Agent{Mode: "primary", Tools: []string{"read"}}
	if got := e.systemPrompt(h, withoutTool, ""); strings.Contains(got, "<available_skills>") {
		t.Fatalf("an agent without the tool must not carry the index:\n%s", got)
	}
	// An internal agent names nothing: the engine gives it no tools at all, and the
	// skills it cannot reach cost it no tokens.
	internal := config.Agent{Mode: "internal", Tools: []string{"read", "skill"}}
	if got := e.systemPrompt(h, internal, ""); strings.Contains(got, "<available_skills>") {
		t.Fatal("an internal prompt gets no tools, so it gets no index either")
	}
}

// A tree drawn in a code fence is not a topology. The rule that sends diagram
// answers to the skill lives beside the index, so it must obey the same gate:
// an agent that cannot open a skill must not be told to load one.
func TestTopologyGuidanceFollowsTheSkillIndex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	sc, err := skills.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, nil, tool.Catalog(nil), sc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := &fakeHost{id: "s1", workdir: dir}

	want := "never paste an ASCII tree with ├─/└─"
	holding := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read", "skill"}}, "")
	if !strings.Contains(holding, want) {
		t.Fatalf("an agent holding the skill tool must be steered to the topology skill:\n%s", holding)
	}
	without := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "")
	if strings.Contains(without, want) {
		t.Fatalf("an agent without the skill tool must not be told to load a skill:\n%s", without)
	}
	if got := e.systemPrompt(h, config.Agent{Mode: "internal", Tools: []string{"read", "skill"}}, ""); strings.Contains(got, want) {
		t.Fatal("an internal prompt summarizes; it draws no topology")
	}
}
