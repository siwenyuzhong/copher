package config

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// agentDir isolates both config homes: the temporary project directory and an
// empty XDG one, so nothing from the machine running the test is read.
func agentDir(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".copher", "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeAgent(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, ".copher", "agents", name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func agentKeys(c *Config) []string {
	out := make([]string, 0, len(c.Agents))
	for n := range c.Agents {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func TestAgentFileHeaderAndBody(t *testing.T) {
	dir := agentDir(t)
	writeAgent(t, dir, "auditor.md", `---
description: Reads code and reports
tools: [read, glob, grep]
disableTools: [shell]
model: fake/echo
steps: 4
temperature: 0.2
permissions:
  - action: read
    resource: "*.env"
    effect: deny
---

Audit every file you touch.
State the risk in one line.`)

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ag, ok := cfg.Agent("auditor")
	if !ok {
		t.Fatalf("agent from file is missing: %v", agentKeys(cfg))
	}
	if ag.Description != "Reads code and reports" {
		t.Fatalf("description = %q", ag.Description)
	}
	if strings.Join(ag.Tools, ",") != "read,glob,grep" {
		t.Fatalf("tools = %v", ag.Tools)
	}
	if strings.Join(ag.DisableTools, ",") != "shell" {
		t.Fatalf("disableTools = %v", ag.DisableTools)
	}
	if ag.Model != "fake/echo" || ag.Steps != 4 || ag.Temperature == nil || *ag.Temperature != 0.2 {
		t.Fatalf("scalars lost: %+v", ag)
	}
	if len(ag.Permissions) != 1 || ag.Permissions[0].Action != "read" || string(ag.Permissions[0].Effect) != "deny" {
		t.Fatalf("permissions = %+v", ag.Permissions)
	}
	// The body is the system prompt, frontmatter and all.
	if !strings.Contains(ag.Prompt, "Audit every file") || strings.Contains(ag.Prompt, "description:") {
		t.Fatalf("prompt = %q", ag.Prompt)
	}
	// An unset mode is a usable agent, not an internal helper.
	if ag.Mode != "primary" {
		t.Fatalf("mode = %q, want primary", ag.Mode)
	}
}

// A file with no header at all is still a valid agent: the body is the prompt and
// the first line describes it.
func TestAgentFileWithoutHeader(t *testing.T) {
	dir := agentDir(t)
	writeAgent(t, dir, "plain.md", "Summarize the diff.\n\nAlways answer in bullets.\n")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ag, ok := cfg.Agent("plain")
	if !ok {
		t.Fatal("a headerless agent file was dropped")
	}
	if ag.Description != "Summarize the diff." {
		t.Fatalf("description = %q, want the first line", ag.Description)
	}
	if !strings.Contains(ag.Prompt, "bullets") {
		t.Fatalf("prompt = %q", ag.Prompt)
	}
}

func TestAgentFileNameOverridesFile(t *testing.T) {
	dir := agentDir(t)
	writeAgent(t, dir, "whatever.md", "---\nname: reviewer\n---\n\nReview the change.\n")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Agent("reviewer"); !ok {
		t.Fatalf("header name did not become the agent key: %v", agentKeys(cfg))
	}
	if _, ok := cfg.Agent("whatever"); ok {
		t.Fatal("the file name stayed as a second agent")
	}
}

// The project's own file is read after the home one, so a repository can pin its
// team's agent without editing anyone's dotfiles.
func TestAgentFileProjectWinsOverHome(t *testing.T) {
	dir := agentDir(t)
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if err := os.MkdirAll(filepath.Join(xdg, "copher", "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "copher", "agents", "shared.md"),
		[]byte("---\ndescription: from home\n---\n\nHome prompt.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeAgent(t, dir, "shared.md", "---\ndescription: from project\n---\n\nProject prompt.\n")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ag, ok := cfg.Agent("shared")
	if !ok {
		t.Fatal("shared agent missing")
	}
	if ag.Description != "from project" || !strings.Contains(ag.Prompt, "Project prompt") {
		t.Fatalf("home definition won: %+v", ag)
	}
}

// One unreadable file must not take the whole config down with it.
func TestAgentFileBadHeaderIsSkipped(t *testing.T) {
	dir := agentDir(t)
	writeAgent(t, dir, "broken.md", "---\nname: [unclosed\n---\n\nBody.\n")
	writeAgent(t, dir, "good.md", "---\ndescription: fine\n---\n\nBody.\n")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("a malformed agent file broke config loading: %v", err)
	}
	if _, ok := cfg.Agent("broken"); ok {
		t.Fatal("the malformed file was loaded anyway")
	}
	if _, ok := cfg.Agent("good"); !ok {
		t.Fatal("the valid sibling was dropped too")
	}
}

// Built-ins stay reachable: a file adds agents, it never replaces the ones the
// binary ships with.
func TestAgentFilesKeepBuiltins(t *testing.T) {
	dir := agentDir(t)
	writeAgent(t, dir, "extra.md", "Do the thing.\n")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{AgentBuild, AgentPlan} {
		if _, ok := cfg.Agent(name); !ok {
			t.Fatalf("built-in agent %q disappeared", name)
		}
	}
	if _, ok := cfg.Agent("extra"); !ok {
		t.Fatal("the file-defined agent is missing")
	}
	if cfg.PlanExitAgent() != AgentBuild {
		t.Fatalf("PlanExitAgent() = %q, want %q", cfg.PlanExitAgent(), AgentBuild)
	}
}

// Depth is the one agent field a file must be able to set that changes what the
// model is offered, so it is read from frontmatter like the rest.
func TestAgentFileCarriesSubagentDepth(t *testing.T) {
	dir := agentDir(t)
	writeAgent(t, dir, "deep.md", "---\nmode: subagent\nsubagentDepth: 3\n---\n可再下沉三层。\n")
	writeAgent(t, dir, "flat.md", "---\nmode: subagent\n---\n只有一层。\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	deep, ok := cfg.Agent("deep")
	if !ok {
		t.Fatal("deep agent not loaded")
	}
	if deep.DepthBudget() != 3 {
		t.Fatalf("depth budget = %d, want 3", deep.DepthBudget())
	}
	flat, _ := cfg.Agent("flat")
	if flat.DepthBudget() != 1 {
		t.Fatalf("unset depth must stay one level, got %d", flat.DepthBudget())
	}
	if (Agent{SubagentDepth: -1}).DepthBudget() != -1 {
		t.Fatal("-1 must mean unlimited, not one")
	}
}
