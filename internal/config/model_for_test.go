package config

import (
	"path/filepath"
	"testing"
)

// An agent's model has to stay as written through Load. Once the global default is
// smeared over every agent that left the field out, a session can no longer tell
// "this agent wants model X" from "this agent has no opinion", and switching agent
// overwrites whichever model the person picked.
func TestAgentModelStaysAsWritten(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	plantGlobalConfig(t, map[string]any{
		"model": "fake/echo",
		"agents": map[string]any{
			"plain":  map[string]any{"description": "no model authored", "mode": "primary"},
			"pinned": map[string]any{"description": "authored one", "mode": "primary", "model": "fake/echo2"},
		},
	})

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Agents["plain"].Model; got != "" {
		t.Fatalf(`an agent with no "model" came back as %q; Load must leave the gap alone`, got)
	}
	if got := cfg.Agents["pinned"].Model; got != "fake/echo2" {
		t.Fatalf("authored model = %q, want fake/echo2", got)
	}

	if got := cfg.ModelFor("plain"); got != "fake/echo" {
		t.Fatalf("ModelFor(plain) = %q, want the global default", got)
	}
	if got := cfg.ModelFor("pinned"); got != "fake/echo2" {
		t.Fatalf("ModelFor(pinned) = %q, want the authored model", got)
	}
	if got := cfg.ModelFor("no-such-agent"); got != "fake/echo" {
		t.Fatalf("ModelFor(unknown) = %q, want the global default", got)
	}
}

// {"id": "mimo-v2.6-pro"} and {"id": "mimo-v2.6-pro", "vision": false} decode to the
// same struct, and only the second is somebody saying the model is blind. Load tells
// them apart so a multimodal model written into config by hand is not stripped of
// every picture for a key nobody typed.
func TestLoadTellsSilenceFromAFalseVision(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	plantGlobalConfig(t, map[string]any{
		"providers": map[string]any{
			"xiaomi": map[string]any{
				"type":    "openai-compatible",
				"baseURL": "https://mimo.test/v1",
				"models": []any{
					map[string]any{"id": "xiaomi/mimo-v2.6-pro", "name": "xiaomi/mimo-v2.6-pro"},
					map[string]any{"id": "gpt-4o", "name": "gpt-4o", "vision": false},
				},
			},
		},
	})

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	silent, ok := cfg.ModelInfo("xiaomi", "xiaomi/mimo-v2.6-pro")
	if !ok {
		t.Fatal("the model did not load")
	}
	if silent.VisionSet || !silent.Vision {
		t.Fatalf("a model with no vision key: %+v", silent)
	}
	if published := VisionFor(silent.ID, silent.Vision, silent.VisionSet); !published {
		t.Fatal("a model the vendor publishes as multimodal should see when the file is silent")
	}
	blind, _ := cfg.ModelInfo("xiaomi", "gpt-4o")
	if !blind.VisionSet || blind.Vision {
		t.Fatalf("an explicit false must stay blind through load: %+v", blind)
	}
}
