package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// AgentFileFor answers where an agents/*.md file defines a named agent, if any
// does. This is what lets the settings panel refuse an edit it could not keep:
// a file-defined agent wins over the JSON config at every load.
func TestAgentFileForFindsTheDefiningFile(t *testing.T) {
	dir := t.TempDir()
	agents := filepath.Join(dir, ".copher", "agents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	const body = "---\nname: custom\ndescription: custom persona\n---\ncustom prompt"
	if err := os.WriteFile(filepath.Join(agents, "custom.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	file, ok := AgentFileFor(dir, "custom")
	if !ok {
		t.Fatal("AgentFileFor missed a file-defined agent")
	}
	if filepath.Base(file) != "custom.md" {
		t.Fatalf("wrong file reported: %s", file)
	}
	if _, ok := AgentFileFor(dir, "build"); ok {
		t.Error("AgentFileFor claims a built-in agent comes from a file")
	}
	if _, ok := AgentFileFor(filepath.Join(dir, "nowhere"), "custom"); ok {
		t.Error("AgentFileFor found an agent without its directory")
	}
}

func readAgentTestConfig(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSaveAgentWritesOverridesAndKeepsTheRest(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, map[string]any{
		"model": "demo/alpha",
		"agents": map[string]any{
			"other": map[string]any{"description": "untouched"},
		},
		"providers": map[string]any{"demo": map[string]any{"type": "fake"}},
	})

	path, err := SaveAgent("build", map[string]any{
		"description":   "edited",
		"mode":          "primary",
		"model":         "demo/alpha",
		"tools":         []string{"read", "grep"},
		"temperature":   0.3,
		"steps":         12,
		"subagentDepth": -1,
		"verification":  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if path == "" {
		t.Fatal("SaveAgent reported an empty path")
	}

	data := readAgentTestConfig(t)
	agents := data["agents"].(map[string]any)
	build := agents["build"].(map[string]any)
	if build["description"] != "edited" || build["model"] != "demo/alpha" || build["steps"].(float64) != 12 {
		t.Fatalf("overrides not written: %#v", build)
	}
	if build["temperature"].(float64) != 0.3 || build["subagentDepth"].(float64) != -1 || build["verification"] != true {
		t.Fatalf("numeric/bool overrides not written: %#v", build)
	}
	if _, ok := agents["other"]; !ok {
		t.Fatal("another agent was dropped")
	}
	if _, ok := data["providers"]; !ok {
		t.Fatal("providers were dropped")
	}
}

func TestSaveAgentClearsOnlyNamedOverrides(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, map[string]any{
		"agents": map[string]any{
			"build": map[string]any{
				"description": "old",
				"model":       "demo/alpha",
				"steps":       float64(5),
			},
		},
	})

	if _, err := SaveAgent("build", map[string]any{"model": nil, "steps": nil}); err != nil {
		t.Fatal(err)
	}
	data := readAgentTestConfig(t)
	build := data["agents"].(map[string]any)["build"].(map[string]any)
	if _, ok := build["model"]; ok {
		t.Fatalf("cleared model still in the file: %#v", build)
	}
	if _, ok := build["steps"]; ok {
		t.Fatalf("cleared steps still in the file: %#v", build)
	}
	if build["description"] != "old" {
		t.Fatalf("an unnamed override was changed: %#v", build)
	}
}

// The per-agent progress guard is a tri-state: written as true/false in the
// config file, and absent falls through to limits.progressGuard.
func TestSaveAgentWritesTheProgressGuardOverride(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, map[string]any{})

	if _, err := SaveAgent("weak", map[string]any{"progressGuard": false}); err != nil {
		t.Fatal(err)
	}
	agents := readAgentTestConfig(t)["agents"].(map[string]any)
	weak := agents["weak"].(map[string]any)
	if weak["progressGuard"] != false {
		t.Fatalf("progressGuard not written: %#v", weak)
	}

	if _, err := SaveAgent("weak", map[string]any{"progressGuard": nil}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readAgentTestConfig(t)["agents"]; ok {
		t.Fatal("clearing the only override left an empty entry behind")
	}
}

// An agent file's frontmatter carries the same switch, and an agent that never
// mentions it keeps following the global setting.
func TestAgentFileProgressGuardFallsThroughToTheGlobalSwitch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg-none"))
	if err := os.MkdirAll(filepath.Join(dir, ".copher", "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"quiet.md": "---\nprogressGuard: false\n---\nquieter turns",
		"loud.md":  "---\nprogressGuard: true\n---\nlouder turns",
		"plain.md": "---\ndescription: no opinion\n---\nplain turns",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, ".copher", "agents", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The global switch is on here, so "quiet" is the only one that disagrees.
	if cfg.Agents["quiet"].ProgressGuardWanted(true) {
		t.Error("progressGuard: false was ignored")
	}
	if cfg.Agents["quiet"].ProgressGuardWanted(false) {
		t.Error("the agent's own false was lost")
	}
	if !cfg.Agents["loud"].ProgressGuardWanted(false) {
		t.Error("progressGuard: true was ignored")
	}
	if !cfg.Agents["plain"].ProgressGuardWanted(true) {
		t.Error("an agent with no setting stopped following the global switch")
	}
	if cfg.Agents["plain"].ProgressGuardWanted(false) {
		t.Error("an agent with no setting ignored the global off")
	}
}

func TestSaveAgentDropsAnEmptyEntry(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, map[string]any{
		"agents": map[string]any{
			"build": map[string]any{"description": "old"},
		},
	})

	if _, err := SaveAgent("build", map[string]any{"description": nil}); err != nil {
		t.Fatal(err)
	}
	data := readAgentTestConfig(t)
	if _, ok := data["agents"]; ok {
		t.Fatalf("empty agents object kept: %#v", data["agents"])
	}
}
