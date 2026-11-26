package main

import (
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// verticals lists the display-column positions of every │ in a rendered row,
// so two rows can be compared for the alignment the frame promises. Columns
// are cells, not rune indices: a CJK header and an ASCII body cell reach the
// same vertical with different numbers of runes.
func verticals(s string) []int {
	var at []int
	col := 0
	for _, r := range s {
		if r == '│' {
			at = append(at, col)
		}
		col += lipgloss.Width(string(r))
	}
	return at
}

// The conclusion table is a full frame, and every row in it — borders, header
// and body — spans the same number of cells with the verticals in the same
// columns. CJK double-width cells beside ASCII ones are exactly where the old
// sparse strokes drifted apart. A body cell too long for its column is folded
// over further rows, so the frame is taller than one row per record while
// every column stays where it was.
func TestMDTableFrameAlignsEveryRow(t *testing.T) {
	src := []string{
		"| 命令 | 结果 |",
		"|---|---|",
		"| ls cmd/copher/zz_repro_test.go | No such file or directory |",
		"| go build ./... | 构建通过，无报错 |",
		"| 测试 | 18/18 断言通过 |",
	}
	rows, next := renderMDTable(src, 0, 60)
	if next != len(src) {
		t.Fatalf("the table stopped at line %d, want %d", next, len(src))
	}
	// Three records, three border rows, and as many extra rows as the folded
	// cells need — the count is the fold's, so it is checked by content below.
	if len(rows) < 7 {
		t.Fatalf("the frame has %d rows, want at least 7:\n%s", len(rows), strings.Join(rows, "\n"))
	}
	want := -1
	var plain []string
	for _, r := range rows {
		if w := lipgloss.Width(r); w > 60 {
			t.Fatalf("a table row is %d cells wide in a 60-cell terminal: %q", w, ansi.Strip(r))
		} else if want == -1 {
			want = w
		} else if w != want {
			t.Fatalf("the frame drifted: one row is %d cells, another %d:\n%s", want, w, ansi.Strip(strings.Join(rows, "\n")))
		}
		plain = append(plain, ansi.Strip(r))
	}
	if !strings.HasPrefix(plain[0], "  ╭") || !strings.HasSuffix(plain[0], "╮") {
		t.Fatalf("the top border is not a rounded corner: %q", plain[0])
	}
	if !strings.HasPrefix(plain[len(plain)-1], "  ╰") || !strings.HasSuffix(plain[len(plain)-1], "╯") {
		t.Fatalf("the bottom border is not a rounded corner: %q", plain[len(plain)-1])
	}
	if !strings.Contains(plain[2], "┼") || !strings.Contains(plain[0], "┬") || !strings.Contains(plain[len(plain)-1], "┴") {
		t.Fatalf("the frame lost its junctions:\n%s", strings.Join(plain, "\n"))
	}
	// The header's verticals stand in the same columns as every body row's.
	hdr := verticals(plain[1])
	for _, r := range plain[3 : len(plain)-1] {
		got := verticals(r)
		if len(got) != len(hdr) {
			t.Fatalf("a body row has %d verticals, the header %d: %q", len(got), len(hdr), r)
		}
		for j := range got {
			if got[j] != hdr[j] {
				t.Fatalf("the verticals drifted out of column: header %v, row %v (%q)", hdr, got, r)
			}
		}
	}
	// And nothing was thrown away to keep the frame tidy.
	if flat := strings.NewReplacer("│", "", "─", "", " ", "", "\n", "").Replace(strings.Join(plain, "")); !strings.Contains(flat, "zz_repro_test.go") {
		t.Fatalf("the fold lost the tail of a long cell:\n%s", strings.Join(plain, "\n"))
	}
}

// A table whose cells are wider than the terminal shrinks its columns and folds
// what a column cannot show onto further rows of the same column — never cuts it
// with an ellipsis. These are the tables an answer ends on, so the tail of a
// cell is the part of the answer that was asked for. The frame still comes out
// even, and every character of the source is still on screen.
func TestMDTableFoldsOverlongCells(t *testing.T) {
	src := []string{
		"| 文件 | 改动说明 |",
		"|---|---|",
		"| main.js | 加了中英双语字典，并把切换逻辑挂在导航栏按钮上，选择会写入 localStorage 并记住 |",
	}
	rows, _ := renderMDTable(src, 0, 30)
	if len(rows) < 6 {
		t.Fatalf("the long cell was not folded over extra rows:\n%s", ansi.Strip(strings.Join(rows, "\n")))
	}
	joined := ansi.Strip(strings.Join(rows, "\n"))
	if strings.Contains(joined, "…") {
		t.Fatalf("a conclusion table cut content instead of folding it:\n%s", joined)
	}
	// Every rune of the source survives somewhere in the frame, which is the
	// whole point of folding rather than cutting.
	for _, want := range []string{"localStorage", "并记住", "导航栏按钮"} {
		if !strings.Contains(joined, want) && !foldedHolds(joined, want) {
			t.Fatalf("the fold lost %q:\n%s", want, joined)
		}
	}
	want := -1
	for _, r := range rows {
		if w := lipgloss.Width(r); w > 30 {
			t.Fatalf("a folded row is %d cells wide in a 30-cell terminal: %q", w, ansi.Strip(r))
		} else if want == -1 {
			want = w
		} else if w != want {
			t.Fatalf("the folded frame drifted: %d vs %d cells", want, w)
		}
	}
}

// foldedHolds reports whether a phrase survives a fold that may break it across
// rows: the frame pads and borders every row, so a phrase split by a fold is
// found by removing the frame's own characters.
func foldedHolds(frame, phrase string) bool {
	flat := strings.NewReplacer("│", "", "─", "", " ", "", "\n", "").Replace(frame)
	return strings.Contains(flat, phrase)
}

// The conclusion panel puts the wall time and step count flush with the box's
// right edge, frames the answer in a rounded box, and keeps every row inside
// the terminal's width.
func TestConclusionPanelFramesTheAnswer(t *testing.T) {
	src := "全部完成。\n\n| 命令 | 结果 |\n|---|---|\n| go build ./... | 通过 |"
	panel := conclusionPanel(src, 80, 2*time.Second, 3)
	plain := ansi.Strip(panel)
	for _, want := range []string{"结论", "用时 2s", "3 步操作", "╭", "╰"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("the panel lost %q:\n%s", want, plain)
		}
	}
	lines := strings.Split(plain, "\n")
	if !strings.HasSuffix(lines[0], "3 步操作") {
		t.Fatalf("the meta is not right-aligned over the box: %q", lines[0])
	}
	if w := lipgloss.Width(lines[0]); w != 79 {
		t.Fatalf("the header spans %d cells, want the box's outer width 79: %q", w, lines[0])
	}
	for _, l := range lines {
		if w := lipgloss.Width(l); w > 79 {
			t.Fatalf("a panel row is %d cells wide past the box's 79: %q", w, l)
		}
	}
}

// The frame wears the theme: the box takes the palette's info colour and the
// table's strokes its muted one, so a theme switch repaints the whole panel.
func TestConclusionPanelWearsTheTheme(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })
	m.setTheme("monokai")

	panel := conclusionPanel("| 命令 | 结果 |\n|---|---|\n| go build | 通过 |", 80, time.Second, 1)
	if !strings.Contains(panel, inkCode("#66D9EF")) {
		t.Fatalf("the panel's frame left the theme's info colour: %q", panel)
	}
	if !strings.Contains(panel, inkCode("#75715E")) {
		t.Fatalf("the table's frame left the theme's muted colour: %q", panel)
	}
}

// A finished session re-rendered from storage frames its conclusion the same
// way the live trail does: the whole answer — prose, table and the closing
// words a --- divider used to slice off — lands in one card, and the divider
// is contained inside the frame instead of spanning the terminal outside it.
func TestPersistedConclusionIsOneCard(t *testing.T) {
	answer := "验证已经运行完毕。\n\n| 命令 | 结果 |\n|---|---|\n| go build ./... | BUILD_OK |\n\n---\n\n下面是原本要给你的回答：已经按要求终止。"
	msg := &core.Message{
		Role: core.RoleAssistant,
		Parts: []*core.Part{
			{Type: core.PartTool, Tool: &core.ToolPart{Name: "bash", State: core.StateDone}},
			{Type: core.PartText, Text: answer},
		},
	}
	blocks := blocksFromMessage(msg, false, 2*time.Second, 80, 1)
	card := ""
	for _, b := range blocks {
		if strings.Contains(ansi.Strip(b.body), "结论") {
			card = ansi.Strip(b.body)
		}
	}
	if card == "" {
		t.Fatal("the finished tool-using answer was not framed as a conclusion card")
	}
	for _, want := range []string{"验证已经运行完毕", "命令", "BUILD_OK", "下面是原本要给你的回答", "╭", "╰"} {
		if !strings.Contains(card, want) {
			t.Fatalf("the conclusion card lost %q:\n%s", want, card)
		}
	}
	lines := strings.Split(card, "\n")
	top, bot := -1, -1
	for i, l := range lines {
		if strings.Contains(l, "╭") {
			top = i
		}
		if strings.Contains(l, "╰") {
			bot = i
		}
		if w := lipgloss.Width(l); w > 79 {
			t.Fatalf("a card row escaped the box at %d cells: %q", w, l)
		}
	}
	inside := false
	for i, l := range lines {
		// Every content row wears the box's own │ at its edges; look past them
		// at the inner run. A thematic break is pure ─, where a table border
		// carries a junction (┬ ┼ ┴ ├ ┤) the break never has.
		inner := strings.Trim(l, " │")
		if i > top && i < bot && strings.Count(inner, "─") >= 8 && !strings.ContainsAny(inner, "┬┼┴├┤╭╮╰╯") {
			inside = true
		}
	}
	if !inside {
		t.Fatalf("the thematic break is not contained inside the card:\n%s", card)
	}
}

// A turn that never ran a tool is plain conversation, not a conclusion: it
// keeps the soft reply head and is not boxed.
func TestPureChatReplyIsNotFramed(t *testing.T) {
	msg := &core.Message{
		Role:  core.RoleAssistant,
		Parts: []*core.Part{{Type: core.PartText, Text: "你好，很高兴见到你。"}},
	}
	for _, b := range blocksFromMessage(msg, false, 0, 80, 0) {
		if strings.Contains(ansi.Strip(b.body), "结论") {
			t.Fatalf("a tool-less chat reply was framed as a conclusion: %q", b.body)
		}
	}
}

// A persisted turn is one message per model call: the tools ride the earlier
// calls and the final conclusion is text only. turnConclusions has to gather the
// steps from the whole turn and mark that last message, or the historical view
// would never frame the answer the live trail framed.
func TestTurnConclusionsMarksTheTextOnlyFinalAnswer(t *testing.T) {
	t0 := time.Now()
	text := func(id, s string) *core.Part {
		return &core.Part{ID: "p_" + id, Type: core.PartText, Text: s}
	}
	tool := func(id string) *core.Part {
		return &core.Part{ID: "p_" + id, Type: core.PartTool, Tool: &core.ToolPart{Name: "bash", State: core.StateDone}}
	}
	msgs := []*core.Message{
		{ID: "u1", Role: core.RoleUser, CreatedAt: t0, Parts: []*core.Part{text("u1", "跑一下测试")}},
		{ID: "a1", Role: core.RoleAssistant, CreatedAt: t0.Add(time.Second), CompletedAt: t0.Add(2 * time.Second),
			Parts: []*core.Part{text("a1", "我先构建。"), tool("a1t")}},
		{ID: "a2", Role: core.RoleAssistant, CreatedAt: t0.Add(3 * time.Second), CompletedAt: t0.Add(9 * time.Second),
			Parts: []*core.Part{text("a2", "全部完成。\n\n| 命令 | 结果 |\n|---|---|\n| go build | BUILD_OK |")}},
	}
	concl := turnConclusions(msgs, turnDurations(msgs))
	if _, ok := concl["a1"]; ok {
		t.Fatal("a mid-turn call was marked as a conclusion")
	}
	c, ok := concl["a2"]
	if !ok {
		t.Fatal("the text-only final answer was not marked as the turn's conclusion")
	}
	if c.tools != 1 {
		t.Fatalf("the conclusion carries %d steps, want the turn's 1", c.tools)
	}
	if c.dur != 9*time.Second {
		t.Fatalf("the conclusion carries %v, want the turn's 9s", c.dur)
	}
	// The historical renderer frames that message into the card with the turn's
	// steps and time, even though the message itself carries no tool part.
	card := ""
	for _, b := range blocksFromMessage(msgs[2], false, c.dur, 80, c.tools) {
		if strings.Contains(ansi.Strip(b.body), "结论") {
			card = ansi.Strip(b.body)
		}
	}
	if card == "" {
		t.Fatal("the historical final answer was not framed as a conclusion card")
	}
	if !strings.Contains(card, "1 步操作") || !strings.Contains(card, "BUILD_OK") {
		t.Fatalf("the card lost the turn's steps or its table:\n%s", card)
	}
}

// inkActiveBefore reports whether the page ink is the foreground in force at
// the moment text is drawn: of the last full reset and the last ink escape in
// the bytes ahead of text, the ink must come later. A row merely containing the
// ink somewhere is not enough — wrapStyle paints it at every line's start, but
// an inner reset (the box border, a coloured span) drops it before the bold run
// that follows, which is exactly how the content went black on a dark canvas.
func inkActiveBefore(row, text, code string) bool {
	idx := strings.Index(row, text)
	if idx < 0 {
		return false
	}
	prefix := row[:idx]
	return strings.LastIndex(prefix, "\x1b["+code+"m") > strings.LastIndex(prefix, "\x1b[0m")
}

// A conclusion rendered under the light theme keeps bold spans with no colour
// of their own (light's accent is empty). Switching to a dark canvas re-wraps
// that stored body, and the bold runs — the table header, a **bold** cell —
// must take the page's light ink rather than fall through to the terminal's
// black, which is invisible on the dark page the switch just asked for.
func TestThemeSwitchReinksBoldConclusionContent(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })

	m.setTheme("light")
	m.messages = nil
	m.push(conclusionPanel("| 命令 | 结果 |\n|---|---|\n| go build | **通过** |", 100, time.Second, 1))

	m.setTheme("monokai")
	rows := strings.Split(m.viewport.View(), "\n")
	ink := inkCode("#F8F8F2")
	// Verdict words carry no colour of their own any more, so under the light
	// theme the bold cell was colourless too: after the switch both it and the
	// bold header re-ink to the new page rather than fall through to black.
	wantInk := map[string]string{"命令": ink, "通过": ink}
	for _, want := range []string{"命令", "通过"} {
		found := false
		for _, r := range rows {
			if !strings.Contains(r, want) {
				continue
			}
			found = true
			if !inkActiveBefore(r, want, wantInk[want]) {
				t.Fatalf("%q fell through to the terminal's ink after the switch: %q", want, r)
			}
		}
		if !found {
			t.Fatalf("%q is not on screen:\n%s", want, strings.Join(rows, "\n"))
		}
	}
}
