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
	if _, err := SaveProvider(state, "demo", "https://demo.test/v1", "sk-secret", "gamma", "", nil, nil, nil); err != nil {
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

// The thinking level the panel and /connect write lands on the model entry and
// comes back for the edit form: a tier turns the reasoning flag on, "off" drops
// it, and clearing the level keeps whatever flag was there.
// A model added from the panel can be told it sees pictures, and an edit that says
// nothing about it leaves the flag where the file had it. The second half matters as
// much as the first: a form that never learned the field must not blind a model.
func TestSaveAndUpdateModelKeepTheVisionFlag(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("COPHER_KEYCHAIN", "off")

	yes := true
	if _, err := SaveProvider(state, "xiaomi", "https://mimo.test/v1", "", "xiaomi/mimo-v2.6-pro", "", &yes, nil, nil); err != nil {
		t.Fatal(err)
	}
	if m, found, _, _ := GlobalModelEntry("xiaomi", "xiaomi/mimo-v2.6-pro"); !found || !m.Vision {
		t.Fatalf("a model saved as visual should prefill as visual: %+v", m)
	}

	// An id-only entry is answered from the published table rather than from the
	// file's silence, so the form prefills what the model actually is.
	if _, err := SaveProvider(state, "xiaomi", "", "", "mimo-v2.6-flash", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if m, _, _, _ := GlobalModelEntry("xiaomi", "mimo-v2.6-flash"); !m.Vision {
		t.Fatal("a published multimodal model should prefill as visual even with nothing written")
	}
	if m, _, _, _ := GlobalModelEntry("xiaomi", "xiaomi/mimo-v2.6-pro"); !m.Vision {
		t.Fatalf("the explicit flag survived a sibling add: %+v", m)
	}

	// An edit with no vision in the body keeps the flag...
	if _, updated, err := UpdateModel("", "xiaomi", "xiaomi/mimo-v2.6-pro", "", "", "", "xiaomi/mimo-v2.6-pro", nil, nil, nil, nil); err != nil || !updated {
		t.Fatalf("edit: updated=%v err=%v", updated, err)
	}
	if m, _, _, _ := GlobalModelEntry("xiaomi", "xiaomi/mimo-v2.6-pro"); !m.Vision {
		t.Fatal("an edit that says nothing about vision blinded the model")
	}
	// ...and one that says false writes the operator's answer, read back from the
	// file rather than through the published table that would keep saying yes.
	no := false
	if _, updated, err := UpdateModel("", "xiaomi", "xiaomi/mimo-v2.6-pro", "", "", "", "xiaomi/mimo-v2.6-pro", nil, &no, nil, nil); err != nil || !updated {
		t.Fatalf("edit: updated=%v err=%v", updated, err)
	}
	entry, err := nested(readConfigFile(t, mustGlobalConfigPath(t)), "providers", "xiaomi")
	if err != nil {
		t.Fatal(err)
	}
	model := entry["models"].([]any)[0].(map[string]any)
	if written, ok := model["vision"].(bool); !ok || written {
		t.Fatalf("an explicit false was not stored: %v", model["vision"])
	}
}

// The context window a person writes over the auto-detection lands on the model
// entry and comes back for the edit form; an explicit 0 removes it so the
// catalog answers with its published table and default again.
func TestSaveAndUpdateModelManageTheContextWindow(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("COPHER_KEYCHAIN", "off")

	oneMillion := 1048576
	if _, err := SaveProvider(state, "demo", "https://demo.test/v1", "", "alpha", "", nil, &oneMillion, nil); err != nil {
		t.Fatal(err)
	}
	m, found, _, err := GlobalModelEntry("demo", "alpha")
	if err != nil || !found || m.Context == nil || *m.Context != oneMillion {
		t.Fatalf("entry: found=%v ctx=%v err=%v", found, m.Context, err)
	}

	// An edit that says nothing about the window leaves it alone...
	if _, updated, err := UpdateModel("", "demo", "alpha", "demo", "", "", "alpha", nil, nil, nil, nil); err != nil || !updated {
		t.Fatalf("edit: updated=%v err=%v", updated, err)
	}
	if m, _, _, _ := GlobalModelEntry("demo", "alpha"); m.Context == nil || *m.Context != oneMillion {
		t.Fatal("an edit that says nothing about context dropped the window")
	}

	// ...and an explicit 0 removes the key so auto-detection answers again.
	zero := 0
	if _, updated, err := UpdateModel("", "demo", "alpha", "demo", "", "", "alpha", nil, nil, &zero, nil); err != nil || !updated {
		t.Fatalf("clear: updated=%v err=%v", updated, err)
	}
	raw, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"context"`) {
		t.Fatalf("an explicit 0 left the window in the file:\n%s", raw)
	}
	if m, _, _, _ := GlobalModelEntry("demo", "alpha"); m.Context != nil {
		t.Fatalf("a cleared window should read back as auto: %v", m.Context)
	}
}

func TestSaveProviderKeepsExistingConnectionAndFields(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("COPHER_KEYCHAIN", "off")
	plantGlobalConfig(t, map[string]any{
		"providers": map[string]any{
			"demo": map[string]any{
				"type":    "openai-compatible",
				"baseURL": "https://demo.test/v1",
				"apiKey":  "sk-existing",
				"headers": map[string]any{"X-Demo": "kept"},
				"models":  []any{map[string]any{"id": "alpha"}},
			},
		},
	})

	if _, err := SaveProvider(state, "demo", "", "", "beta", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(mustGlobalConfigPath(t))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"baseURL": "https://demo.test/v1"`, `"apiKey": "sk-existing"`, `"X-Demo": "kept"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("existing provider field %s was lost:\n%s", want, s)
		}
	}
	if got := globalProviderModels(t, "demo"); got != "alpha,beta" {
		t.Fatalf("models = %q, want alpha,beta", got)
	}
}

func TestSaveProviderPinsThinkingLevelAndDetailReturnsIt(t *testing.T) {
	home, state := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("COPHER_KEYCHAIN", "off")

	if _, err := SaveProvider(state, "demo", "https://demo.test/v1", "", "alpha", "low", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	m, found, _, err := GlobalModelEntry("demo", "alpha")
	if err != nil || !found {
		t.Fatalf("entry: found=%v err=%v", found, err)
	}
	if !m.Reasoning || m.ReasoningEffort != "low" {
		t.Fatalf("stored tuning: %+v", m)
	}

	off := "off"
	if _, updated, err := UpdateModel("", "demo", "alpha", "demo", "", "", "alpha", &off, nil, nil, nil); err != nil || !updated {
		t.Fatalf("turn thinking off: updated=%v err=%v", updated, err)
	}
	if m, _, _, _ = GlobalModelEntry("demo", "alpha"); m.Reasoning || m.ReasoningEffort != "off" {
		t.Fatalf("off left a thinking flag behind: %+v", m)
	}

	clear := ""
	if _, updated, err := UpdateModel("", "demo", "alpha", "demo", "", "", "alpha", &clear, nil, nil, nil); err != nil || !updated {
		t.Fatalf("clear level: updated=%v err=%v", updated, err)
	}
	if m, _, _, _ = GlobalModelEntry("demo", "alpha"); m.ReasoningEffort != "" {
		t.Fatalf("cleared level still stored: %+v", m)
	}
}
