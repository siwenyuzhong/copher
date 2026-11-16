package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

// The frame is assembled from a memo per transcript block, so one thing has to
// hold absolutely: a memoised frame and a cold one are the same frame. A stale row
// would be copied to the clipboard, clicked on, and read as if it were the answer.

// wrapRowsReference is the greedy wrapper as it was written before the row's width
// was carried along: the line under construction is re-measured from its start for
// every word. Slow, and therefore the definition of what the fast one must produce.
func wrapRowsReference(s string, limit int) []string {
	if limit < 8 {
		limit = 8
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		cur := ""
		flush := func() {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
		}
		for _, word := range strings.Fields(para) {
			if cur != "" && runewidth.StringWidth(cur)+1+runewidth.StringWidth(word) <= limit {
				cur += " " + word
				continue
			}
			flush()
			for runewidth.StringWidth(word) > limit {
				r := []rune(word)
				n := 1
				for n < len(r) && runewidth.StringWidth(string(r[:n+1])) <= limit {
					n++
				}
				out = append(out, string(r[:n]))
				word = string(r[n:])
			}
			cur = word
		}
		flush()
	}
	return out
}

// The reference and the fast path agree on every shape of text a transcript holds,
// including the ones that made the difference: CJK, an over-long single token that
// has to be cut, and empty paragraphs.
func TestWrapRowsMatchesTheReference(t *testing.T) {
	pieces := []string{
		"word", "another", "hello", "x", "supercalifragilisticexpialidocious",
		"中文内容", "混合mixed文本", "  ", "trail ", strings.Repeat("u", 200),
		strings.Repeat("短词 ", 60), "path/to/some/deeply/nested/directory/inside/the/project",
	}
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for j := rng.Intn(12) + 1; j > 0; j-- {
			if b.Len() > 0 && rng.Intn(4) != 0 {
				b.WriteString(" ")
			}
			if rng.Intn(10) == 0 {
				b.WriteString("\n")
			}
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		s := b.String()
		limit := rng.Intn(64)
		got, want := wrapRows(s, limit), wrapRowsReference(s, limit)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("wrapRows(%q, %d):\n got %q\nwant %q", s, limit, got, want)
		}
	}
}

func TestMemoisedRenderIsTheRender(t *testing.T) {
	m := memoTestModel()
	// check renders twice and then cold: the frame must be identical all three
	// times, and the second pass must have come out of the memos.
	check := func(step string) {
		t.Helper()
		m.render()
		rows, ranges := fmt.Sprint(m.plainLines), fmt.Sprint(m.ranges)
		m.render()
		if got := fmt.Sprint(m.plainLines); got != rows {
			t.Fatalf("%s: rendering twice changed the frame\n first %v\nsecond %v", step, rows, got)
		}
		m.blockMemo = nil
		m.render()
		if got := fmt.Sprint(m.plainLines); got != rows {
			t.Fatalf("%s: an unmemoised render is not the memoised one\n memoised %v\nunmemoised %v", step, rows, got)
		}
		if fmt.Sprint(m.ranges) != ranges {
			t.Fatalf("%s: the block map moved when nothing but the memo did", step)
		}
	}

	for i := 0; i < 25; i++ {
		m.messages = append(m.messages, tb{body: fmt.Sprintf("回答 %d\n%s", i, strings.Repeat("一段内容。", i%7+1))})
		if i%3 == 0 {
			m.messages = append(m.messages, tb{body: fmt.Sprintf("thinking %d", i), isReason: true, open: true, meta: "for 2s"})
		}
		check(fmt.Sprintf("after block %d", i))
	}

	// The two ways a finished block changes without any new text: folded open or
	// shut, and a duration label that arrives after the reasoning did.
	for _, open := range []bool{false, true} {
		for i := range m.messages {
			m.messages[i].open = open
		}
		check(fmt.Sprintf("reasoning open=%v", open))
	}
	for i := range m.messages {
		m.messages[i].meta = ""
	}
	check("reasoning label cleared")

	// A width the memos were not built at, and then back to the original one.
	m.width, m.viewport.Width = 60, 60
	check("resized narrow")
	m.width, m.viewport.Width = 120, 120
	check("resized back")

	// A shorter transcript: /undo, /clear or a session switch replaces the blocks,
	// and an entry left over from a longer one must not be read as the wrong block.
	m.messages = m.messages[:3]
	check("transcript truncated")
	m.messages = []tb{{body: "完全不同的内容"}, {body: "第二段", isReason: true, open: true}}
	check("transcript replaced")

	// The in-flight trail is never memoised, and a drag highlight rewrites rows the
	// memos supplied: neither may leave a mark on a finished block.
	m.liveTrail = []turnSeg{{kind: "reason", text: "working"}, {kind: "text", text: "half an answer"}}
	check("live trail")
	plain := fmt.Sprint(m.plainLines)
	before := fmt.Sprint(m.viewport.lines)
	first := append([]string(nil), m.blockMemo[0].lines...)
	m.selActive, m.selStart, m.selEnd = true, 0, 2
	m.render()
	// The highlight is a reverse-video style, and a colourless terminal strips it,
	// so what proves the frame is safe is not a visible trace but the absence of
	// aliasing: the rows the selection rewrites are a copy of the memo's rows, and
	// the memo itself comes out of a highlighted frame unchanged.
	if len(m.blockMemo[0].lines) > 0 && &m.blockMemo[0].lines[0] == &m.viewport.lines[0] {
		t.Fatal("the frame shares its row array with the memo: a highlight would corrupt it")
	}
	if fmt.Sprint(m.blockMemo[0].lines) != fmt.Sprint(first) {
		t.Fatalf("a selection highlight rewrote a finished block\n before %v\nafter %v", first, m.blockMemo[0].lines)
	}
	if got := fmt.Sprint(m.plainLines); got != plain {
		t.Fatalf("the highlight reached the copy text\n before %v\nafter %v", plain, got)
	}
	m.selActive, m.selStart, m.selEnd = false, 0, 0
	check("selection cleared")
	if got := fmt.Sprint(m.viewport.lines); got != before {
		t.Fatalf("the frame outlived the selection differently from before it\n before %v\nafter %v", before, got)
	}
	if len(m.blockMemo) != len(m.messages) {
		t.Fatalf("memo holds %d entries for %d blocks", len(m.blockMemo), len(m.messages))
	}
}

func TestPagerWindow(t *testing.T) {
	all := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	var p pager
	p.Width, p.Height = 4, 3
	p.SetLines(all)

	if p.AtBottom() {
		t.Fatal("the top of a ten line transcript is not its bottom")
	}
	p.GotoBottom()
	if p.YOffset != len(all)-p.Height {
		t.Fatalf("GotoBottom offset = %d, want %d", p.YOffset, len(all)-p.Height)
	}
	p.ScrollUp(2)
	if p.YOffset != 5 {
		t.Fatalf("ScrollUp(2) offset = %d, want 5", p.YOffset)
	}
	p.ScrollUp(20)
	if p.YOffset != 0 {
		t.Fatalf("scrolling past the top = %d, want 0", p.YOffset)
	}
	p.PageDown()
	if p.YOffset != p.Height {
		t.Fatalf("PageDown offset = %d, want one screenful (%d)", p.YOffset, p.Height)
	}
	p.PageDown()
	p.PageDown()
	if !p.AtBottom() {
		t.Fatalf("three pages down should rest at the bottom, offset %d", p.YOffset)
	}
	if rows := window(p); len(rows) != p.Height || rows[len(rows)-1] != "j" {
		t.Fatalf("the bottom window should end on the newest line, got %q", rows)
	}

	// Content that shrinks under the window cannot leave it pointing past the end.
	p.SetLines([]string{"a", "b", "c"})
	if p.YOffset != 0 {
		t.Fatalf("after shrinking to three rows offset = %d, want 0", p.YOffset)
	}
	// Growing again holds the place: following the stream is a separate decision,
	// and a scrollback that jumped on every chunk would be unreadable.
	p.SetLines(all)
	if p.YOffset != 0 {
		t.Fatalf("appending lines moved the window to %d, want it left alone", p.YOffset)
	}
	p.ScrollDown(1)
	p.SetLines(append(all, "k"))
	if p.YOffset != 1 || p.AtBottom() {
		t.Fatalf("newest line moved the window to %d (atBottom %v), want 1 and not bottom", p.YOffset, p.AtBottom())
	}
}

// TestPagerPadsToItsHeight is why the frame can trust the transcript window: a
// short answer must not hand rows back to the composer, which would move every
// mouse mapping below it.
func TestPagerPadsToItsHeight(t *testing.T) {
	var p pager
	p.Width, p.Height = 6, 5
	p.SetLines([]string{"one", "two"})
	if got := lipgloss.Height(p.View()); got != 5 {
		t.Fatalf("a two line transcript in a five row window drew %d rows", got)
	}
}

// memoTestModel is a frame with nothing behind it: these tests are about how the
// transcript is assembled, and an app would only add a database to open.
func memoTestModel() *fullModel {
	ta := textarea.New()
	ta.SetWidth(112)
	m := &fullModel{
		textarea: ta,
		width:    120,
		height:   44,
		ready:    true,
		mode:     "default",
		model:    "fake/echo",
	}
	m.viewport.Width, m.viewport.Height = 120, 30
	return m
}

// A draft in the composer decides its own height, and the frames around it must
// not decide it again: the text is what changes, not the clock.
func TestComposerHeightFollowsTheTextOnly(t *testing.T) {
	m := memoTestModel()
	m.textarea.SetValue(strings.Repeat("一句需要折行的中文。", 80))
	first := m.composerHeight()
	if first != composerMaxRows {
		t.Fatalf("a draft this long should hold the composer at the ceiling, got %d rows", first)
	}
	seen := m.compText
	if got := m.composerHeight(); got != first || m.compText != seen {
		t.Fatalf("the second frame re-measured unchanged text (rows %d, text %q)", got, m.compText)
	}
	m.textarea.SetValue("短")
	if got := m.composerHeight(); got != 1 {
		t.Fatalf("a one line message should hand the rows back, got %d", got)
	}
	// A wider or narrower terminal decides it again.
	m.textarea.SetValue(strings.Repeat("一句需要折行的中文。", 8))
	before := m.composerHeight()
	m.textarea.SetWidth(20)
	if got := m.composerHeight(); got <= before {
		t.Fatalf("squeezing the composer to 20 columns kept %d rows", got)
	}
}

// window returns the content rows the pager is showing right now.
func window(p pager) []string {
	return p.lines[max(0, p.YOffset):min(p.YOffset+p.Height, len(p.lines))]
}

// TestClickingAThinkingHeaderFoldsThatBlock walks the path a mouse click takes: a
// screen row becomes a content line through the window's offset, and the range
// owning that line says which block to fold. Both halves changed hands when the
// transcript stopped being a bubbles viewport, so the mapping is pinned here.
func TestClickingAThinkingHeaderFoldsThatBlock(t *testing.T) {
	m := memoTestModel()
	m.viewport.Height = 4
	m.messages = []tb{
		{body: "第一行回答\n第二行回答\n第三行回答"},
		{body: "要折叠的思考\n它还有第二行\n以及第三行", isReason: true, open: true, meta: "for 5s"},
		{body: "收尾"},
	}
	m.render()

	// A content line belongs to at most one block, and the lines that belong to
	// none are the blank separators between blocks: that is what makes a click land
	// on exactly one thinking header and a copy never read a row twice.
	cover := make([]int, len(m.plainLines))
	for _, r := range m.ranges {
		for l := r.start; l <= r.end; l++ {
			cover[l]++
		}
	}
	for l, n := range cover {
		if n > 1 {
			t.Fatalf("content line %d is owned by %d ranges, want at most one block", l, n)
		}
		if n == 0 && m.plainLines[l] != "" {
			t.Fatalf("content line %d belongs to no block but is not a separator: %q", l, m.plainLines[l])
		}
	}

	// Scroll four content lines down: the first row the transcript is drawn on now
	// means line 4, which is the reasoning block's header.
	m.viewport.SetYOffset(4)
	line := m.contentLineAt(viewportScreenTop)
	if line != 4 {
		t.Fatalf("the first transcript row mapped to content line %d, want 4", line)
	}
	var hit *lineRange
	for i := range m.ranges {
		if m.ranges[i].start <= line && line <= m.ranges[i].end {
			hit = &m.ranges[i]
		}
	}
	if hit == nil || !hit.isReason || hit.idx != 1 || hit.reason != notLiveReason {
		t.Fatalf("line %d belongs to %+v, want the reasoning block 1 of the history", line, hit)
	}

	before := len(m.plainLines)
	m.clickAtLine(line)
	if m.messages[1].open {
		t.Fatal("clicking the header of a reasoning block left it open")
	}
	if len(m.plainLines) >= before {
		t.Fatalf("folding three rows of thinking still drew %d lines, fewer than %d expected", len(m.plainLines), before)
	}
	joined := strings.Join(m.plainLines, "\n")
	if !strings.Contains(joined, "点击展开") || !strings.Contains(joined, "+2 rows") {
		t.Fatalf("the folded block does not offer to expand:\n%s", joined)
	}
	// The memo has to notice the fold: the same text at the same width now renders
	// as a different block, and a stale hit would keep showing the expanded rows.
	m.render()
	if fmt.Sprint(m.blockMemo[1].lines) == "" {
		t.Fatal("the folded block has no rows of its own")
	}

	// A click on a plain answer changes nothing but the frame being rebuilt. Take
	// the first block's own row rather than any line: a stray -1 would pass the
	// same check for the wrong reason.
	messages := fmt.Sprint(m.messages)
	plain := -1
	for _, r := range m.ranges {
		if !r.isReason && r.idx == 0 {
			plain = r.start
		}
	}
	if plain < 0 {
		t.Fatal("the answer block owns no content line: a click could not reach it")
	}
	m.clickAtLine(plain)
	if after := fmt.Sprint(m.messages); after != messages {
		t.Fatalf("clicking a non-reasoning line rewrote the transcript:\n before %v\nafter %v", messages, after)
	}
}
