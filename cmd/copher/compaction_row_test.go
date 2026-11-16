package main

import (
	"strings"
	"testing"

	"copher/internal/core"

	"github.com/charmbracelet/x/ansi"
)

// A compaction folds the older part of a conversation into one summary message.
// It deletes nothing, but until this row existed the transcript rendered that
// message as zero blocks: a reader scrolling back met a wall of recent turns
// with no trace of what came before, which is precisely how a deletion looks.

func compactionMsg(text string) *core.Message {
	return &core.Message{
		ID: "msg_c", Role: core.RoleCompaction, Agent: "compaction", SummaryOf: 37,
		Parts: []*core.Part{{ID: "p", Type: core.PartText, Text: text, State: core.StateDone}},
	}
}

func TestFoldedHistoryLeavesARowBehind(t *testing.T) {
	blocks := blocksFromMessage(compactionMsg("目标是把分页修好。已改 3 个文件。"), false, 0, 100, 0)
	if len(blocks) != 1 {
		t.Fatalf("a compaction renders %d blocks, want the one row that says it happened", len(blocks))
	}
	b := blocks[0]
	if !b.isReason || b.open {
		t.Fatalf("the summary is collapsible but starts open: reason=%v open=%v", b.isReason, b.open)
	}
	head := ansi.Strip(b.head)
	if !strings.Contains(head, "已压缩") || !strings.Contains(head, "37") {
		t.Fatalf("the row says %q, want the count of what was folded away", head)
	}
	if !strings.Contains(ansi.Strip(b.body), "把分页修好") {
		t.Fatalf("the summary body is not what the reader can open: %q", b.body)
	}
}

// The marker is the part that answers "did it eat my history". A summary that
// never arrived must not take it with it.
func TestAnEmptySummaryStillMarksTheFold(t *testing.T) {
	blocks := blocksFromMessage(compactionMsg("   "), false, 0, 100, 0)
	if len(blocks) != 1 {
		t.Fatalf("an empty summary renders %d blocks, want the marker alone", len(blocks))
	}
	if got := ansi.Strip(blocks[0].body); !strings.Contains(got, "37") {
		t.Fatalf("marker reads %q, want it to still count the folded messages", got)
	}
}

// Collapsed, the row must not swallow the screen; open, it must hand over the
// whole summary. This is the same arithmetic a thought block uses, which is why
// the compaction reuses it — one more collapse rule would be one more to keep
// in step with ⌃O and with the click.
func TestFoldedHistoryCollapsesLikeAThought(t *testing.T) {
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, "结论行")
	}
	msg := compactionMsg(strings.Join(lines, "\n"))
	blocks := blocksFromMessage(msg, false, 0, 100, 0)
	m := &fullModel{width: 100}
	if closed := m.thinkingBlock(blocks[0], 100); strings.Contains(closed, "结论行\n结论行\n结论行\n结论行\n结论行") {
		t.Fatalf("a closed summary fills the screen:\n%s", ansi.Strip(closed))
	} else if !strings.Contains(ansi.Strip(closed), "点击展开") {
		t.Fatalf("a closed summary does not offer to open: %q", ansi.Strip(closed))
	}
	blocks[0].open = true
	opened := ansi.Strip(m.thinkingBlock(blocks[0], 100))
	if n := strings.Count(opened, "结论行"); n < 40 {
		t.Fatalf("an opened summary shows %d of its 40 rows", n)
	}
	if !strings.Contains(opened, "已压缩 37") {
		t.Fatalf("an opened summary lost its header: %q", opened)
	}
}

// A label that is not a thought must not be drawn as one: the reader is being
// told what happened to the history, not that the model spent tokens thinking.
func TestFoldedHistoryIsNotLabelledAThought(t *testing.T) {
	m := &fullModel{width: 100}
	blocks := blocksFromMessage(compactionMsg("摘要"), false, 0, 100, 0)
	if got := ansi.Strip(m.thinkingBlock(blocks[0], 100)); strings.Contains(got, "Thought") {
		t.Fatalf("a compaction summary is filed under a thought: %q", got)
	}
	// And the ordinary block still is.
	plain := tb{body: "推理内容", isReason: true, open: true}
	if got := ansi.Strip(m.thinkingBlock(plain, 100)); !strings.Contains(got, "✻ Thought") {
		t.Fatalf("reasoning lost its label: %q", got)
	}
}
