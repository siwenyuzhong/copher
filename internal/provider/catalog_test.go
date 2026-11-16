package provider

import (
	"testing"

	"copher/internal/config"
)

// A model id is usually all someone writes down. The catalog still has to give
// the compactor a window, and the published number beats the flat default.
func TestCatalogFillsTheWindowAModelLeftOut(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.Provider{
		"gw": {Type: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k", Models: []config.ModelConfig{
			{ID: "gpt-4.1-mini"},
			{ID: "claude-sonnet-4-5"},
			{ID: "some-70b-on-my-laptop"},
			{ID: "gpt-4o", Context: 32000, Output: 4000},
		}},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]int{
		"gw/gpt-4.1-mini":          1047576,
		"gw/claude-sonnet-4-5":     200000,
		"gw/some-70b-on-my-laptop": config.DefaultContextWindow,
		// What the operator wrote always wins over what the table assumes.
		"gw/gpt-4o": 32000,
	} {
		mi, ok := r.Model(ref)
		if !ok {
			t.Fatalf("%s is not in the catalog", ref)
		}
		if mi.Context != want {
			t.Errorf("%s context = %d, want %d", ref, mi.Context, want)
		}
		if mi.Output <= 0 {
			t.Errorf("%s output = %d", ref, mi.Output)
		}
	}
	if mi, _ := r.Model("gw/gpt-4o"); mi.Output != 4000 {
		t.Errorf("configured output was replaced: %d", mi.Output)
	}
	if mi, _ := r.Model("gw/some-70b-on-my-laptop"); mi.Output != config.DefaultOutputWindow {
		t.Errorf("unknown model output = %d, want the floor", mi.Output)
	}
}

// Reload is the other door into the catalog, and it must shape entries the same
// way rather than keeping its own copy of the defaults.
func TestReloadUsesTheSameWindowsAsNewRegistry(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.Provider{
		"gw": {Type: "fake", Models: []config.ModelConfig{{ID: "deepseek-chat"}}},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := r.Model("gw/deepseek-chat")
	cfg.Providers["gw"] = config.Provider{Type: "fake", Models: []config.ModelConfig{{ID: "qwen-long"}}}
	if err := r.Reload(cfg); err != nil {
		t.Fatal(err)
	}
	after, _ := r.Model("gw/qwen-long")
	if before.Context != 64000 {
		t.Fatalf("new registry context = %d, want the published 64000", before.Context)
	}
	if after.Context != 1000000 {
		t.Fatalf("reloaded context = %d, want the published 1000000", after.Context)
	}
	if _, ok := r.Model("gw/deepseek-chat"); ok {
		t.Fatal("reload kept a model the new config dropped")
	}
}

// Only the provider the shipped config defines is kept out of the picker. A fake
// provider somebody wrote into a config on purpose stays listed: hiding what an
// operator typed is not what this flag is for.
func TestVisibleModelsKeepsOnlyTheOfflineProviderOut(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.Provider{
		config.OfflineProviderID: {Type: "fake", Models: []config.ModelConfig{{ID: "echo"}}},
		"inmem":                  {Type: "fake", Models: []config.ModelConfig{{ID: "only-here"}}},
		"gw":                     {Type: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k", Models: []config.ModelConfig{{ID: "gpt-4o"}}},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	visible := map[string]bool{}
	for _, m := range r.VisibleModels() {
		visible[m.Ref] = true
	}
	for ref, want := range map[string]bool{
		"fake/echo":       false,
		"inmem/only-here": true,
		"gw/gpt-4o":       true,
	} {
		if visible[ref] != want {
			t.Errorf("%s visible = %v, want %v", ref, visible[ref], want)
		}
	}
	// The catalog a session resolves against stays complete: an old conversation
	// still names the model it was started with.
	for _, ref := range []string{"fake/echo", "inmem/only-here", "gw/gpt-4o"} {
		if _, ok := r.Model(ref); !ok {
			t.Errorf("%s is missing from the full catalog", ref)
		}
	}
	if m, ok := r.Model("fake/echo"); !ok || !m.Hidden {
		t.Errorf("fake/echo hidden = %v, want true", m.Hidden)
	}
}
