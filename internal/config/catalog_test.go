package config

import "testing"

func TestContextWindowTakesTheLongestPrefix(t *testing.T) {
	cases := []struct {
		id   string
		want int
	}{
		// The family name must not shadow the more specific one below it.
		{"gpt-4.1-mini", 1047576},
		{"gpt-4o-2024-11-20", 128000},
		{"gpt-4-1106-preview", 128000},
		{"gpt-4-32k", 32768},
		{"gpt-4-0613", 8192},
		{"gpt-3.5-turbo-0125", 4096},
		{"gpt-3.5-turbo", 16385},
		{"claude-2.1", 100000},
		{"claude-sonnet-4-5-20250929", 200000},
	}
	for _, c := range cases {
		got, ok := ContextWindow(c.id)
		if !ok || got != c.want {
			t.Errorf("ContextWindow(%q) = %d, %v; want %d", c.id, got, ok, c.want)
		}
	}
}

// A reference reaches the lookup whole, and an aggregator nests a vendor name
// inside the model id. Everything before the last slash is namespace.
func TestContextWindowIgnoresProviderNamespace(t *testing.T) {
	for _, id := range []string{
		"gpt-4o", "openai/gpt-4o", "GPT-4O",
		"openrouter/anthropic/claude-sonnet-4.5", "  qwen-long  ",
	} {
		got, ok := ContextWindow(id)
		if !ok || got <= 0 {
			t.Errorf("ContextWindow(%q) = %d, %v", id, got, ok)
		}
	}
	if got, _ := ContextWindow("openai/gpt-4o"); got != 128000 {
		t.Errorf("reference form disagreed with the bare id: %d", got)
	}
}

// Not knowing is a result, not a number: a model with no published window in the
// table must report itself unknown so the caller can say so in the config docs
// rather than hand back a confident guess.
func TestContextWindowIsSilentAboutUnverifiedModels(t *testing.T) {
	// deepseek-v4-flash and glm-5.3-flash are verified against vendor docs (1M and
	// 200K respectively); everything below is still unverified.
	for _, id := range []string{"", "   ", "fake/echo", "my-gateway-70b", "grok-3", "kimi-k2", "glm-4-plus"} {
		if got, ok := ContextWindow(id); ok {
			t.Errorf("ContextWindow(%q) claimed %d for a model nobody verified", id, got)
		}
	}
}

// Every row has to be reachable by its own prefix. A row that a longer row of a
// different family shadows is dead weight in the table, and one whose window
// contradicts its own name is a typo.
func TestEveryCatalogueRowResolvesToItself(t *testing.T) {
	for _, w := range modelWindows {
		got, ok := ContextWindow(w.prefix)
		if !ok || got != w.context {
			t.Errorf("row %q resolves to %d, %v; want %d", w.prefix, got, ok, w.context)
		}
		if w.context <= 0 {
			t.Errorf("row %q has no window", w.prefix)
		}
	}
}
