package agent

import (
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

func tuningEngine(t *testing.T) *Engine {
	t.Helper()
	cfg := config.Default()
	cfg.Providers["fake"] = config.Provider{Type: "fake", Models: []config.ModelConfig{
		{ID: "echo", Context: 128000, Output: 8192},
		{ID: "big", Context: 200000, Output: 100000},
		{ID: "thinker", Context: 200000, Output: 16384, Reasoning: true, ReasoningEffort: "low"},
		{ID: "tiny4k", Context: 4096, Output: 1024},
		{ID: "pint", Context: 100, Output: 40},
	}}
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &Engine{cfg: cfg, providers: reg}
}

// TestAgentReasoningEffortOverride checks the per-agent override wins over the
// model registry, including "off" clearing the reasoning flag.
func TestAgentReasoningEffortOverride(t *testing.T) {
	e := tuningEngine(t)
	req := e.buildRequest(config.Agent{ReasoningEffort: "high"}, "", "fake/thinker", nil, nil, 128000, 0, "")
	if req.ReasoningEffort != "high" || !req.Reasoning {
		t.Fatalf("high override: effort=%q reasoning=%v", req.ReasoningEffort, req.Reasoning)
	}
	req = e.buildRequest(config.Agent{ReasoningEffort: "off"}, "", "fake/thinker", nil, nil, 128000, 0, "")
	if req.ReasoningEffort != "off" || req.Reasoning {
		t.Fatalf("off override: effort=%q reasoning=%v", req.ReasoningEffort, req.Reasoning)
	}
	// No override keeps the model registry's setting.
	req = e.buildRequest(config.Agent{}, "", "fake/thinker", nil, nil, 128000, 0, "")
	if req.ReasoningEffort != "low" || !req.Reasoning {
		t.Fatalf("no override: effort=%q reasoning=%v", req.ReasoningEffort, req.Reasoning)
	}
}

func TestRequestTuningUsesModelCapability(t *testing.T) {
	e := tuningEngine(t)
	if maxTok, r, ef := e.requestTuning("fake/echo"); maxTok != 8192 || r || ef != "" {
		t.Fatalf("echo: %d %v %q", maxTok, r, ef)
	}
	// The old code pinned every model at 8192; a model that declares more
	// must get the benefit — up to a sane ceiling.
	if maxTok, _, _ := e.requestTuning("fake/big"); maxTok != 32768 {
		t.Fatalf("big should be clamped to the 32768 ceiling, got %d", maxTok)
	}
	if maxTok, r, ef := e.requestTuning("fake/thinker"); maxTok != 16384 || !r || ef != "low" {
		t.Fatalf("thinker: %d %v %q", maxTok, r, ef)
	}
	// An unknown ref keeps the floor rather than collapsing to zero.
	if maxTok, _, _ := e.requestTuning("no/such"); maxTok != 8192 {
		t.Fatalf("unknown model: %d", maxTok)
	}
}

// A session can point at a model the registry never heard of (a stale reference,
// a hand-typed one). The published window still beats the flat default, so a 1M
// model is not compacted as if it were a 128k model.
func TestContextLimitKnowsThePublishedWindows(t *testing.T) {
	e := tuningEngine(t)
	unknown := e.contextLimit("gw/unlisted-70b")
	published := e.contextLimit("gw/gpt-4.1")
	if published <= unknown+100000 {
		t.Fatalf("gpt-4.1 got %d and an unknown model got %d", published, unknown)
	}
	// A model with a genuinely small window is the case where guessing big is the
	// dangerous direction: the request would fail instead of the history folding.
	tiny := e.contextLimit("gw/gpt-4-0613")
	if tiny >= 8192 {
		t.Fatalf("an 8192 token model reported a %d token working window", tiny)
	}
	if tiny <= 0 {
		t.Fatalf("working window collapsed to %d", tiny)
	}
}

// The working budget is a slice of the model's own window, never a flat number
// that happens to be larger than it. An absolute floor asked a 4K model for 4000
// tokens of history into a 4096-token context: the request failed at the gateway
// instead of the history folding, and the failure cost a call plus a summarisation.
func TestContextLimitNeverAsksForMoreThanTheWindowHolds(t *testing.T) {
	e := tuningEngine(t)
	for _, tc := range []struct {
		ref    string
		window int
	}{{"fake/pint", 100}, {"fake/tiny4k", 4096}, {"fake/echo", 128000}} {
		limit := e.contextLimit(tc.ref)
		if limit > tc.window {
			t.Fatalf("%s: budget %d exceeds its %d token window", tc.ref, limit, tc.window)
		}
		if limit <= 0 {
			t.Fatalf("%s: budget collapsed to %d", tc.ref, limit)
		}
		// The reserve has to survive a small window too: a budget equal to the
		// whole window leaves the answer nowhere to go.
		if limit == tc.window {
			t.Fatalf("%s: the whole window is spent on history, nothing left to answer with", tc.ref)
		}
	}
}

func TestTrimOldToolOutputs(t *testing.T) {
	big := strings.Repeat("x", 9000)
	msgs := []provider.Message{}
	for i := 0; i < 6; i++ {
		msgs = append(msgs,
			provider.Message{Role: "assistant", Text: "call"},
			provider.Message{Role: "tool", ToolCallID: "c", ToolName: "read", Text: big},
			provider.Message{Role: "user", Text: "next"},
		)
	}
	out := trimOldToolOutputs(msgs)
	var clamped, whole int
	for _, m := range out {
		if m.Role != "tool" {
			continue
		}
		if strings.Contains(m.Text, "其余 4904 字节未发送") {
			clamped++
		} else if len(m.Text) == 9000 {
			whole++
		}
	}
	if clamped != 2 || whole != 4 {
		t.Fatalf("6 results: want the 4 newest whole, got whole=%d clamped=%d", whole, clamped)
	}
	// The marker is a standing instruction the model obeys, and it used to read
	// "需要完整内容请重新运行该工具" — one session answered that by reading the same
	// file fourteen times. It now names the tool and asks for the missing slice.
	for _, m := range out {
		if m.Role != "tool" || !strings.Contains(m.Text, "其余 4904 字节未发送") {
			continue
		}
		if !strings.Contains(m.Text, "read") {
			t.Fatalf("the marker does not say which tool it clamps: %s", m.Text[4000:])
		}
		if strings.Contains(m.Text, "重新运行该工具") {
			t.Fatal("the marker tells the model to re-run the whole call again")
		}
	}
	// The clamped copy keeps the head of the original output.
	for _, m := range out {
		if m.Role == "tool" && strings.Contains(m.Text, "字节未发送") && !strings.HasPrefix(m.Text, strings.Repeat("x", 100)) {
			t.Fatal("clamped output should keep its head")
		}
	}
	// A window of four or fewer is left alone entirely.
	few := []provider.Message{{Role: "tool", Text: big}, {Role: "tool", Text: big}, {Role: "tool", Text: big}, {Role: "tool", Text: big}}
	if got := trimOldToolOutputs(few); len(got[0].Text) != 9000 {
		t.Fatal("recent results must pass through untouched")
	}
}

// TestSmallWindowKeepsTheWholeRequestInsideTheBudget checks the four parts of a
// request share one budget. A 2200-token window with a 6000-byte system prompt
// used to reserve a floor of history plus the model's full output window and
// send more than the window could hold; only the gateway's refusal noticed.
func TestSmallWindowKeepsTheWholeRequestInsideTheBudget(t *testing.T) {
	e := tuningEngine(t)
	system := strings.Repeat("system instruction. ", 350) // ~6300 bytes, ~1600 tokens
	// Several messages, so the budget can be met by dropping the oldest rather
	// than by the one exemption fitProviderMessages keeps for the newest.
	var msgs []*core.Message
	for i := 0; i < 6; i++ {
		msgs = append(msgs, &core.Message{
			ID: "m" + string(rune('a'+i)), Role: core.RoleUser,
			Parts: []*core.Part{{ID: "p" + string(rune('a'+i)), Type: core.PartText, Text: strings.Repeat("history ", 250)}},
		})
	}
	msgs = append(msgs, &core.Message{
		ID: "last", Role: core.RoleUser,
		Parts: []*core.Part{{ID: "plast", Type: core.PartText, Text: "the newest question"}},
	})
	const limit = 2200
	req := e.buildRequest(config.Agent{}, system, "fake/tiny4k", msgs, nil, limit, 0, "")

	sent := provider.EstimateTokens(req.System) + toolTokens(req.Tools) + req.MaxTokens
	for _, m := range req.Messages {
		sent += providerMessageTokens(m) + 6
	}
	if sent > limit {
		t.Fatalf("request carries %d tokens into a %d-token budget: system=%d history=%d answer=%d",
			sent, limit, provider.EstimateTokens(req.System), sent-req.MaxTokens-provider.EstimateTokens(req.System), req.MaxTokens)
	}
	if req.MaxTokens <= 0 {
		t.Fatalf("answer window = %d, want a positive cap", req.MaxTokens)
	}
}
