package main

import (
	"context"
	"copher/internal/core"
	"copher/internal/version"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

func quoteRows(rows []string) string {
	var b strings.Builder
	for i, r := range rows {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("  " + quoteStyle.Render("│") + " " + reasonStyle.Render(r))
	}
	return b.String()
}

// wrapRows greedily wraps plain text to a cell width. One oversized word is
// split rather than allowed to overflow, because an overflowing row would break
// the │ border alignment of the block it belongs to.
//
// The width of the row under construction is carried along instead of being
// re-measured for every word: this runs on the composer on every frame and on
// every reasoning block, and measuring the growing row from scratch made the cost
// rise with the square of the text — a pasted four thousand character prompt cost
// ~700µs a frame on its own.
func wrapRows(s string, limit int) []string {
	if limit < 8 {
		limit = 8
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		var cur strings.Builder
		curW := 0
		flush := func() {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				curW = 0
			}
		}
		for _, word := range strings.Fields(para) {
			ww := runewidth.StringWidth(word)
			if curW > 0 && curW+1+ww <= limit {
				cur.WriteString(" ")
				cur.WriteString(word)
				curW += 1 + ww
				continue
			}
			flush()
			// A single word wider than the row is split rather than allowed to
			// overflow, which would break the │ border alignment. The halves are
			// measured rune by rune, which is the only way to cut a long token
			// (a path, a base64 blob) without quadratic re-measurement.
			for ww > limit {
				r := []rune(word)
				n, acc := 1, runewidth.RuneWidth(r[0])
				for n < len(r) && acc+runewidth.RuneWidth(r[n]) <= limit {
					acc += runewidth.RuneWidth(r[n])
					n++
				}
				out = append(out, string(r[:n]))
				word = string(r[n:])
				ww = runewidth.StringWidth(word)
			}
			cur.WriteString(word)
			curW = ww
		}
		flush()
	}
	return out
}

// freeTag is the green Free marker a free model's picker row ends with.
// Empty for paid models so the unmarked row is byte-identical to before.
func freeTag(it pickerItem) string {
	if !it.free {
		return ""
	}
	return addStyle.Render("  Free")
}

// currentTag marks the entry already in use. It lives outside the row's dim
// description for the same reason the Free tag does: a reset planted inside a
// dim stretch would repaint the tail in default colours. The tag is green so it
// stands apart from its neighbours, while the model name keeps the same ink as
// every other row.
func currentTag(it pickerItem) string {
	if !it.current {
		return ""
	}
	return addStyle.Render("  ● current")
}

func (m *fullModel) pickerView() string {
	p := m.picker
	if p == nil {
		return ""
	}
	title := "Select model"
	if p.kind == "session" {
		title = "Select conversation"
	} else if p.kind == "theme" {
		title = "Select theme"
	}
	w := min(m.width-4, 80)
	innerW := max(1, w-4)
	n := len(p.items)
	// Show a window of the list around the highlight so a long catalog cannot
	// grow the frame past the terminal; the wheel and clicks move inside it. The
	// height is the one the list has when the dialog opens, so filtering down to
	// two entries does not pull the composer up by ten rows.
	room := m.dialogRows(len(p.all), max(1, m.overlayRows()-1))
	// The "… above / … below" markers are part of the box, not rows on top of it:
	// reserving their space is what keeps the height identical whether fifty
	// entries match or three.
	vis := room
	if n > room {
		vis = max(1, room-2)
	}
	off := 0
	if n > vis {
		off = max(0, min(p.sel-vis/2, n-vis))
	}
	end := min(n, off+vis)
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	dimBg := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("245"))
	var lines []string
	var plain []string
	var maps []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, innerW, "")
		row = m.selOvRow(len(plain)+1, row)
		lines = append(lines, row)
		plain = append(plain, ansi.Strip(row))
		maps = append(maps, idx)
	}
	if off > 0 {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以上", off)), -1)
	}
	for i := off; i < end; i++ {
		it := p.items[i]
		lbl := fmt.Sprintf("%-26s", it.label)
		// A reference longer than the column would butt straight into the
		// description; the pad only ever fills up to 26, so long labels
		// need their gap explicitly.
		if lipgloss.Width(it.label) >= 26 {
			lbl = it.label + "  "
		}
		// The Free tag lives in its own span outside the desc: folding a
		// coloured word into desc would plant a reset inside the dim or
		// dimBg stretch and repaint that tail in default colours. The current
		// marker follows the same rule; the name itself keeps the plain ink
		// every row uses, so only the tag marks the model in use.
		suffix := freeTag(it) + currentTag(it)
		if i == p.sel {
			row := selStyle.Render("▶ "+lbl) + dimBg.Render(it.desc)
			row = ansi.Truncate(row, max(1, innerW-lipgloss.Width(suffix)), "")
			push(row+suffix, i)
		} else {
			row := "   " + hintBoxStyle.Render(lbl) + dimStyle.Render(it.desc)
			row = ansi.Truncate(row, max(1, innerW-lipgloss.Width(suffix)), "")
			push(row+suffix, i)
		}
	}
	if n == 0 {
		push(dimStyle.Render("   no match"), -1)
	}
	if end < n {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以下", n-end)), -1)
	}
	// Hold the opened height: the leftover rows stay blank and map to no entry.
	for len(lines) < room {
		push("", -1)
	}
	count := ""
	if n > 0 {
		count = fmt.Sprintf("  (%d/%d)", p.sel+1, n)
	}
	// The picker spends the letter d on delete; the confirmation names the row
	// it points at, because an unnamed "confirm?" invites a blind y. The line
	// stays one row either way — the title row is where the mode lives, so
	// arming a delete cannot shift the row mappings.
	head := "  " + title
	if p.pendingDel && len(p.items) > 0 {
		dead := oneLine(p.items[p.sel].label, max(8, w/3))
		head += errStyle.Render("  按 y 确认删除「" + dead + "」 · 其他键取消")
	} else {
		head += dimStyle.Render(count + "  输入过滤 · 滚轮/点击选择 · 右键复制 · d 删除")
	}
	head = ansi.Truncate(head, max(20, w-4), "")
	m.ovPlain, m.ovMap = append([]string{ansi.Strip(head)}, plain...), append([]int{-1}, maps...)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Width(w).
		Render(head + "\n" + strings.Join(lines, "\n"))
}

// formView is the question-tool overlay: the current question, its options, and
// the answer keys. The turn is blocked until it is answered or cancelled. The
// option list is windowed like the picker so a long question cannot push the
// composer off screen, and its plain rows are recorded for drag-copy.
func (m *fullModel) formView() string {
	f := m.form
	if f == nil {
		return ""
	}
	q, ok := f.q()
	if !ok {
		return ""
	}
	w := min(m.width-4, 80)
	innerW := max(1, w-4)
	selRow := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	var pre []string
	if q.Header != "" {
		pre = append(pre, "  "+dimStyle.Render(q.Header))
	}
	for _, l := range wrapRows(q.Prompt, min(m.width-8, 76)) {
		pre = append(pre, "  "+brandStyle.Render(l))
	}
	opts := make([]string, 0, len(q.Options)+1)
	optMap := make([]int, 0, len(q.Options)+1)
	for i, o := range q.Options {
		picked := false
		for _, c := range f.chosen {
			if c == o.Value {
				picked = true
			}
		}
		mark := "   "
		if q.Multiple {
			if picked {
				mark = " ◉ "
			} else {
				mark = " ◯ "
			}
		}
		txt := mark + o.Label
		if o.Description != "" {
			txt += dimStyle.Render(" — " + o.Description)
		}
		if i == f.sel {
			opts = append(opts, selRow.Render("▶ "+txt))
		} else {
			opts = append(opts, "   "+txt)
		}
		optMap = append(optMap, i)
	}
	if !q.Multiple && len(q.Options) > 0 {
		txt := "其他（在输入框里自己写）"
		if f.typing {
			txt = "其他：" + m.textarea.Value()
		}
		if f.sel == len(q.Options) {
			opts = append(opts, selRow.Render("▶ "+txt))
		} else {
			opts = append(opts, "   "+dimStyle.Render(txt))
		}
		optMap = append(optMap, len(q.Options))
	}
	if len(q.Options) == 0 {
		opts = append(opts, "   "+dimStyle.Render("输入答案 · Enter 提交"))
		optMap = append(optMap, -1)
	}
	room := max(1, m.overlayRows()-1-len(pre))
	n := len(opts)
	off := 0
	if n > room {
		off = max(0, min(f.sel-room/2, n-room))
	}
	end := min(n, off+room)
	var lines []string
	var plain []string
	var rowMap []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, innerW, "")
		row = m.selOvRow(len(plain)+1, row)
		lines = append(lines, row)
		plain = append(plain, ansi.Strip(row))
		rowMap = append(rowMap, idx)
	}
	for _, l := range pre {
		push(l, -1)
	}
	if len(q.Options) > 0 {
		push("", -1)
	}
	if off > 0 {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以上", off)), -1)
	}
	for i := off; i < end; i++ {
		push(opts[i], optMap[i])
	}
	if end < n {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以下", n-end)), -1)
	}
	head := ""
	if len(f.form.Questions) > 1 {
		head = dimStyle.Render(fmt.Sprintf("问题 %d/%d", f.qi+1, len(f.form.Questions)))
	}
	if f.form.Title != "" {
		head = dimStyle.Render(f.form.Title) + "  " + head
	}
	if head != "" {
		head += dimStyle.Render("  滚轮浏览 · 右键复制")
	}
	m.ovPlain, m.ovMap = append([]string{ansi.Strip(head)}, plain...), append([]int{-1}, rowMap...)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("212")).
		Padding(0, 1).
		Width(w).
		Render(head + "\n" + strings.Join(lines, "\n"))
}

func (m *fullModel) paletteView() string {
	if !m.paletteVisible || len(m.paletteItems) == 0 {
		m.ovPlain, m.ovMap = nil, nil
		return ""
	}
	const nameW = 10
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255")).Bold(true)
	// The selected description wears the same white as the name, minus the bold.
	selDesc := lipgloss.NewStyle().Background(lipgloss.Color("236")).Foreground(lipgloss.Color("255"))
	w := min(m.width-4, 64)
	innerW := max(1, w-4)
	n := len(m.paletteItems)
	// Constant height while filtering — see dialogRows. The palette gets its
	// own taller cap (paletteMaxRows): the point of `/` is to show every
	// command at once, not the twelve a picker settles for.
	room := max(1, min(paletteRoom(m.height), min(len(m.slashNames()), paletteMaxRows)))
	vis := room
	if n > room {
		vis = max(1, room-2)
	}
	off := 0
	if n > vis {
		off = max(0, min(m.paletteSel-vis/2, n-vis))
	}
	end := min(n, off+vis)
	var lines []string
	var plain []string
	var maps []int
	push := func(row string, idx int) {
		row = ansi.Truncate(row, innerW, "")
		row = m.selOvRow(len(plain), row)
		lines = append(lines, row)
		plain = append(plain, ansi.Strip(row))
		maps = append(maps, idx)
	}
	if off > 0 {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以上", off)), -1)
	}
	for i := off; i < end; i++ {
		it := m.paletteItems[i]
		cmdCol := fmt.Sprintf("%-*s", nameW, it.cmd)
		if i == m.paletteSel {
			push(selStyle.Render("▶ "+cmdCol)+selDesc.Render(" "+it.desc), i)
		} else {
			push("   "+hintBoxStyle.Render(cmdCol)+dimStyle.Render(it.desc), i)
		}
	}
	if end < n {
		push(dimStyle.Render(fmt.Sprintf("   … %d 项以下", n-end)), -1)
	}
	// Hold the opened height with blank rows that map to no command.
	for len(lines) < room {
		push("", -1)
	}
	m.ovPlain, m.ovMap = plain, maps
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Width(w).
		Render(strings.Join(lines, "\n"))
}

// taskPanel draws the session's todo list, or "" when the session has no
// tasks. The window is five rows by default — a longer plan counts what it
// hides and says which keys buy the rest — because a panel that lists every
// step squeezes the transcript out of the screen. ctrl+t expands the window to
// the whole list the frame can spare, and the wheel scrolls either window
// through the rows it cannot show at once. The height is decided here and View
// budgets the rows it actually drew, so the frame stays exactly the terminal
// height whatever the list looks like.
func (m *fullModel) taskPanel() string {
	if len(m.tasks) == 0 {
		m.taskScrollable, m.taskScroll = false, 0
		return ""
	}
	done := 0
	var open []core.Task
	for _, t := range m.tasks {
		if t.Status == core.TaskDone || t.Status == core.TaskSkipped {
			done++
			continue
		}
		open = append(open, t)
	}
	// How many steps a terminal of this height can show. The chrome below the
	// panel (composer, footer, hints, the viewport's minimum) costs about
	// eighteen rows; what the window has beyond two spare rows of that buys a
	// line of the list, up to five.
	maxRows := 2
	switch {
	case m.height >= 28:
		maxRows = 5
	case m.height >= 26:
		maxRows = 4
	case m.height >= 24:
		maxRows = 3
	}
	if m.taskPanelOpen {
		// ctrl+t hands the panel the rest of the frame: the chrome keeps its
		// rows and the list gets everything left over.
		maxRows = max(m.height-18, 6)
	}
	// The window is the list, not the whole plan: rows outside it stay one
	// wheel notch away. Everything done leaves the full list scrollable too —
	// a finished plan is worth reading back.
	full := open
	if len(open) == 0 {
		full = m.tasks
	}
	rows, tail, scrollable := full, "", len(full) > maxRows
	if scrollable {
		m.taskScroll = max(0, min(m.taskScroll, len(full)-maxRows))
		rows = full[m.taskScroll : m.taskScroll+maxRows]
		segs := make([]string, 0, 3)
		if m.taskScroll > 0 {
			segs = append(segs, fmt.Sprintf("▲%d", m.taskScroll))
		}
		if below := len(full) - maxRows - m.taskScroll; below > 0 {
			segs = append(segs, fmt.Sprintf("▼%d", below))
		}
		if !m.taskPanelOpen {
			segs = append(segs, "滚轮/ctrl+t")
		} else {
			segs = append(segs, "滚轮")
		}
		tail = strings.Join(segs, " · ")
	} else {
		m.taskScroll = 0
		if len(open) == 0 {
			// The plan fits its window: saying all done is the whole report.
			tail = "all done"
		} else {
			// With room left, the in-flight step says what finishing it means.
			for _, t := range open {
				if t.Status == core.TaskDoing && t.Description != "" {
					tail = t.Description
					break
				}
			}
		}
	}
	m.taskScrollable = scrollable

	pct := done * 100 / max(1, len(m.tasks))
	// The header wears the theme's ink at the brand's weight; the bar beside it
	// measures the plan in its own three fixed shades. Reasoning is the italic
	// grey block with the │ border — the plan of record should never read like it.
	head := taskHeadStyle.Render("▦ Tasks "+fmt.Sprintf("%d/%d", done, len(m.tasks))) +
		" " + taskProgressBar(pct, 10)

	// The plan is drawn as a rounded box: the header sits in the top edge like a
	// fieldset legend, the scroll hint (or "all done") in the bottom, and the
	// steps between them behind │ on both sides. That boundary is what separates
	// the plan from the reasoning block's single left bar, and it costs no extra
	// rows — the two edges take the place the header and the hint already held,
	// so the viewport below loses nothing and the list keeps its window. The
	// edge ink is fixed and neutral, out of applyTheme, so the box reads the
	// same on paper and on a dark canvas.
	boxW := max(20, m.width-1) // one column free at the edge: pending-wrap
	innerW := max(1, boxW-4)   // │ + a space on each side
	edge := taskEdgeStyle
	vbar := edge.Render("│")
	hbar := func(n int) string {
		return edge.Render(strings.Repeat("─", max(0, n)))
	}

	// Top edge: ╭─ head ────╮. The header keeps its own coloured runs (the bar's
	// shades, the theme's ink) while the rule wears the neutral edge colour.
	head = ansi.Truncate(head, max(1, boxW-5), "")
	out := []string{edge.Render("╭─") + " " + head + " " +
		hbar(boxW-5-lipgloss.Width(head)) + edge.Render("╮")}
	for _, t := range rows {
		line := ansi.Truncate("  "+taskMark(t), innerW, "")
		out = append(out, vbar+" "+line+strings.Repeat(" ", max(0, innerW-lipgloss.Width(line)))+" "+vbar)
	}
	// Bottom edge: the window's hint set into the rule, or a plain rule when
	// there is nothing to say. Either way the box is closed on all four sides.
	if tail != "" {
		styled := ansi.Truncate(dimStyle.Render(tail), max(1, boxW-5), "")
		out = append(out, edge.Render("╰─")+" "+styled+" "+
			hbar(boxW-5-lipgloss.Width(styled))+edge.Render("╯"))
	} else {
		out = append(out, edge.Render("╰"+strings.Repeat("─", boxW-2)+"╯"))
	}
	return strings.Join(out, "\n")
}

// taskMark renders one task row: a state glyph plus its subject.
func taskMark(t core.Task) string {
	switch t.Status {
	case core.TaskDoing:
		return busyStyle.Render("● " + t.Subject)
	case core.TaskDone:
		return addStyle.Render("✓ " + t.Subject)
	case core.TaskSkipped:
		return helpStyle.Render("– " + t.Subject)
	default:
		// The theme's own ink, unbolded: the list is the plan of record, readable
		// without the reasoning block's italic grey and without a slate that a
		// dark canvas would swallow.
		return pendingTaskStyle.Render("○ " + t.Subject)
	}
}

// refreshTasks rereads the todo list from the store. taskMsg keeps the cache
// current through the event stream, but a plan is durable state: a turn that
// ended while this tab was parked, a subscription that started a moment too
// late or a burst the bounded bus dropped would otherwise leave the header's
// count and the progress bar describing an older plan. Asking at the boundaries
// — a turn ending, a session being loaded — is what makes the panel honest.
func (m *fullModel) refreshTasks() {
	if m.app == nil || m.sid == "" {
		return
	}
	tasks, err := m.app.Store.ListTasks(context.Background(), m.sid)
	if err != nil {
		return // a failed read keeps the cache, which is better than an empty plan
	}
	m.tasks = tasks
}

// refreshPending rereads the session's holding area. The actor keeps the two
// lists apart and knows what is still in them — the engine takes the steers at
// a step boundary and a turn takes the queue when it starts — so the frame asks
// rather than remembering, and a wait cannot outlive the prompt it belongs to.
func (m *fullModel) refreshPending() {
	m.pendSteers, m.pendQueue = nil, nil
	if m.sid == "" {
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		return
	}
	m.pendSteers, m.pendQueue = act.Steers(), act.Inbox()
}

// steerForceCountdown is how many whole seconds the running turn still has to
// read an interjection before limits.steerForceAfter ends the work that cannot
// hear it. The oldest unread one is what the window belongs to, and a wait that
// is already over is not a countdown: the forced line in the transcript takes
// over the moment the clock runs out.
func (m *fullModel) steerForceCountdown() (int, bool) {
	// A frame with no app behind it has no configured window, so there is no
	// deadline to count down to.
	if m.app == nil {
		return 0, false
	}
	force := m.app.Cfg.Limits.SteerForce
	if force <= 0 || len(m.pendSteers) == 0 || m.pendSteers[0].ArrivedAt.IsZero() {
		return 0, false
	}
	left := force - time.Since(m.pendSteers[0].ArrivedAt)
	if left <= 0 {
		return 0, false
	}
	// Round keeps nanoseconds; the panel prints seconds.
	sec := int(left.Round(time.Second) / time.Second)
	if sec < 1 {
		sec = 1
	}
	return sec, true
}

// pendingPanel is the waiting area: what the user has handed over that the
// model has not read yet. An interjection already sits in the transcript as a
// user message, so this panel is what says it is still waiting to be read —
// without it the message looks delivered the moment it is sent, when the model
// may not look at it until the next step boundary.
//
// The two kinds are kept apart on purpose. A steer is already inside the turn
// and cannot be taken back; a queued prompt waits for the turn to end and can
// be cancelled. Saying "排队中" for both would tell someone their interjection
// did nothing, which is the opposite of what happened.
func (m *fullModel) pendingPanel() string {
	n := len(m.pendSteers) + len(m.pendQueue)
	if n == 0 {
		return ""
	}
	counts := make([]string, 0, 2)
	if len(m.pendSteers) > 0 {
		counts = append(counts, userStyle.Render(fmt.Sprintf("插话待读 %d", len(m.pendSteers))))
		if left, ok := m.steerForceCountdown(); ok {
			counts = append(counts, dimStyle.Render(fmt.Sprintf("%ds 后强制采纳", left)))
		}
	}
	if len(m.pendQueue) > 0 {
		counts = append(counts, dimStyle.Render(fmt.Sprintf("排队 %d（/cancel 可撤）", len(m.pendQueue))))
	}
	lines := []string{taskHeadStyle.Render("⚑ ") + strings.Join(counts, dimStyle.Render(" · "))}
	// Three rows is what a wait can claim before it is a wall of text: the
	// newest of each kind is what someone is checking, and the count above
	// already says how many more there are.
	const maxRows = 3
	shown := 0
	for _, group := range []struct {
		items  []core.Prompt
		prefix string
		style  lipgloss.Style
	}{
		{m.pendSteers, "  ‹ ", userStyle},
		{m.pendQueue, "  › ", dimStyle},
	} {
		for _, p := range group.items {
			if shown == maxRows {
				break
			}
			shown++
			text := oneline(p.Text)
			if text == "" {
				// An older record kept the id alone; naming that is better than
				// drawing an empty row that looks like a broken render.
				text = p.ID
			}
			lines = append(lines, group.style.Render(group.prefix+text))
		}
	}
	if left := n - shown; left > 0 {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("  …还有 %d 条", left)))
	}
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], m.width, "")
	}
	return strings.Join(lines, "\n")
}

func (m *fullModel) View() string {
	if !m.ready {
		return "loading…"
	}

	rule := ruleStyle.Render(strings.Repeat("─", max(1, m.width)))

	// top bar: brand + permission mode chip at left, MCP / skills counts at right
	chip, tip := modeChip(m.mode, nextMode(m.mode))
	left := brandStyle.Render(brandName) + " " + dimStyle.Render(version.Version)
	for _, p := range []string{chip, tip} {
		if lipgloss.Width(left)+1+lipgloss.Width(p) > m.width {
			break
		}
		left += " " + p
	}
	nMCP := len(m.app.Cfg.MCP.Servers)
	nSkills := 0
	if m.app.Skills != nil {
		nSkills = len(m.app.Skills.List())
	}
	right := dimStyle.Render(fmt.Sprintf("%d MCP · %d skill%s", nMCP, nSkills, plural(nSkills)))
	// The counts must survive the frame pipeline: JoinVertical below pads this
	// row out to the rule's full width, and tabbedModel.View then crops every
	// row one cell short of the edge. Laid out at width-1 the crop would eat
	// the last glyph — the plural "s" of "skills" — and a row reaching the edge
	// trips the terminal's pending-wrap, which repaints that glyph over and
	// over ("skill" ending as "skillll"). Two cells short keep the word whole
	// after the pad-and-crop. The right group is ellipsized, not dropped whole.
	top := left
	if avail := m.width - 2 - lipgloss.Width(left) - 1; avail > 1 {
		if lipgloss.Width(right) > avail {
			right = ansi.Truncate(right, avail, "…")
		}
		if gap := m.width - 2 - lipgloss.Width(left) - lipgloss.Width(right); gap > 0 {
			top = left + strings.Repeat(" ", gap) + right
		}
	}

	// the composer: a >_ marker in the plate's own ink, no rules around
	// it. Its height follows the rows the textarea actually renders, so the
	// caret row is never clipped — a clipped caret would make the terminal
	// compose input land somewhere else entirely.
	want := m.composerHeight()
	if m.textarea.Height() != want {
		m.textarea.SetHeight(want)
	}
	taLines := strings.Split(m.textarea.View(), "\n")
	if len(taLines) > want {
		taLines = taLines[:want]
	}
	for len(taLines) < want {
		taLines = append(taLines, "")
	}
	mark := ">_"
	gap := inputPlate.Render(" ")
	// The field's own rows, before the plate's colouring: what a drag on the
	// composer copies, and how many rows the drag can cover. The marker and the
	// slab's width padding are chrome, so they stay out of here. An empty field
	// shows only the placeholder, which is nobody's text to copy.
	m.taPlain = nil
	if m.textarea.Value() != "" {
		m.taPlain = make([]string, len(taLines))
		for i, l := range taLines {
			m.taPlain[i] = strings.TrimRight(ansi.Strip(l), " ")
		}
	}
	// Every row is stretched to the full width in the plate colour. Two holes
	// had to be closed for the slab to read as one piece: the textarea's
	// viewport pads each row to its width with UNSTYLED spaces (the value view
	// pads with styled ones, the placeholder view does not pad at all), so the
	// fill is trimmed and slab's own padding — which does carry the background —
	// repaints it grey; and the box's colourless side padding is gone, slab's
	// padding(0,1) sits inside the plate instead.
	slab := inputPlate.Width(m.width).Padding(0, 1)
	for i, l := range taLines {
		l = strings.TrimRight(l, " ")
		if i == 0 {
			taLines[i] = slab.Render(mark + gap + l)
		} else {
			taLines[i] = slab.Render("   " + l)
		}
	}
	// no rules any more: the grey plate is the frame itself. A grey row above
	// and below gives the field height even while it holds a single input row
	// — and the frame's line count is unchanged (two borders traded for two
	// padding rows), so every line mapping above it still holds.
	box := inputPlate.Width(m.width).Padding(1, 0).Render(strings.Join(taLines, "\n"))

	// The plate's rows in screen order are: the slab's top padding row, the
	// field's rows, the slab's bottom padding row. A drag covers the field only,
	// so the highlight lands one row into the box.
	if m.selComposer && m.selPainted() {
		boxRows := strings.Split(box, "\n")
		lo, hi := max(0, min(m.selStart, m.selEnd)), min(max(m.selStart, m.selEnd), len(m.taPlain)-1)
		for i := lo; i <= hi; i++ {
			if j := composerFieldRow + i; j < len(boxRows) {
				from, to := m.selCols(i, composerColOff)
				boxRows[j] = selRenderRange(boxRows[j], from, to)
			}
		}
		box = strings.Join(boxRows, "\n")
	}

	hint := m.liveHints()
	if hint == "" {
		hint = " "
	}
	footer := m.footerLine()
	// Any single-row part that is wider than the terminal would wrap and add a
	// row to the frame, so it is cut one cell short of the edge instead: the
	// last column is where the terminal's pending-wrap marker bites.
	rowW := max(1, m.width-1)
	top, hint, footer = ansi.Truncate(top, rowW, ""), ansi.Truncate(hint, rowW, ""), ansi.Truncate(footer, rowW, "")

	// An overlay (question / picker / palette / update confirm) sits between the
	// transcript and the composer.
	overlay := ""
	if m.form != nil {
		overlay = m.formView()
	} else if m.pendingPerm != nil {
		overlay = m.permView()
	} else if m.pendingUpdate != nil {
		overlay = m.updatePanelView()
	} else if m.picker != nil {
		overlay = m.pickerView()
	} else if m.paletteVisible {
		overlay = m.paletteView()
	}

	// The frame has to be exactly as tall as the screen: bubbletea drops the
	// first lines of an over-tall frame, which would shift every row that mouse
	// clicks are mapped to. Whatever is left after the fixed chrome belongs to
	// the viewport, and on a very short terminal the optional rows go away in a
	// fixed order — the blank line, the answer gap, the IME row, the overlay,
	// the hint.
	footerH, hintH, imeH, boxH := lipgloss.Height(footer), lipgloss.Height(hint), 1, lipgloss.Height(box)
	// panelH is the todo panel, which is the first chrome to go on a short
	// terminal: the transcript is what the user came to read.
	panel := m.taskPanel()
	panelH := 0
	if panel != "" {
		panelH = lipgloss.Height(panel)
	}
	// The waiting area goes before the plan does: it says what a message the
	// person just sent is doing, but the plan of record is what the panel is
	// there for, and a terminal too short for both keeps the one that lasts.
	pend := m.pendingPanel()
	pendH := 0
	if pend != "" {
		pendH = lipgloss.Height(pend)
	}
	// Four slots sit between the transcript and the plate: the blank that keeps
	// an answer's last line off whatever follows it, the turn's heartbeat (one
	// breathing row while a turn runs, and no rows at all when it does not), the
	// notice, and the hint — the hint last, so the keys and the workspace sit
	// against the composer they describe. Their row numbers are the same for the
	// whole turn: a frame one row taller than the terminal has its first line
	// dropped by the event loop, which shifts the mouse's mapping of every row
	// under it.
	live := m.liveRow()
	liveH := 0
	if live != "" {
		liveH = lipgloss.Height(live)
	}
	// The notice rides a row that is in the frame either way, so it can neither
	// move the composer nor shift the rows the mouse maps onto; the leading cell
	// is the one column the frame keeps free of ink, and rowW is where the
	// terminal's pending-wrap would bite.
	notice := ansi.Truncate(" "+m.statusLine(), rowW, "")
	gapH, noticeH := 1, 1
	overlayH := 0
	if overlay != "" {
		overlayH = lipgloss.Height(overlay)
	}
	header := []string{rule, top, rule, ""}
	// chrome is how many rows the frame joins with a one-row transcript, which is
	// the height the drop ladder is testing against.
	chrome := func() int {
		return len(header) + panelH + pendH + 1 + overlayH + gapH + liveH + noticeH + hintH + boxH + footerH + imeH
	}
	if chrome() > m.height && pend != "" {
		pend, pendH = "", 0
	}
	if chrome() > m.height && panel != "" {
		panel, panelH = "", 0
	}
	if chrome() > m.height {
		header = header[:3]
	}
	if chrome() > m.height && gapH == 1 {
		gapH = 0
	}
	if chrome() > m.height && imeH == 1 {
		imeH = 0
	}
	if chrome() > m.height && overlay != "" {
		overlay, overlayH = "", 0
	}
	// The hint row goes before the heartbeat does, not after it: the keys it
	// lists still work either way, while the rows that say the task is
	// alive rather than hung are the thing nobody can substitute for.
	if chrome() > m.height && liveH > 0 && hintH == 1 {
		hint, hintH = "", 0
	}
	if chrome() > m.height && hintH == 1 {
		hint, hintH = "", 0
	}
	if chrome() > m.height && liveH > 0 {
		live, liveH = "", 0
	}
	vpTop := len(header) + panelH + pendH
	h := max(1, m.height-vpTop-gapH-liveH-noticeH-footerH-hintH-imeH-boxH-overlayH)
	if m.viewport.Height != h {
		// Only the width decides how the transcript is wrapped: rebuilding it
		// because a row appeared or disappeared cost ~140ms on a long history,
		// which is what made the pickers and the composer feel laggy. The centred
		// welcome panel is the one piece laid out against the height.
		m.viewport.Height = h
		if len(m.messages) == 0 && len(m.liveTrail) == 0 && len(m.watchTail) == 0 {
			m.render()
		} else if m.stickBottom {
			m.viewport.GotoBottom()
		}
	}
	m.vpTop = vpTop
	// Where the todo panel actually sits in this frame: the header's rows, then
	// the panel, then the waiting area, then the transcript. The wheel needs the
	// plan's own range — and only that — to tell a scroll over the plan from a
	// scroll over the transcript.
	if panel != "" {
		m.panelTop, m.panelRows = len(header), panelH
	} else {
		m.panelTop, m.panelRows = 0, 0
	}
	// The rows between the viewport and the plate are the blank, the heartbeat
	// while a turn runs, the notice and the hint; inside the plate the slab's own
	// top padding comes first. composerFieldTop is the first typed row, which is
	// what a drag maps onto.
	m.composerFieldTop = vpTop + h + overlayH + gapH + liveH + noticeH + hintH + composerFieldRow
	// Record where the dialog actually landed so the mouse can map onto it: the
	// first content row sits just under the viewport and the overlay's border.
	if overlay != "" {
		m.ovTop = vpTop + h + 1
	} else {
		m.ovPlain, m.ovMap, m.ovTop = nil, nil, 0
	}

	parts := append([]string{}, header...)
	if panel != "" {
		parts = append(parts, panel)
	}
	if pend != "" {
		parts = append(parts, pend)
	}
	parts = append(parts, m.viewport.View())
	if overlay != "" {
		parts = append(parts, overlay)
	}
	if gapH == 1 {
		parts = append(parts, "")
	}
	// The turn's heartbeat, on its own rows, with the blank above it kept blank:
	// that separation is what makes the block read as the page's own status
	// instead of more of the answer it follows.
	if liveH > 0 {
		parts = append(parts, live)
	}
	if noticeH == 1 {
		parts = append(parts, notice)
	}
	if hint != "" {
		parts = append(parts, hint)
	}
	parts = append(parts, box, footer)
	// The blank last row is where the terminal parks its cursor, so an IME
	// composition window opens below the status line instead of over the
	// transcript.
	if imeH == 1 {
		parts = append(parts, "")
	}
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

// composerMaxRows is the tallest the composer ever grows: a longer message scrolls
// inside it rather than taking the screen away from the transcript.
const composerMaxRows = 6

// composerHeight is the composer's row count, kept across frames. The text and
// the width are what decide it, and neither of them moves while a turn streams,
// so a pasted page of text would otherwise be re-wrapped every stream
// flush — and, before wrapRows measured a row once instead of once per word, that
// cost grew with the square of the message.
