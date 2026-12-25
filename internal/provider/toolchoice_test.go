package provider

import (
	"net/http"
	"testing"

	"copher/internal/config"
)

// ToolChoice is the harness's lever after a repetition loop: the re-ask has to
// force a tool call instead of another essay. Each provider spells that
// differently on the wire, and a request that advertises no tool must not pin
// one — the provider would reject it.

func toolChoiceRequest(choice string) Request {
	return Request{
		Model:      "m1",
		Messages:   []Message{{Role: "user", Text: "hi"}},
		MaxTokens:  1024,
		Tools:      []ToolSpec{{Name: "read_file", Description: "read", Schema: rawSchema}},
		ToolChoice: choice,
	}
}

func TestOpenAIToolChoiceIsSentAsAString(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewOpenAI("oa", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, toolChoiceRequest("required"))
	if got := body["tool_choice"]; got != "required" {
		t.Fatalf("openai tool_choice = %v, want \"required\"", got)
	}
}

func TestAnthropicToolChoiceIsSentAsAnObject(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewAnthropic("an", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, toolChoiceRequest("required"))
	tc, ok := body["tool_choice"].(map[string]any)
	if !ok {
		t.Fatalf("anthropic tool_choice should be an object, got %T (%v)", body["tool_choice"], body["tool_choice"])
	}
	if tc["type"] != "any" {
		t.Fatalf("anthropic tool_choice.type = %v, want any", tc["type"])
	}
}

func TestGeminiToolChoiceIsSentAsAFunctionCallingMode(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewGemini("gm", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, toolChoiceRequest("required"))
	tc, ok := body["toolConfig"].(map[string]any)
	if !ok {
		t.Fatalf("gemini toolConfig missing: %v", body["toolConfig"])
	}
	fc, ok := tc["functionCallingConfig"].(map[string]any)
	if !ok || fc["mode"] != "ANY" {
		t.Fatalf("gemini functionCallingConfig = %v, want mode ANY", tc["functionCallingConfig"])
	}
}

func TestToolChoiceIsDroppedWithoutTools(t *testing.T) {
	req := toolChoiceRequest("required")
	req.Tools = nil
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewGemini("gm", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, req)
	if _, ok := body["toolConfig"]; ok {
		t.Fatalf("a request with no tools must not pin toolConfig: %v", body["toolConfig"])
	}
}
