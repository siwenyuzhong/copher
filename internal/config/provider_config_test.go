package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/secret"
)

// plantGlobalConfig writes a global config file into the test's XDG directory
// and hands back its path.
func plantGlobalConfig(t *testing.T, data map[string]any) string {
	t.Helper()
	path, err := GlobalProviderConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func globalProviderModels(t *testing.T, pid string) string {
	t.Helper()
	raw, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	entry, ok := data["providers"].(map[string]any)[pid].(map[string]any)
	if !ok {
		return ""
	}
	var ids []string
	for _, mv := range entry["models"].([]any) {
		if mm, ok := mv.(map[string]any); ok {
			ids = append(ids, mm["id"].(string))
		}
	}
	return strings.Join(ids, ",")
}

func mustGlobalConfigPath(t *testing.T) string {
	t.Helper()
	path, err := GlobalProviderConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func twoModelConfig() map[string]any {
	return map[string]any{
		"model": "demo/alpha",
		"providers": map[string]any{
			"demo": map[string]any{
				"type":    "fake",
				"baseURL": "https://demo.test/v1",
				"models": []any{
					map[string]any{"id": "alpha", "name": "Alpha"},
					map[string]any{"id": "beta", "name": "Beta"},
				},
			},
			"other": map[string]any{"type": "fake", "models": []any{map[string]any{"id": "gamma"}}},
		},
	}
}

// A delete takes the one model out and leaves the rest of the file alone: the
// sibling model, the untouched provider and every key outside providers.
func TestRemoveModelKeepsEverythingElse(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, twoModelConfig())

	path, removed, err := RemoveModel("demo", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Fatal("the delete reported nothing to remove")
	}
	if path != mustGlobalConfigPath(t) {
		t.Fatalf("reported the wrong file: %s", path)
	}
	if got := globalProviderModels(t, "demo"); got != "beta" {
		t.Fatalf("demo kept %q", got)
	}
	if got := globalProviderModels(t, "other"); got != "gamma" {
		t.Fatalf("the untouched provider lost its models: %q", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(raw); !strings.Contains(s, `"baseURL": "https://demo.test/v1"`) || !strings.Contains(s, `"model": "demo/alpha"`) {
		t.Fatalf("the rewrite dropped the provider's other keys or the top-level model:\n%s", s)
	}
}

// The last model out takes the provider entry with it, so an empty shell with a
// sealed key and no model does not linger in the config.
func TestRemoveModelDropsAnEmptiedProvider(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, twoModelConfig())

	for _, mid := range []string{"alpha", "beta"} {
		if _, removed, err := RemoveModel("demo", mid); err != nil || !removed {
			t.Fatalf("removing %s: removed=%v err=%v", mid, removed, err)
		}
	}
	if got := globalProviderModels(t, "demo"); got != "" {
		t.Fatalf("the emptied provider is still configured: %q", got)
	}
	if got := globalProviderModels(t, "other"); got != "gamma" {
		t.Fatalf("the other provider was collateral damage: %q", got)
	}
}

// A model the file does not define reports itself: it comes from a .jsonc, a
// project config or the environment, and none of those is this writer's to
// rewrite.
func TestRemoveModelReportsAForeignModel(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, twoModelConfig())
	before, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}

	if _, removed, err := RemoveModel("demo", "not-there"); err != nil {
		t.Fatal(err)
	} else if removed {
		t.Fatal("an absent model reported itself as deleted")
	}
	if _, removed, err := RemoveModel("ghost", "alpha"); err != nil {
		t.Fatal(err)
	} else if removed {
		t.Fatal("an absent provider reported a deletion")
	}
	after, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a refused delete still rewrote the config")
	}
}

func TestRemoveModelWithoutAConfigFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, removed, err := RemoveModel("demo", "alpha"); err != nil || removed {
		t.Fatalf("no file on disk: removed=%v err=%v", removed, err)
	}
}

// The save path keeps the key off the disk in the clear: what lands in the file
// is the sealed marker, and a second model for the same provider joins the list
// instead of replacing it.
func TestSaveProviderSealsTheKeyAndKeepsSiblings(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("COPHER_KEYCHAIN", "off")

	plantGlobalConfig(t, twoModelConfig())
	if _, err := SaveProvider(state, "demo", "https://demo.test/v1", "sk-secret", "gamma"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "sk-secret") {
		t.Fatal("the API key reached the config in the clear")
	}
	if got := globalProviderModels(t, "demo"); !strings.Contains(got, "alpha") || !strings.Contains(got, "gamma") {
		t.Fatalf("the models were not merged: %q", got)
	}
	if !strings.Contains(s, secret.Marker) {
		t.Fatalf("the key is stored but not sealed:\n%s", s)
	}
}
