package app

import (
	"io"
	"log/slog"
	"testing"

	"copher/internal/config"
	"copher/internal/provider"
)

func registryOf(t *testing.T, cfg *config.Config) *provider.Registry {
	t.Helper()
	r, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A default the project cannot serve is dropped for one it can, in a choice that
// does not depend on map iteration order.
func TestRepairDefaultsFallsBackToCatalog(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "qwen/qwen-plus"
	cfg.Providers = map[string]config.Provider{
		"zed":  {Type: "openai-compatible", BaseURL: "https://example.com/v1", APIKey: "k", Models: []config.ModelConfig{{ID: "m"}}},
		"beta": {Type: "openai-compatible", BaseURL: "https://example.com/v1", APIKey: "k", Models: []config.ModelConfig{{ID: "m"}}},
		"fake": {Type: "fake", Models: []config.ModelConfig{{ID: "echo"}}},
	}
	repairDefaults(cfg, registryOf(t, cfg), slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Sorted, and the offline echo provider loses to a real one.
	if cfg.Model != "beta/m" {
		t.Fatalf("cfg.Model = %q, want beta/m", cfg.Model)
	}
}

// The offline echo model is what Validate picks when nothing else is configured, so
// a catalog that holds only fake providers keeps it rather than clearing to "".
func TestRepairDefaultsKeepsFakeWhenItIsAllThereIs(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "qwen/qwen-plus"
	cfg.Providers = map[string]config.Provider{
		"fake": {Type: "fake", Models: []config.ModelConfig{{ID: "echo"}}},
	}
	repairDefaults(cfg, registryOf(t, cfg), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if cfg.Model != "fake/echo" {
		t.Fatalf("cfg.Model = %q, want fake/echo", cfg.Model)
	}
}

// A usable default is nobody's business: it survives untouched, and so does an agent
// that points at a second real provider.
func TestRepairDefaultsLeavesUsableModels(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "qwen/qwen-plus"
	cfg.Providers = map[string]config.Provider{
		"qwen":     {Type: "openai-compatible", BaseURL: "https://example.com/v1", APIKey: "k", Models: []config.ModelConfig{{ID: "qwen-plus"}}},
		"deepseek": {Type: "openai-compatible", BaseURL: "https://example.com/v1", APIKey: "k", Models: []config.ModelConfig{{ID: "chat"}}},
	}
	cfg.Agents = map[string]config.Agent{
		"build":    {Model: "qwen/qwen-plus"},
		"explorer": {Model: "deepseek/chat"},
		"ghost":    {Model: "nope/nope"},
	}
	repairDefaults(cfg, registryOf(t, cfg), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if cfg.Model != "qwen/qwen-plus" {
		t.Fatalf("cfg.Model = %q, want it untouched", cfg.Model)
	}
	if got := cfg.Agents["explorer"].Model; got != "deepseek/chat" {
		t.Fatalf("explorer model = %q, want it untouched", got)
	}
	if got := cfg.Agents["ghost"].Model; got != "qwen/qwen-plus" {
		t.Fatalf("ghost model = %q, want the project default", got)
	}
}
