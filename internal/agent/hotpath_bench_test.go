package agent

import (
	"fmt"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
)

// These benchmarks measure the P2/P3 findings in
// docs/2026-12-17-optimization-review.md with real code paths, not estimates.
// Build a transcript that mimics a long coding session: many tool calls whose
// outputs carry a few KB each.

func benchTranscript(n int) []*core.Message {
	msgs := make([]*core.Message, 0, n*2)
	blob := strings.Repeat("line of tool output with some code and 中文字符 mixed in\n", 40) // ~2KB
	for i := 0; i < n; i++ {
		msgs = append(msgs, &core.Message{
			ID: fmt.Sprintf("u%d", i), Role: core.RoleUser,
			Parts: []*core.Part{{ID: "p", Type: core.PartText, Text: fmt.Sprintf("do step %d", i)}},
		})
		msgs = append(msgs, &core.Message{
			ID: fmt.Sprintf("a%d", i), Role: core.RoleAssistant,
			Parts: []*core.Part{
				{ID: "p1", Type: core.PartText, Text: "thinking about the next action"},
				{ID: "p2", Type: core.PartTool, Tool: &core.ToolPart{
					Name: "glob", CallID: fmt.Sprintf("c%d", i), Output: blob,
				}},
			},
		})
	}
	return msgs
}

func BenchmarkWindowTokens(b *testing.B) {
	cfg := config.Default()
	e := New(cfg, nil, nil, nil, nil)
	for _, n := range []int{10, 100, 500} {
		msgs := benchTranscript(n)
		b.Run(fmt.Sprintf("msgs=%d", len(msgs)), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = e.windowTokens(msgs)
			}
		})
	}
}

func BenchmarkConvertMessages(b *testing.B) {
	for _, n := range []int{10, 100, 500} {
		msgs := benchTranscript(n)
		b.Run(fmt.Sprintf("msgs=%d", len(msgs)), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = convertMessages(msgs)
			}
		})
	}
}

func BenchmarkEstimateTokens(b *testing.B) {
	blob := strings.Repeat("line of tool output with some code and 中文字符 mixed in\n", 40)
	b.Run("2KB-mixed", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = provider.EstimateTokens(blob)
		}
	})
}
