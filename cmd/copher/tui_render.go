package main

import (
	"copher/internal/core"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func blocksFromMessage(msg *core.Message, open bool, dur time.Duration, width int, tools int) []tb {
	if msg == nil {
		return nil
	}
	var out []tb
	switch msg.Role {
	case core.RoleUser:
		var txts []string
		var files []string
		for _, p := range msg.Parts {
			if p == nil {
				continue
			}
			if p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
				txts = append(txts, p.Text)
			}
			// A picture is a line saying it was there: the bytes themselves are no
			// more useful on screen than a path the reader cannot open.
			if p.Type == core.PartFile {
				files = append(files, "📎 "+firstNonEmptyStr(p.Text, filepath.Base(p.URL)))
			}
		}
		body := strings.Join(txts, "\n\n")
		if len(files) > 0 {
			if body != "" {
				body += "\n"
			}
			body += strings.Join(files, "\n")
		}
		if body != "" {
			out = append(out, tb{body: userStyle.Render("You ›") + " " + body})
		}
	case core.RoleAssistant:
		// A finished turn's answer is framed as one conclusion card, the same
		// deal the live trail makes (trailBlocks): the last text part of a
		// tool-using turn gets the panel, so the prose, its tables and any
		// divider inside read as a single whole rather than loose rows with a
		// full-width rule slicing them. tools comes from the whole turn (the
		// caller passes it only on the concluding message); the earlier text
		// parts keep the plain reply head.
		lastText := -1
		for i, p := range msg.Parts {
			if p != nil && p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
				lastText = i
			}
		}
		firstText := true
		for i, p := range msg.Parts {
			if p == nil {
				continue
			}
			switch p.Type {
			case core.PartReasoning:
				if strings.TrimSpace(p.Text) != "" {
					out = append(out, tb{body: p.Text, isReason: true, open: open})
				}
			case core.PartText:
				if strings.TrimSpace(p.Text) != "" {
					if tools > 0 && i == lastText {
						out = append(out, tb{body: conclusionPanel(p.Text, width, dur, tools)})
						firstText = false
						continue
					}
					head := "    "
					if firstText {
						head = replyHead(dur)
					}
					out = append(out, tb{body: head + renderMarkdown(p.Text, width)})
					firstText = false
				}
			case core.PartTool:
				if p.Tool != nil {
					out = append(out, tb{body: toolLine(p.Tool, "")})
				}
			}
		}
		if msg.Error != "" {
			out = append(out, tb{body: errStyle.Render("error: " + msg.Error)})
		}
	case core.RoleCompaction:
		// The fold has to be readable from the transcript, or scrolling back
		// through an old session looks like a deletion: this message is the only
		// place a person can see that everything above it was rolled up on purpose
		// rather than lost. It borrows the thinking block's collapsing — one row
		// until clicked — because a summary is the longest single body in a long
		// session and the reader is usually looking for something else.
		var txts []string
		for _, p := range msg.Parts {
			if p != nil && p.Type == core.PartText && strings.TrimSpace(p.Text) != "" {
				txts = append(txts, p.Text)
			}
		}
		body := strings.Join(txts, "\n\n")
		label := fmt.Sprintf("⚙ 已压缩 %d 条较早的消息", msg.SummaryOf)
		if body == "" {
			// A summary that never arrived is still a fact about the history, and
			// the marker is the part the reader needs.
			out = append(out, tb{body: dimStyle.Render(label)})
			return out
		}
		out = append(out, tb{body: body, isReason: true, head: label})
	}
	return out
}

// toolArgPreview picks the most identifying argument for a tool status line.
func toolArgPreview(t *core.ToolPart) string {
	input := t.Input
	if len(input) == 0 && t.RawInput != "" {
		var m map[string]any
		if json.Unmarshal([]byte(t.RawInput), &m) == nil {
			input = m
		}
	}
	for _, k := range []string{"path", "file_path", "file", "command", "cmd", "pattern", "query", "url"} {
		if v, ok := input[k].(string); ok && strings.TrimSpace(v) != "" {
			v = strings.TrimSpace(v)
			if r := []rune(v); len(r) > 60 {
				v = string(r[:60]) + "…"
			}
			return v
		}
	}
	return ""
}

// ---- markdown rendering ----

var (
	mdHeadRe = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	// Models that answer in Chinese often type the bullet itself (•, ·) instead
	// of the markdown dash, and the line then reads as a paragraph with no
	// hanging indent and no mark. Both spellings are the same list.
	mdTaskRe   = regexp.MustCompile(`^(\s*)[-*+•·‧◦‣]\s+\[([ xX])\]\s+(.*)$`)
	mdBulletRe = regexp.MustCompile(`^(\s*)[-*+•·‧◦‣]\s+(.*)$`)
	mdOrderRe  = regexp.MustCompile(`^(\s*)(\d{1,9})[.)]\s+(.*)$`)
	mdQuoteRe  = regexp.MustCompile(`^(\s*)>+\s?(.*)$`)
	// A fence is three or more backticks or tildes; what follows names the
	// language.
	mdFenceRe = regexp.MustCompile("^(\\s{0,3})(`{3,}|~{3,})(.*)$")
)

// renderMarkdown styles the model's markdown for the terminal instead of
// showing its syntax: heading markers become coloured headings, list dashes
// become bullets, fenced code is indented and emphasis is applied rather than
// printed as asterisks. width is the column budget the lines are drawn in;
// rules and tables are laid out against it so nothing a model writes —
// however wide its own idea of a table — overflows the terminal and wraps.
func renderMarkdown(src string, width int) string {
	if width < 20 {
		width = 20
	}
	lines := strings.Split(src, "\n")
	var out []string
	fence := "" // the fence character of an open code block
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		trimmed := strings.TrimRight(raw, " \t")

		if m := mdFenceRe.FindStringSubmatch(trimmed); m != nil {
			mark := m[2][:1]
			switch {
			case fence == "":
				fence = mark
				// The fences themselves vanish, but naming the language helps.
				if lang := strings.TrimSpace(m[3]); lang != "" {
					out = append(out, "  "+dimStyle.Render(lang))
				}
			case mark == fence:
				fence = ""
			default:
				out = append(out, "  "+mdCodeBlockStyle.Render(strings.TrimRight(raw, " ")))
			}
			continue
		}
		if fence != "" {
			out = append(out, "  "+mdCodeBlockStyle.Render(strings.TrimRight(raw, " ")))
			continue
		}
		if trimmed == "" {
			out = append(out, "")
			continue
		}
		if isMDTable(lines, i) {
			block, next := renderMDTable(lines, i, width)
			out = append(out, block...)
			i = next - 1
			continue
		}
		if m := mdHeadRe.FindStringSubmatch(trimmed); m != nil {
			out = append(out, mdMarkStyle.Render("▌ ")+mdHeadingStyle.Render(mdInline(m[2])))
			continue
		}
		if isMDRule(trimmed) {
			// A thematic break spans the width the reader has, not the 48 cells
			// one terminal happened to like.
			out = append(out, ruleStyle.Render(strings.Repeat("─", max(8, width-2))))
			continue
		}
		if m := mdQuoteRe.FindStringSubmatch(trimmed); m != nil {
			if body := strings.TrimSpace(m[2]); body != "" {
				out = append(out, mdMarkStyle.Render("│ ")+mdQuoteStyle.Render(mdInline(body)))
			}
			continue
		}
		if m := mdTaskRe.FindStringSubmatch(raw); m != nil {
			box := "☐"
			if strings.TrimSpace(m[2]) != "" {
				box = "☑"
			}
			out = append(out, mdIndent(m[1])+mdMarkStyle.Render(box+" ")+"  "+mdInline(m[3]))
			continue
		}
		if m := mdBulletRe.FindStringSubmatch(raw); m != nil {
			out = append(out, mdIndent(m[1])+mdMarkStyle.Render("•")+" "+mdInline(m[2]))
			continue
		}
		if m := mdOrderRe.FindStringSubmatch(raw); m != nil {
			out = append(out, mdIndent(m[1])+mdMarkStyle.Render(m[2]+".")+" "+mdInline(m[3]))
			continue
		}
		out = append(out, mdInline(trimmed))
	}
	return strings.Join(out, "\n")
}

// mdIndent turns the source indentation of a list item into display spaces.
func mdIndent(prefix string) string {
	n := 0
	for _, c := range prefix {
		if c == '\t' {
			n += 2
		} else {
			n++
		}
	}
	return strings.Repeat(" ", min(8, n))
}

// isMDRule reports whether a line is a thematic break (---, ***, ___).
func isMDRule(s string) bool {
	for _, r := range []rune{'-', '*', '_'} {
		if strings.Count(s, string(r)) < 3 {
			continue
		}
		only := true
		for _, c := range s {
			if c != r && c != ' ' && c != '\t' {
				only = false
				break
			}
		}
		if only {
			return true
		}
	}
	return false
}

// mdCell splits a pipe-table line into its cells.
func mdCell(line string) []string {
	s := strings.Trim(strings.TrimSpace(line), "|")
	var cells []string
	for _, c := range strings.Split(s, "|") {
		cells = append(cells, strings.TrimSpace(c))
	}
	return cells
}

// isMDTable reports whether line i starts a table, which markdown spells out
// with an all-dashes separator row.
func isMDTable(lines []string, i int) bool {
	if i+1 >= len(lines) {
		return false
	}
	head, sep := strings.TrimSpace(lines[i]), strings.TrimSpace(lines[i+1])
	if !strings.HasPrefix(head, "|") || !strings.HasPrefix(sep, "|") || !strings.Contains(sep, "-") {
		return false
	}
	for _, c := range sep {
		if c != '|' && c != '-' && c != ':' && c != ' ' && c != '\t' {
			return false
		}
	}
	return true
}

// renderMDTable lays out the table starting at line i and returns its rows plus
// the index of the first line after it. The table is a full rounded frame —
// top, header rule, sides and bottom — with every cell padded to its column's
// exact display width, so the verticals line up even when CJK double-width
// cells sit beside ASCII ones. When the content is wider than width allows,
// the columns shrink together and an overlong cell is folded over extra rows
// of the same column — never cut with an ellipsis. These are the tables the
// model ends an answer with, so the tail of a cell is the part of the answer
// that was asked for; a row that needs three lines costs three lines.
func renderMDTable(lines []string, i int, width int) ([]string, int) {
	head := mdCell(lines[i])
	widths := make([]int, len(head))
	for j, c := range head {
		widths[j] = lipgloss.Width(c)
	}
	var rows [][]string
	r := i + 2
	for ; r < len(lines); r++ {
		t := strings.TrimSpace(lines[r])
		if !strings.HasPrefix(t, "|") {
			break
		}
		cells := mdCell(t)
		for j, c := range cells {
			if j < len(widths) && lipgloss.Width(c) > widths[j] {
				widths[j] = lipgloss.Width(c)
			}
		}
		rows = append(rows, cells)
	}
	// Fit the columns into the line. Every row spends the same overhead: the
	// two-space indent, the two outer verticals with their inner spaces, and
	// the " │ " between cells — 3n+3 cells for n columns. The border rows spend
	// exactly the same (corners and junctions stand in for the verticals), so
	// frame and content always come out the same width. Shaving goes to the
	// widest column until the sum fits, floor of four cells apiece; a table
	// with more columns than that still has to fit, so a second pass takes the
	// floor down to one rather than let a row overrun the terminal. What a
	// column cannot show is folded under itself, so the shave is about the
	// shape of the table and never about what it says.
	n := len(widths)
	budget := max(4*n, width-(3*n+3))
	total := 0
	for _, w := range widths {
		total += w
	}
	for _, floor := range []int{4, 1} {
		for total > budget {
			bi := 0
			for j := range widths {
				if widths[j] > widths[bi] {
					bi = j
				}
			}
			if widths[bi] <= floor {
				break
			}
			widths[bi]--
			total--
		}
	}
	padTo := func(s string, w int) string {
		return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
	}
	cell := func(cells []string, j int) string {
		if j < len(cells) {
			return cells[j]
		}
		return ""
	}
	// wrapCell lays one cell out over as many rows as its column needs, each of
	// them padded to the column's exact display width. The fold happens after
	// the styling so it works on display cells rather than bytes, and
	// WordwrapWc keeps the SGR state intact across the break. A run with no
	// break in it at all — a path, a base64 blob, an unspaced CJK clause — is
	// then cut at the column edge and carried onto the next row: content is
	// never dropped, only moved, and a row that ran past the frame would
	// auto-wrap and tear the whole table.
	wrapCell := func(c string, render func(string) string, w int) []string {
		s := render(c)
		if lipgloss.Width(s) <= w {
			return []string{padTo(s, w)}
		}
		var rows []string
		for _, seg := range strings.Split(ansi.WordwrapWc(s, w, ""), "\n") {
			for lipgloss.Width(seg) > w {
				rows = append(rows, padTo(ansi.Truncate(seg, w, ""), w))
				seg = ansi.TruncateLeft(seg, w, "")
			}
			// A cut that lands exactly on the column edge leaves the cell's
			// trailing SGR reset behind, and a leftover with no cells to draw
			// is not a row of its own: it goes onto the row before it, or the
			// record would gain a blank line inside the frame.
			if len(rows) > 0 && lipgloss.Width(seg) == 0 {
				rows[len(rows)-1] += seg
				continue
			}
			rows = append(rows, padTo(seg, w))
		}
		return rows
	}
	hline := func(left, mid, right string) string {
		segs := make([]string, n)
		for j, w := range widths {
			segs[j] = strings.Repeat("─", w+2)
		}
		return ruleStyle.Render("  " + left + strings.Join(segs, mid) + right)
	}
	// row is one logical row of the table, which is one screen row when every
	// cell fits its column and several when one of them is folded. The folded
	// rows carry no separator between them: they belong to the same record, and
	// a rule through the middle would read as two rows of the table.
	row := func(cells []string, render func(string) string) []string {
		cols := make([][]string, n)
		height := 1
		for j := range cols {
			cols[j] = wrapCell(cell(cells, j), render, widths[j])
			if len(cols[j]) > height {
				height = len(cols[j])
			}
		}
		out := make([]string, 0, height)
		for k := 0; k < height; k++ {
			parts := make([]string, n)
			for j := range parts {
				if k < len(cols[j]) {
					parts[j] = cols[j][k]
				} else {
					parts[j] = strings.Repeat(" ", widths[j])
				}
			}
			out = append(out, "  │ "+strings.Join(parts, " │ ")+" │")
		}
		return out
	}
	out := make([]string, 0, len(rows)+4)
	out = append(out, hline("╭", "┬", "╮"))
	// The header is one bold run over the raw cell text, not over mdInline's
	// output: a style laid on text that already holds escapes never brings its
	// colour back after the inner reset (see mdInline).
	out = append(out, row(head, func(s string) string { return mdStrongStyle.Render(s) })...)
	out = append(out, hline("├", "┼", "┤"))
	for _, cells := range rows {
		out = append(out, row(cells, mdInline)...)
	}
	out = append(out, hline("╰", "┴", "╯"))
	return out, r
}

// mdInline applies code spans, emphasis and links within one line.
//
// A run of text with no markup of its own is written through the ink style
// rather than left colourless, and the runs are flushed one by one instead of
// the whole line being wrapped at the end: a style painted over a string that
// already holds escapes emits its colour once and never brings it back after
// the inner reset, so the tail of the line would fall through to the terminal's
// default ink — which is black on a terminal that answers an OSC 11 background
// request but ignores the OSC 10 foreground one.
func mdInline(s string) string {
	var b strings.Builder
	var pend strings.Builder
	flush := func() {
		if pend.Len() == 0 {
			return
		}
		b.WriteString(mdInkStyle.Render(pend.String()))
		pend.Reset()
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("*_`[]()#<>~", s[i+1]) >= 0:
			pend.WriteByte(s[i+1])
			i += 2
		case s[i] == '`':
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			tick := s[i : i+n]
			end := strings.Index(s[i+n:], tick)
			if end < 0 {
				pend.WriteString(tick)
				i += n
				continue
			}
			flush()
			b.WriteString(mdCodeStyle.Render(strings.TrimSpace(s[i+n : i+n+end])))
			i += n + end + n
		case strings.HasPrefix(s[i:], "~~"):
			end := strings.Index(s[i+2:], "~~")
			if end <= 0 {
				pend.WriteString("~~")
				i += 2
				continue
			}
			flush()
			b.WriteString(mdStrikeStyle.Render(mdInline(s[i+2 : i+2+end])))
			i += 2 + end + 2
		case strings.HasPrefix(s[i:], "**"):
			end := strings.Index(s[i+2:], "**")
			if end <= 0 {
				pend.WriteString("**")
				i += 2
				continue
			}
			flush()
			b.WriteString(mdStrongStyle.Render(mdInline(s[i+2 : i+2+end])))
			i += 2 + end + 2
		case s[i] == '*' || s[i] == '_':
			// An underscore inside an identifier (snake_case) is not emphasis.
			if s[i] == '_' && i > 0 && isWordByte(s[i-1]) {
				pend.WriteByte(s[i])
				i++
				continue
			}
			end := strings.IndexByte(s[i+1:], s[i])
			body := ""
			if end > 0 {
				body = s[i+1 : i+1+end]
			}
			if body == "" || body[0] == ' ' || body[len(body)-1] == ' ' {
				pend.WriteByte(s[i])
				i++
				continue
			}
			flush()
			b.WriteString(mdEmphStyle.Render(mdInline(body)))
			i += end + 2
		case s[i] == '[' || strings.HasPrefix(s[i:], "!["):
			txt, url, n, ok := mdLink(s[i:])
			if !ok {
				pend.WriteByte(s[i])
				i++
				continue
			}
			flush()
			b.WriteString(mdLinkStyle.Render(txt) + dimStyle.Render(" "+url))
			i += n
		default:
			pend.WriteByte(s[i])
			i++
		}
	}
	flush()
	return b.String()
}

// mdLink reads a [text](url) or ![alt](url) span at the start of s and reports
// how many bytes it covers. A link keeps its label and shows the target beside
// it; an image can only be named.
func mdLink(s string) (text, url string, n int, ok bool) {
	open := 0
	if s[0] == '!' {
		open = 1
	}
	closing := strings.IndexByte(s, ']')
	if closing <= open+1 || closing+1 >= len(s) || s[closing+1] != '(' {
		return "", "", 0, false
	}
	end := strings.IndexByte(s[closing+2:], ')')
	if end < 0 {
		return "", "", 0, false
	}
	text = s[open+1 : closing]
	if open == 1 {
		text = "图片 " + text
	}
	return text, s[closing+2 : closing+2+end], closing + end + 3, true
}

func isWordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// ---- entry ----
