package session

import (
	"fmt"
	"strings"
	"testing"

	"copher/internal/core"
)

// Measures finding #2/#4 in docs/2026-12-17-optimization-review.md:
// Actor.Messages() deep-clones the whole transcript even when the caller only
// wants a count or the last N messages (/messages?limit=N).

func benchMessages(n int) []*core.Message {
	blob := strings.Repeat("tool output line with code and 中文\n", 40)
	out := make([]*core.Message, 0, n*2)
	for i := 0; i < n; i++ {
		out = append(out, &core.Message{
			ID: fmt.Sprintf("u%d", i), Role: core.RoleUser,
			Parts: []*core.Part{{ID: "p", Type: core.PartText, Text: fmt.Sprintf("step %d", i)}},
		})
		out = append(out, &core.Message{
			ID: fmt.Sprintf("a%d", i), Role: core.RoleAssistant,
			Parts: []*core.Part{
				{ID: "p1", Type: core.PartText, Text: "answer"},
				{ID: "p2", Type: core.PartTool, Tool: &core.ToolPart{
					Name: "glob", CallID: fmt.Sprintf("c%d", i), Output: blob,
				}},
			},
		})
	}
	return out
}

func BenchmarkActorMessagesClone(b *testing.B) {
	for _, n := range []int{10, 100, 500} {
		src := benchMessages(n)
		a := &Actor{messages: src}
		b.Run(fmt.Sprintf("msgs=%d", len(src)), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = a.Messages()
			}
		})
	}
}

// The optimized /messages?limit=N path clones only the last N messages.
func BenchmarkActorMessagesPage(b *testing.B) {
	const limit = 50
	for _, n := range []int{10, 100, 500} {
		src := benchMessages(n)
		a := &Actor{messages: src}
		b.Run(fmt.Sprintf("msgs=%d", len(src)), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _ = a.MessagesPage(limit, "")
			}
		})
	}
}
