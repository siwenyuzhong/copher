package provider

import (
	"encoding/json"
	"net/http"
	"testing"

	"copher/internal/config"
)

var rawSchema = json.RawMessage(`{"type":"object"}`)

// The thinking budget is the single biggest cost before the first visible
// word, so the effort knob must actually reach the wire — and "off" must
// remove thinking entirely rather than silently shrink it.
func TestAnthropicThinkingBudgetFollowsEffort(t *testing.T) {
	post := func(effort string, temperature *float64) map[string]any {
		return bodyOf(t, func(c *http.Client, url string) Provider {
			return NewAnthropic("an", config.Provider{BaseURL: url, APIKey: "k"}, c)
		}, Request{
			System: "s", Messages: []Message{{Role: "user", Text: "hi"}},
			MaxTokens: 16384, Reasoning: true, ReasoningEffort: effort, Temperature: temperature,
		})
	}
	budgetOf := func(body map[string]any) int {
		th, ok := body["thinking"].(map[string]any)
		if !ok {
			return -1
		}
		return int(th["budget_tokens"].(float64))
	}
	if got := budgetOf(post("", nil)); got != 4096 {
		t.Fatalf("default budget = %d, want 4096", got)
	}
	if got := budgetOf(post("low", nil)); got != 1024 {
		t.Fatalf("low budget = %d, want 1024", got)
	}
	if got := budgetOf(post("high", nil)); got != 8192 {
		t.Fatalf("high budget = %d, want 8192", got)
	}
	off := post("off", nil)
	if _, ok := off["thinking"]; ok {
		t.Fatalf("off must remove thinking entirely: %v", off["thinking"])
	}
	// A temperature survives only when thinking is off — with thinking on,
	// Anthropic rejects anything but 1 and the code deletes the key.
	tr := 0.7
	body := post("off", &tr)
	if v, ok := body["temperature"].(float64); !ok || v != 0.7 {
		t.Fatalf("thinking-off request should keep the temperature, got %v", body["temperature"])
	}
}

// Prompt caching: the system prompt and the whole tool catalog are re-sent
// on every step of a turn. Marking their ends as ephemeral cache breakpoints
// turns that repeated prefill into a cache read.
func TestAnthropicCachesSystemAndTools(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewAnthropic("an", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, Request{
		System: "sys", Messages: []Message{{Role: "user", Text: "hi"}}, MaxTokens: 1024,
		Tools: []ToolSpec{{Name: "a", Description: "A", Schema: rawSchema}, {Name: "b", Description: "B", Schema: rawSchema}},
	})
	sys, ok := body["system"].([]any)
	if !ok || len(sys) != 1 {
		t.Fatalf("system should be a single cached block, got %T", body["system"])
	}
	if cc := sys[0].(map[string]any)["cache_control"]; cc == nil {
		t.Fatal("the system block needs a cache breakpoint")
	}
	tools := body["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %v", tools)
	}
	if tools[0].(map[string]any)["cache_control"] != nil {
		t.Fatal("only the last tool carries the breakpoint")
	}
	if tools[1].(map[string]any)["cache_control"] == nil {
		t.Fatal("the last tool should carry the cache breakpoint")
	}
}

func TestOpenAIReasoningEffortOnTheWire(t *testing.T) {
	post := func(reasoning bool, effort string) map[string]any {
		return bodyOf(t, func(c *http.Client, url string) Provider {
			return NewOpenAI("oa", config.Provider{BaseURL: url, APIKey: "k"}, c)
		}, Request{
			Messages: []Message{{Role: "user", Text: "hi"}}, MaxTokens: 1024,
			Reasoning: reasoning, ReasoningEffort: effort,
		})
	}
	b := post(true, "")
	if b["enable_thinking"] != true {
		t.Fatalf("reasoning model should keep enable_thinking, got %v", b["enable_thinking"])
	}
	if _, ok := b["reasoning_effort"]; ok {
		t.Fatal("no effort means no reasoning_effort key")
	}
	b = post(true, "low")
	if b["enable_thinking"] != true || b["reasoning_effort"] != "low" {
		t.Fatalf("low should send both switches: %v", b)
	}
	b = post(true, "off")
	if b["enable_thinking"] != false {
		t.Fatalf(`"off" must send enable_thinking=false, got %v`, b["enable_thinking"])
	}
	if _, ok := b["reasoning_effort"]; ok {
		t.Fatal(`"off" must not send an effort value a strict gateway could reject`)
	}
}
