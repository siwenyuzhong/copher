package agent

import (
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

func textMsg(role string, ch byte, n int) *core.Message {
	return &core.Message{
		Role:  role,
		Parts: []*core.Part{{Type: core.PartText, Text: strings.Repeat(string(ch), n)}},
	}
}

func turns(count int) []*core.Message {
	var msgs []*core.Message
	for i := 0; i < count; i++ {
		msgs = append(msgs, textMsg(core.RoleUser, 'a', 400), textMsg(core.RoleAssistant, 'b', 400))
	}
	return msgs
}

func TestSplitIndexKeepsRecentTurns(t *testing.T) {
	msgs := turns(6) // 12 messages, ~100 tokens each text
	cut := splitIndex(msgs, 250)
	if cut <= 0 || cut >= len(msgs) {
		t.Fatalf("cut %d out of range", cut)
	}
	if msgs[cut].Role != core.RoleUser {
		t.Fatalf("cut %d does not land on a turn start (%s)", cut, msgs[cut].Role)
	}
	tail := len(msgs) - cut
	if tail < 2 || tail > 4 {
		t.Fatalf("tail %d messages, want ~2 within 250 tokens", tail)
	}
}

// A project analysis is one prompt followed by dozens of tool steps. There is no
// turn start inside that slice, so the cut has to land mid-turn; falling back to
// "keep the whole turn" left the window over the line and compact() folded
// nothing, step after step.
func TestSplitIndexCutsInsideOneLongTurn(t *testing.T) {
	msgs := []*core.Message{textMsg(core.RoleUser, 'u', 400)}
	for i := 0; i < 12; i++ {
		msgs = append(msgs, textMsg(core.RoleAssistant, 'b', 4000))
	}
	cut := splitIndex(msgs, 2500)
	if cut <= 0 || cut >= len(msgs) {
		t.Fatalf("cut %d out of range for a single long turn", cut)
	}
	if msgs[cut].Role == core.RoleUser {
		t.Fatalf("cut %d landed on the only turn start; want a mid-turn cut", cut)
	}
}

func TestSplitIndexKeepsNewestWhenItAloneOverflows(t *testing.T) {
	msgs := []*core.Message{textMsg(core.RoleUser, 'u', 400), textMsg(core.RoleAssistant, 'b', 40000)}
	if cut := splitIndex(msgs, 100); cut != 1 {
		t.Fatalf("cut %d, want 1 (the newest message stays verbatim)", cut)
	}
}

// windowTokens is the fold trigger's reading, so it must measure what the
// request will actually carry: only the newest four tool results travel whole,
// older ones are clipped to toolKeepBytes. Raw output counting made a session
// that read ten 50 KiB files look twice as full as its next request really was.
func TestWindowTokensCountsClippedToolOutput(t *testing.T) {
	msgs := []*core.Message{textMsg(core.RoleUser, 'u', 400)}
	for i := 0; i < 10; i++ {
		msgs = append(msgs, &core.Message{Role: core.RoleAssistant, Parts: []*core.Part{{
			Type: core.PartTool,
			Tool: &core.ToolPart{Name: "read", CallID: "c", Output: strings.Repeat("x", 50<<10)},
		}}})
	}
	raw := 0
	for _, m := range msgs {
		raw += messageTokens(m) + 8
	}
	e := &Engine{}
	effective := e.windowTokens(msgs)
	if effective <= 0 || effective >= raw/2 {
		t.Fatalf("windowTokens = %d, want well below half the raw %d", effective, raw)
	}
}

// A mid-turn fold leaves a tail whose first message is not a user turn. Providers
// require the conversation to start with one, so the request builder anchors it.
func TestBuildRequestStartsWithUserAfterMidTurnFold(t *testing.T) {
	cfg := config.Default()
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{cfg: cfg, providers: reg}
	msgs := []*core.Message{
		textMsg(core.RoleUser, 'u', 400),
		{Role: core.RoleCompaction, SummaryOf: 1, Parts: []*core.Part{{Type: core.PartText, Text: "summary"}}},
		textMsg(core.RoleAssistant, 'a', 400),
		textMsg(core.RoleAssistant, 'b', 400),
	}
	req := e.buildRequest(config.Agent{}, "", "unknown/model", msgs, nil, 100000, 0, "")
	if len(req.Messages) == 0 || req.Messages[0].Role != "user" {
		roles := make([]string, 0, len(req.Messages))
		for _, m := range req.Messages {
			roles = append(roles, m.Role)
		}
		t.Fatalf("request starts %v, want a leading user anchor", roles)
	}
}

func TestSplitIndexZeroKeepSummarizesAll(t *testing.T) {
	msgs := turns(3)
	if cut := splitIndex(msgs, 0); cut != len(msgs) {
		t.Fatalf("cut %d, want %d", cut, len(msgs))
	}
}

func TestSplitIndexNeverCutsBeforeExistingCompaction(t *testing.T) {
	msgs := turns(2) // u a u a
	msgs = append(msgs, textMsg(core.RoleCompaction, 'c', 200))
	msgs = append(msgs, textMsg(core.RoleUser, 'a', 400), textMsg(core.RoleAssistant, 'b', 400))
	cut := splitIndex(msgs, 100000) // huge budget: walk stops at the compaction message
	if cut != 5 {
		t.Fatalf("cut %d, want 5 (index after compaction message at 4)", cut)
	}
	if cut <= 4 {
		t.Fatal("compaction message would linger in the raw zone")
	}
}

func TestConvertMessagesResumesRawHistoryAtSummaryOf(t *testing.T) {
	// [u1 a1 u2 a2 C(SummaryOf=2) u3] -> raw zone = msgs[2:] minus C
	msgs := []*core.Message{
		textMsg(core.RoleUser, 'x', 8), textMsg(core.RoleAssistant, 'y', 8),
		textMsg(core.RoleUser, 'a', 8), textMsg(core.RoleAssistant, 'b', 8),
		{Role: core.RoleCompaction, SummaryOf: 2, Parts: []*core.Part{{Type: core.PartText, Text: "summary"}}},
		textMsg(core.RoleUser, 'c', 8),
	}
	out := convertMessages(msgs)
	if len(out) != 3 {
		t.Fatalf("converted %d messages, want 3 (u2 a2 u3)", len(out))
	}
	if out[0].Role != "user" || out[1].Role != "assistant" || out[2].Role != "user" {
		t.Fatalf("unexpected roles %v", []string{out[0].Role, out[1].Role, out[2].Role})
	}
}

func TestConvertMessagesLegacySummaryCoversEverything(t *testing.T) {
	// legacy compaction: SummaryOf == its own index (all predecessors summarized)
	msgs := []*core.Message{
		textMsg(core.RoleUser, 'x', 8), textMsg(core.RoleAssistant, 'y', 8),
		{Role: core.RoleCompaction, SummaryOf: 2, Parts: []*core.Part{{Type: core.PartText, Text: "summary"}}},
		textMsg(core.RoleUser, 'c', 8),
	}
	out := convertMessages(msgs)
	if len(out) != 1 || out[0].Role != "user" {
		t.Fatalf("converted %v, want single trailing user message", out)
	}
}
