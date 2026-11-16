package agent

import (
	"strings"
	"testing"

	"copher/internal/core"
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
