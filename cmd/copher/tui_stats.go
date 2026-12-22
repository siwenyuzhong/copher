package main

import (
	"context"
	"copher/internal/app"
	"copher/internal/core"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

func (m *fullModel) composerHeight() int {
	v, w := m.textarea.Value(), m.textarea.Width()
	if v != m.compText || w != m.compWidth {
		m.compText, m.compWidth = v, w
		m.compRows = min(composerMaxRows, max(1, composerRows(v, w)))
	}
	return m.compRows
}

// composerRows counts the screen rows a composer value needs when soft-wrapped
// at the given width. It stops as soon as the ceiling is reached: the caller can
// not tell six rows from sixty, and a pasted page should not be wrapped row by
// row to find that out.
func composerRows(value string, w int) int {
	rows := 0
	for _, l := range strings.Split(value, "\n") {
		rows += max(1, len(wrapRows(l, w)))
		if rows >= composerMaxRows {
			return rows
		}
	}
	return max(1, rows)
}

// fmtTokenTotal spells the session's token spend the way a bill does: exact,
// grouped by thousands, and named. An arrow in front of a rounded 12.8k reads as
// decoration rather than as a count.
func fmtTokenTotal(n int) string {
	digits := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	b.WriteString(" tokens")
	return b.String()
}

// contextOccupancy is what the model's window holds for the next request: the
// occupancy the runtime last reported, which a compaction moves, and a session
// whose rows predate occupancy tracking falls back to the cumulative total.
func (m *fullModel) contextOccupancy() int {
	if m.usage.ContextTokens > 0 {
		return m.usage.ContextTokens
	}
	return m.usage.Input
}

// contextPct is that occupancy as a percentage of the model's window.
func (m *fullModel) contextPct() int {
	return min(100, max(0, m.contextOccupancy()*100/max(1, m.contextWindow())))
}

// shouldFoldAfterTurn is the after-turn decision, apart from the act of folding:
// a window the engine would not ask the next question with, a policy that allows
// the runtime to fold on its own, and an occupancy this page has not already
// tried to fold. Anything still folding, or no session to fold, rules it out.
func (m *fullModel) shouldFoldAfterTurn() bool {
	// compaction.auto off means the person asked to decide every fold; this page
	// does not get to overrule that from a gauge reading.
	if m.sid == "" || m.compacting || !m.app.Cfg.Compaction.Auto {
		return false
	}
	occ := m.contextOccupancy()
	return occ >= m.foldLine() && m.autoCompactAt != occ
}

// foldLine is the occupancy at which the runtime starts folding history, in
// tokens: the model's window minus the answer reserve the engine keeps for
// itself. It is copied from agent.Engine.contextLimit rather than reinvented
// here because the gauge, the idle hint and this page's own after-turn fold all
// have to mean the same line the turn acts on. Reading 100% instead — as this
// file used to — leaves the whole band between the two unclaimed: the turn is
// over, the window is effectively gone, and nothing folds until the next prompt
// pays for a fold before it asks the model. That wait is the "I have to type
// something for it to compact" the user feels.
func (m *fullModel) foldLine() int {
	window := m.contextWindow()
	reserve := m.app.Cfg.Compaction.Buffer
	if reserve <= 0 {
		reserve = 16000
	}
	if reserve > window/2 {
		reserve = window / 2
	}
	return max(1, window-reserve)
}

// autoCompactAfterTurn folds the history when a turn has just ended on a window
// the engine would not have asked the next question with. The footer's hint told
// the user to run /compact; making them type it after every long turn is the same
// command written twice, so the fold happens on its own here — asynchronously,
// through the same path /compact drives, so the progress row and the corrected
// gauge come over the watcher. The attempt is remembered by the occupancy it
// fired on: a session that cannot fold any further is not compacted again until
// something new fills it.
func (m *fullModel) autoCompactAfterTurn() {
	if !m.shouldFoldAfterTurn() {
		return
	}
	m.autoCompactAt = m.contextOccupancy()
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		return
	}
	// An actor that already owns a run (a queued prompt that started the moment
	// this turn ended) refuses the fold; the next turn's pre-turn check compacts
	// before it asks the model, so nothing is lost by not insisting here.
	if err := act.Compact(context.Background()); err != nil {
		m.autoCompactAt = 0
		return
	}
	m.note("上下文快满了 — 正在自动压缩，下一次提问直接开始")
}

// rebuildFileStats tallies the files the session's own tool calls touched,
// deduplicated by path, into read/edit/delete buckets for the hint row. The
// transcript's tool lines are pre-styled text whose arguments are truncated
// and quoted, so the tally reads the durable structured parts instead; a
// full rebuild from the actor's messages keeps it idempotent across turns,
// session switches and restarts.
//
// This is the in-memory pass, and it is deliberately only half the answer: a
// delegated child's tool calls live in the child's own messages, never in the
// parent's, so a session that spent its turn in subagents would report the few
// files the parent touched itself. refreshFileStats follows it with the tree.
func (m *fullModel) rebuildFileStats(msgs []*core.Message) {
	read, edit, del := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	add, delLines := 0, 0
	for _, msg := range msgs {
		tallyFiles(msg, read, edit, del)
		a, d := tallyLineChanges(msg)
		add, delLines = add+a, delLines+d
	}
	m.fileReadSet, m.fileEditSet, m.fileDelSet = read, edit, del
	m.fileAdd, m.fileDel = add, delLines
}

// tallyFiles folds one message's tool calls into the three buckets.
func tallyFiles(msg *core.Message, read, edit, del map[string]struct{}) {
	if msg == nil || msg.Role != core.RoleAssistant {
		return
	}
	for _, p := range msg.Parts {
		if p == nil || p.Type != core.PartTool || p.Tool == nil {
			continue
		}
		var set map[string]struct{}
		switch p.Tool.Name {
		case "read", "list_dir", "read_many":
			set = read
		case "edit", "write", "move_file":
			set = edit
		case "delete_file":
			set = del
		default:
			continue
		}
		for _, path := range toolFilePaths(p.Tool) {
			set[path] = struct{}{}
		}
	}
}

// fileStatsWalkBudget bounds one tree walk. A delegation that outlives it is
// tallied as far as it was read, which is the same bargain as the bound on the
// children consulted: the footer answers "roughly what did this touch", and it
// answers late rather than not at all.
const fileStatsWalkBudget = 10 * time.Second

// fileStatsMaxSessions caps the nodes consulted, because a breadth-first walk
// over a session that delegated in waves reaches hundreds of children and the
// newest ones are the ones that say what the turn was about.
const fileStatsMaxSessions = 200

// fileStatsMsg carries the delegation tree's tally back to the UI thread. It is
// keyed by the session it was taken for: a walk that finishes after a switch
// describes a conversation nobody is looking at.
type fileStatsMsg struct {
	sid             string
	read, edit, del map[string]struct{}
	add, delLines   int
}

// refreshFileStats tallies what is on screen at once and then hands the wider
// answer to a goroutine: reading every delegated session's messages out of the
// store is work that cannot happen between two frames, and a footer that
// arrives a moment late still arrives.
func (m *fullModel) refreshFileStats(msgs []*core.Message) {
	m.rebuildFileStats(msgs)
	if m.sid == "" || m.prog == nil {
		return
	}
	sid, application := m.sid, m.app
	// The caller's slice is a deep copy of the actor's messages, so the walk
	// owns it for as long as it needs it.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), fileStatsWalkBudget)
		defer cancel()
		m.prog.Send(tallyFileTree(ctx, application, sid, msgs))
	}()
}

// tallyFileTree walks the delegation tree breadth-first from the root and
// tallies every session's tool calls into one set of buckets, so a file read by
// the parent and again by a child is still one file. Children come from the
// record rather than the live registry because the registry forgets a child when
// it evicts it, and by then the reading is the whole point: what did the turn
// look at.
func tallyFileTree(ctx context.Context, a *app.App, rootID string, rootMsgs []*core.Message) fileStatsMsg {
	read, edit, del := map[string]struct{}{}, map[string]struct{}{}, map[string]struct{}{}
	add, delLines := 0, 0
	for _, msg := range rootMsgs {
		tallyFiles(msg, read, edit, del)
		ad, dl := tallyLineChanges(msg)
		add, delLines = add+ad, delLines+dl
	}
	seen := map[string]bool{rootID: true}
	frontier, walked := []string{rootID}, 0
	for len(frontier) > 0 && walked < fileStatsMaxSessions {
		var next []string
		for _, cur := range frontier {
			if ctx.Err() != nil || walked >= fileStatsMaxSessions {
				break
			}
			kids, err := a.Store.ListChildSessions(ctx, cur)
			if err != nil {
				continue
			}
			for _, k := range kids {
				if seen[k.ID] {
					continue
				}
				seen[k.ID] = true
				walked++
				next = append(next, k.ID)
				// A child whose messages cannot be read is a child that is
				// counted as having touched nothing; the walk carries on.
				msgs, err := a.Store.Messages(ctx, k.ID)
				if err != nil {
					continue
				}
				for i := range msgs {
					tallyFiles(&msgs[i], read, edit, del)
					ad, dl := tallyLineChanges(&msgs[i])
					add, delLines = add+ad, delLines+dl
				}
			}
		}
		frontier = next
	}
	return fileStatsMsg{sid: rootID, read: read, edit: edit, del: del, add: add, delLines: delLines}
}

// tallyLineChanges estimates the session's added and deleted lines from the
// mutating calls' own arguments: a write replaces whole content, an edit's
// old/new strings are the lines it removed and added, a delete removes whatever
// the file had (its size at call time is unknown, so a deletion is one line
// until git says otherwise). It is an estimate by design — the footer answers
// "roughly how big was the change" — and it moves with the turn instead of
// waiting for a git consult, which is why the hint row reads it rather than
// the footer's numstat.
func tallyLineChanges(msg *core.Message) (add, del int) {
	if msg == nil || msg.Role != core.RoleAssistant {
		return 0, 0
	}
	for _, p := range msg.Parts {
		if p == nil || p.Type != core.PartTool || p.Tool == nil {
			continue
		}
		t := p.Tool
		input := t.Input
		if len(input) == 0 && t.RawInput != "" {
			var mm map[string]any
			if json.Unmarshal([]byte(t.RawInput), &mm) == nil {
				input = mm
			}
		}
		switch t.Name {
		case "write":
			if c, ok := input["content"].(string); ok {
				add += countLines(c)
			}
		case "edit", "multi_edit":
			add += countLines(editField(input, "newString"))
			del += countLines(editField(input, "oldString"))
			if edits, ok := input["edits"].([]any); ok {
				for _, e := range edits {
					em, ok := e.(map[string]any)
					if !ok {
						continue
					}
					add += countLines(editField(em, "newString"))
					del += countLines(editField(em, "oldString"))
				}
			}
		case "delete_file":
			del++
		}
	}
	return add, del
}

// editField reads one edit call's old/new text under either spelling the wire
// has used: the schema says oldString/newString, and transcripts written before
// that spelling settled carry old_string/new_string.
func editField(input map[string]any, camel string) string {
	if s, ok := input[camel].(string); ok {
		return s
	}
	lower := strings.ToLower(camel[:1]) + camel[1:]
	lower = lower[:1] + strings.ReplaceAll(lower[1:], "S", "_s")
	if s, ok := input[lower].(string); ok {
		return s
	}
	return ""
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// toolFilePaths pulls the file arguments out of one tool call. Parts written
// before Input was persisted only carry RawInput, so the JSON is decoded as
// the fallback the transcript preview already uses.
func toolFilePaths(t *core.ToolPart) []string {
	input := t.Input
	if len(input) == 0 && t.RawInput != "" {
		var mm map[string]any
		if json.Unmarshal([]byte(t.RawInput), &mm) == nil {
			input = mm
		}
	}
	var out []string
	add := func(s string) {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	if s, ok := input["path"].(string); ok {
		add(s)
	}
	// A move renames both ends; counting only the source would hide the file
	// that now exists.
	if s, ok := input["to"].(string); ok {
		add(s)
	}
	if ps, ok := input["paths"].([]any); ok {
		for _, v := range ps {
			if s, ok := v.(string); ok {
				add(s)
			}
		}
	}
	return out
}

// fileStatsPiece renders the session's change tally in the git idiom: +lines
// added in the green the answer uses for additions, −lines deleted in the red
// deletions wear everywhere else. The numbers come from the mutating calls'
// own old/new text (see tallyLineChanges), so they show as the turn edits
// rather than only after git is consulted. A session that has touched nothing
// shows nothing at all. It rides the hint row (see hintTail).
func (m *fullModel) fileStatsPiece() string {
	if m.fileAdd <= 0 && m.fileDel <= 0 {
		return ""
	}
	pieces := make([]string, 0, 2)
	if m.fileAdd > 0 {
		pieces = append(pieces, addStyle.Render("+"+strconv.Itoa(m.fileAdd)))
	}
	if m.fileDel > 0 {
		pieces = append(pieces, delStyle.Render("-"+strconv.Itoa(m.fileDel)))
	}
	return strings.Join(pieces, " ")
}

// footerLine builds the status line under the composer: the model, the context
// gauge, what the session has spent, the git counts and, mid-turn, the working
// marker. Pieces are dropped from the right when the terminal is too narrow,
// because a wrapped footer would add a row to the frame — and that is also why
// the workspace and the file tally are no longer on it (see hintTail): they sat
// last, so they were always the first two to be cut.
func (m *fullModel) footerLine() string {
	name := m.model
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	// The gauge reads how full the window is right now, not what the session has
	// spent over its lifetime, so a compaction can bring it back down.
	pct := m.contextPct()
	sep := dimStyle.Render("  ·  ")
	tok := func(s string) string { return dimStyle.Render(s) }
	// The model ID wears the brand's weight, because it is the one footer piece worth
	// spotting at a glance. The trailing " Model" word stays dim.
	model := brandStyle.Render(name) + tok(" Model")
	ctx := tok("ctx") + " " + progressBarWidth(pct, 10) + " " + tok(strconv.Itoa(pct)+"%")
	// What the conversation has spent over its lifetime, input plus output,
	// accumulated turn by turn. A session nobody has answered yet shows no piece
	// at all; compaction rewrites the context but never refunds what was already
	// generated.
	spend := ""
	if in, out := m.usage.Input, m.usage.Output; in+out > 0 {
		spend = tok(fmtTokenTotal(in + out))
	}
	git := ""
	if m.gitRepo {
		git = addStyle.Render("+"+strconv.Itoa(m.gitAdd)) + " " + delStyle.Render("-"+strconv.Itoa(m.gitDel))
	}
	status := ""
	if m.busy {
		// The busy turn's elapsed timer lives here: the footer marker already says
		// work is running, so the counter belongs beside it rather than on the
		// hint row. The spin tick repaints this every frame.
		el := time.Since(m.turnStart).Truncate(time.Second)
		status = busyStyle.Render("● working " + el.String())
	}

	// What the row used to carry: the workspace path and the file tally. Both
	// moved up to the hint row (see hintTail), which has the width they need on
	// an idle screen — this line was long enough that a narrow terminal cut those
	// two off every time, and they are the two pieces nobody picks a fight over.
	pieces := []string{model, ctx}
	if spend != "" {
		pieces = append(pieces, spend)
	}
	if git != "" {
		pieces = append(pieces, git)
	}
	if status != "" {
		pieces = append(pieces, status)
	}
	for lipgloss.Width(strings.Join(pieces, sep)) > m.width && len(pieces) > 1 {
		pieces = pieces[:len(pieces)-1]
	}
	return strings.Join(pieces, sep)
}

// progressBarWidth renders a determinate bar of the given number of cells. The
// fill darkens as the window fills up: the gauge is a warning light before it is
// a measurement.
func progressBarWidth(pct, cells int) string {
	pct = max(0, min(100, pct))
	fill := ctxLowStyle
	switch {
	case pct > 80:
		fill = ctxHighStyle
	case pct >= 50:
		fill = ctxMidStyle
	}
	filled := (pct*cells + 50) / 100
	return fill.Render(strings.Repeat("▓", filled)) +
		dimStyle.Render(strings.Repeat("░", cells-filled))
}

// taskProgressBar renders the plan's own bar of the given number of cells. It is
// a measurement, not a warning light, so the shades go the other way from the
// context gauge: grey while only the first third is done, amber once more than
// that has landed, green when nothing is left. These four styles sit out of
// applyTheme on purpose — the plan's progress has to read identically under
// dark, light, monokai, beige and pink.
func taskProgressBar(pct, cells int) string {
	pct = max(0, min(100, pct))
	fill := taskBarLow
	switch {
	case pct >= 100:
		fill = taskBarFull
	case pct > 33:
		fill = taskBarMid
	}
	filled := (pct*cells + 50) / 100
	return fill.Render(strings.Repeat("▓", filled)) +
		taskBarTrk.Render(strings.Repeat("░", cells-filled))
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// spinFrames animates running work (tool calls, busy hint) like ⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏.
var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// compactionSeconds guesses how long one context compaction takes from the size
// of the transcript it has to read. The runtime reports start and finish only, so
// this is what the progress bar is measured against; an unknown size keeps the
// old flat guess.
func compactionSeconds(tokens int) time.Duration {
	if tokens <= 0 {
		return 8 * time.Second
	}
	secs := 3 + tokens/1500
	if secs < 4 {
		secs = 4
	}
	if secs > 30 {
		secs = 30
	}
	return time.Duration(secs) * time.Second
}

// compactPct is how far the running compaction has got. The runtime reports the
// start and the finish only, so the bar fills against compactionSeconds' guess at
// how long a transcript this size takes, and stops just short of done until the
// summary actually lands.
func (m *fullModel) compactPct() int {
	secs := compactionSeconds(0).Seconds()
	if m.compactEst > 0 {
		secs = m.compactEst.Seconds()
	}
	return min(95, int(time.Since(m.compactStart).Seconds()*100/secs))
}

// compactRow is the transcript's live compaction row: the spinner, the bar, the
// percentage, and what the run is folding up. It is redrawn in place on every
// animation tick, so a compaction reads as a step of the conversation on the page
// the user is looking at rather than as a status blip at the other end of it.
func (m *fullModel) compactRow() string {
	f := spinFrames[m.spinIdx%len(spinFrames)]
	pct := m.compactPct()
	row := busyStyle.Render(f+" 正在压缩上下文…") + "  " + progressBar(pct) + " " +
		dimStyle.Render(strconv.Itoa(pct)+"%")
	if m.compactN > 0 {
		row += dimStyle.Render(fmt.Sprintf("  (%d 条对话折叠为摘要 · 逐字保留 %d 条)", m.compactN, m.compactKept))
	}
	return row
}

// placeCompactBlock puts the live compaction row at the end of the transcript, or
// rewrites the row already sitting there, without building a frame: the caller
// decides when one is worth rendering, so a tick that moves both the trail and the
// bar paints once.
func (m *fullModel) placeCompactBlock(body string) {
	if m.compactBlock < 0 || m.compactBlock >= len(m.messages) {
		m.compactBlock = len(m.messages)
		m.messages = append(m.messages, tb{body: body})
		return
	}
	m.messages[m.compactBlock].body = body
}

// finishCompactRow turns the live row into its final text and releases the index:
// after this the transcript keeps the line as history and a tick can no longer
// repaint it. With no live row to rewrite — a completion for a compaction that
// started before the screen was cleared — the line is pushed as a fresh block,
// because what the context is reading now is worth the row.
func (m *fullModel) finishCompactRow(row string) {
	m.compacting = false
	idx := m.compactBlock
	m.compactBlock = -1
	if idx >= 0 && idx < len(m.messages) {
		m.messages[idx].body = row
		m.render()
		return
	}
	m.push(row)
}

// fmtTokensShort is the status-line form of a token count: 12.3k rather than
// 12345, the plain number below a thousand.
func fmtTokensShort(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return strconv.Itoa(n)
}

// compactDoneRow is what the live row becomes once the summary lands. The number
// that matters there is not the summary's size but the space the window has got
// back: a compaction the footer still reads as 100% full looks to the user like a
// compaction that did nothing.
func compactDoneRow(summaryTokens, occ, window int) string {
	row := addStyle.Render("✓ 上下文已压缩")
	if summaryTokens > 0 {
		row += dimStyle.Render(" · 摘要 ~" + fmtTokensShort(summaryTokens))
	}
	if occ > 0 && window > 0 {
		pct := min(100, max(0, occ*100/max(1, window)))
		row += dimStyle.Render(fmt.Sprintf(" · ctx %d%% · 剩余可用 ~%s tokens", pct, fmtTokensShort(max(0, window-occ))))
	}
	return row
}

// progressBar renders a 12-cell determinate bar for a percentage.
func progressBar(pct int) string {
	const cells = 12
	pct = max(0, min(100, pct))
	filled := (pct*cells + 50) / 100
	return barStyle.Render(strings.Repeat("▓", filled)) +
		dimStyle.Render(strings.Repeat("░", cells-filled))
}

// toolChipStyle picks the background chip for one tool by family: what a
// person must watch (delegation), what touches the machine (execution), what
// touches the files (write), what only reads (lookup), and what steers the
// turn itself (flow). The names follow internal/tool; the bool says whether the
// name belongs to a family at all — an unknown tool, an MCP server's or one
// added later, keeps the unchipped bold row rather than being filed under a
// guessed colour.
func toolChipStyle(name string) (lipgloss.Style, bool) {
	switch name {
	case "subagent", "workflow":
		return toolDelegationStyle, true
	case "shell", "execute", "terminal", "git", "job", "background", "shellsession":
		return toolExecStyle, true
	case "edit", "write", "multi_edit", "patch", "delete_file", "move_file":
		return toolWriteStyle, true
	case "read", "read_many", "list_dir", "glob", "grep", "inspect_file", "get_file_outline",
		"lsp", "lsp_rename", "get_diagnostics", "webfetch", "websearch", "browser":
		return toolReadStyle, true
	case "todo", "question", "skill", "memory":
		return toolFlowStyle, true
	}
	return toolStyle, false
}

// toolLabel renders a tool's label: a plain asterisk in the row's own ink, then
// the uppercased name centred inside a chip that claims only the cells the name
// needs plus one of air on each side. Past the cap the name gives way with an
// ellipsis rather than widening the row.
func toolLabel(name string) string {
	label := strings.ToUpper(name)
	st, ok := toolChipStyle(name)
	if !ok {
		return "* " + label
	}
	w := min(runewidth.StringWidth(label)+2, toolChipWidthMax)
	label = runewidth.Truncate(label, w, "…")
	return "* " + st.Width(w).Align(lipgloss.Center).Render(label)
}

// toolGlyph is the state mark at the front of a tool row: a turning spinner
// while the call has the floor (spin is the current frame), then a ✓/✗ status
// mark. A child session's live line wears the same mark under its parent's card,
// so both rows are read with one legend — which is why it takes the state rather
// than the part.
func toolGlyph(state, spin string) string {
	switch state {
	case core.StateDone:
		return addStyle.Render("✓")
	case core.StateError:
		return delStyle.Render("✗")
	case core.StateQueued:
		// A call that has not been handed the floor does not spin, and it says so in
		// words. The spinner is the one thing on the row that proves work is happening
		// to *this* call, and spending it on a queue taught the reader to blame the
		// tool for the wait in front of it — a shell behind four edits used to look
		// busy for forty seconds and then report forty seconds it never worked.
		return dimStyle.Render("…")
	default:
		if spin != "" {
			return busyStyle.Render(spin)
		}
		return dimStyle.Render("…")
	}
}

// toolLine renders one tool activity line: a turning spinner while running
// (spin is the current frame), then a ✓/✗ status mark with the duration.
func toolLine(t *core.ToolPart, spin string) string {
	glyph := toolGlyph(t.State, spin)
	arg := toolArgPreview(t)
	if arg != "" {
		arg = dimStyle.Render(arg) + " "
	}
	line := "  " + glyph + " " + toolLabel(t.Name) + " " + arg
	if t.State == core.StateQueued {
		line += dimStyle.Render("· 待执行")
	}
	if t.State == core.StateDone && !t.StartedAt.IsZero() && !t.EndedAt.IsZero() {
		if d := t.EndedAt.Sub(t.StartedAt); d >= 100*time.Millisecond {
			line += dimStyle.Render(fmt.Sprintf(" · %.1fs", d.Seconds()))
		}
	}
	if t.State == core.StateError && t.Error != "" {
		e := t.Error
		if r := []rune(e); len(r) > 80 {
			e = string(r[:80]) + "…"
		}
		line += errStyle.Render(" " + e)
	}
	return line
}

// blocksFromMessage converts a persisted message into ordered transcript
// blocks, keeping reasoning text intact (collapsed to open per the caller's
// preference) so history never silently loses the model's thinking. The turn
// duration belongs to the turn's first assistant message — see turnDurations —
// and rides the header exactly as the live view put it there. tools is the whole
// turn's tool count, passed in by the caller (turnConclusions): a turn is split
// across one message per model call, so the concluding message is usually text
// only and cannot count the steps itself. It is non-zero only on the message a
// tool-using turn ends on, which is the one framed as a conclusion card.
