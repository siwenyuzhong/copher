package main

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/app"
)

// The interface runs several conversations at once, one per tab.
//
// A tab is a fullModel: its own transcript, viewport, composer, todo panel,
// usage gauge and event subscriptions. Only the app and the program are shared,
// which is what makes the tabs independent — a turn that is still running when
// you open another conversation keeps streaming into its own tab, and the
// context it burns stays its own.
//
// The root does three things: draw the strip, map a click or a chord onto a tab,
// and route messages. Routing is the part that matters. A watcher reports the
// events of the session it subscribed to, so every message a watcher sends
// carries that session's id, and a command a tab scheduled comes back wrapped in
// a tabMsg that carries the tab's number. A message for a tab that is not on
// screen is still delivered: its state has to keep up, so switching back shows
// where the run actually got to rather than a snapshot of the moment you left.
type tabbedModel struct {
	app      *app.App
	prog     *tea.Program
	cfgDir   string
	dbPath   string
	logLevel string

	tabs   []*tabHandle
	active int
	nextID int

	width  int
	height int
	ready  bool

	// imeCursor redirects the renderer's frame-end cursor to the composer's
	// caret so the terminal's IME candidate window opens beside the input.
	imeCursor *imeCursorWriter

	// hits are the strip's clickable cells as the last frame drew them. The strip
	// is not part of any tab's frame, so nothing else knows where a tab is.
	hits []tabHit
	// hover is the tab the pointer is resting on, or -1. A hovered tab grows a
	// close box even when it is not the one on screen, so any conversation in the
	// strip can be dismissed without first switching to it.
	hover int
	// alert is a one-line mention parked at the right of the strip: a session
	// waiting for approval in another tab is worth pointing out. alertFor names
	// the tab it is about, so arriving there is what answers it.
	alert    string
	alertAt  time.Time
	alertFor int

	// pending are commands queued while a tab was being built: whoever created
	// the tab is in the middle of handling a message, and a command has to reach
	// bubbletea through the root's return value.
	pending []tea.Cmd
}

// tabHandle is one entry of the strip: a tab's identity and its model.
type tabHandle struct {
	id int
	m  *fullModel
	// seen is how many transcript blocks the tab held the last time it was on
	// screen. A parked tab whose count grew answered something nobody read.
	seen int
}

// tabHit is a column range of the strip and what clicking it does.
type tabHit struct {
	lo, hi int // half-open, in terminal columns
	kind   string
	idx    int // index into tabs
}

// barRows is what the strip costs the conversation area. One row: the height
// math of every tab is a subtraction of this, so the strip may never wrap.
const barRows = 1

// healEvery is how often the strip forces the renderer to repaint every row.
// bubbletea's alt-screen renderer skips rows it believes unchanged, so a stray
// write that scrolls the screen — a child printing on the controlling tty, a
// log line — leaves ghost composer rows that no later frame repairs on its own.
// Re-announcing the unchanged size clears the renderer's line cache, and the
// next flush overwrites every row from home: no erase, no flicker, and any tear
// is gone within one interval.
const healEvery = 2 * time.Second

type healTickMsg time.Time

func healTick() tea.Cmd {
	return tea.Tick(healEvery, func(t time.Time) tea.Msg { return healTickMsg(t) })
}

// maxTabs bounds the strip. Past a handful of labels nobody can tell them apart,
// and a conversation you cannot click back to is not a tab.
const maxTabs = 12

// tabTitleRunes is how much of a conversation's title the strip shows before it
// starts trimming. Titles come from a cheap model and run long.
const tabTitleRunes = 22

// tabMinRunes is the narrowest a tab's label is ever squeezed to. Below this the
// label says nothing and the tab may as well be hidden.
const tabMinRunes = 6

// tabMsg routes a command a tab scheduled back to that tab. bubbletea hands the
// output of a tea.Cmd to the root model, and a tick that lands in the wrong tab
// would animate the wrong conversation.
type tabMsg struct {
	id  int
	msg tea.Msg
}

// forTab tags a command with the tab that owns it.
//
// A batch is the reason this is more than a wrapper: bubbletea treats a
// tea.BatchMsg as a container whose commands still have to run, so a batch that
// was simply tagged would be delivered as an inert message and its ticks — and
// its quit — would never fire. Each command inside therefore gets its own tag.
func forTab(id int, c tea.Cmd) tea.Cmd {
	if c == nil {
		return nil
	}
	return func() tea.Msg {
		switch out := c().(type) {
		case tea.BatchMsg:
			tagged := make(tea.BatchMsg, 0, len(out))
			for _, inner := range out {
				tagged = append(tagged, forTab(id, inner))
			}
			return tagged
		case tabMsg:
			return out // already owned by a tab: keep the tag it came with
		default:
			return tabMsg{id: id, msg: out}
		}
	}
}

// tabIdleStyle is a conversation you are not looking at, and tabPlusStyle the
// box that opens another one. The active tab carries the composer's plate: the
// strip and the field are then the same piece of furniture.
var (
	tabIdleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	tabPlusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Bold(true)
	// A hovered tab brightens so the pointer's target is obvious, and its close
	// box wears a warm ink that reads as a control rather than part of the name.
	tabHoverStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	tabCloseStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444")).Bold(true)
)

// newTabbedModel opens the program on one conversation: the session the flags
// named, or a blank tab that creates its row at the first prompt.
func newTabbedModel(a *app.App, sid, mode, cfgDir, dbPath, logLevel string) *tabbedModel {
	r := &tabbedModel{app: a, cfgDir: cfgDir, dbPath: dbPath, logLevel: logLevel, alertFor: -1, hover: -1}
	h := r.addTab(sid, mode)
	r.show(0)
	h.seen = len(h.m.messages)
	return r
}

// attach hands the strip the program its watchers report into. The tabs exist
// before it does — bubbletea needs a model before it can build a program — so
// this is where each one starts watching its own session.
func (r *tabbedModel) attach(p *tea.Program) {
	r.prog = p
	for _, h := range r.tabs {
		h.m.prog = p
		h.m.watchSession()
	}
}

// sink is what a new tab reports into. A strip that has no program yet hands
// back nothing rather than a nil *tea.Program kept alive inside an interface:
// the model's own "is there a program" test would stop answering it.
func (r *tabbedModel) sink() msgSink {
	if r.prog == nil {
		return nil
	}
	return r.prog
}

// tab returns the handle at i, or nil when the strip has no such tab.
func (r *tabbedModel) tab(i int) *tabHandle {
	if i < 0 || i >= len(r.tabs) {
		return nil
	}
	return r.tabs[i]
}

// current is the tab on screen.
func (r *tabbedModel) current() *tabHandle { return r.tab(r.active) }

// addTab builds a tab for a session (an empty sid is a conversation not yet
// asked about) and appends it. The caller decides whether it becomes visible.
func (r *tabbedModel) addTab(sid, mode string) *tabHandle {
	m := newFullModel(r.app, sid, r.cfgDir, r.dbPath, r.logLevel)
	if sid == "" && mode != "" {
		// A deferred session inherits the mode the flags asked for: there is no
		// row yet to store it on, so the tab carries it until the first prompt.
		m.mode = mode
	}
	r.nextID++
	h := &tabHandle{id: r.nextID, m: m}
	m.tabs, m.tid = r, h.id
	m.prog = r.sink()
	m.parked = true
	if m.prog != nil {
		m.watchSession()
	}
	// A tab built after the first frame has to be sized and painted like the
	// one it sits next to; the program sends no window size for a new model.
	if r.ready && r.width > 0 {
		m.Update(tea.WindowSizeMsg{Width: r.width, Height: max(1, r.height-barRows)})
	}
	r.tabs = append(r.tabs, h)
	r.pending = append(r.pending, forTab(h.id, m.Init()))
	return h
}

// newTab opens a blank conversation and shows it. The tab left behind keeps
// whatever it was doing: that is the whole point of the strip.
func (r *tabbedModel) newTab() {
	if len(r.tabs) >= maxTabs {
		r.say("标签已满（" + fmt.Sprint(maxTabs) + " 个）— 关掉一个再开")
		return
	}
	cur := r.current()
	// A blank tab that has never been asked anything is what /new would produce
	// anyway, so a second one is noise rather than a new conversation.
	if cur != nil && cur.m.sid == "" && len(cur.m.messages) == 0 && !cur.m.busy {
		r.say("已经是一个新会话")
		return
	}
	// Model and agent come from the config, which is what the pickers and the
	// flags write, so a new tab starts with the current defaults rather than
	// whatever the old session happened to pin.
	h := r.addTab("", inheritMode(cur))
	h.seen = len(h.m.messages)
	r.show(len(r.tabs) - 1)
}

// inheritMode keeps the permission mode the user was working in: it is intent
// for the next question, not content of the previous conversation.
func inheritMode(h *tabHandle) string {
	if h == nil {
		return ""
	}
	return h.m.mode
}

// show makes tab i the one on screen.
func (r *tabbedModel) show(i int) {
	if i < 0 || i >= len(r.tabs) {
		return
	}
	r.active = i
	for j, h := range r.tabs {
		h.m.parked = j != i
	}
	h := r.tabs[i]
	// A tab that missed its frames while parked needs one now: the transcript it
	// holds was never wrapped for a screen nobody was looking at.
	if h.m.needsRender {
		h.m.render()
	}
	h.seen = len(h.m.messages)
	// The mention at the right of the strip named this conversation; reading it
	// is the answer.
	if r.alertFor == i {
		r.alert, r.alertFor = "", -1
	}
}

// closeTab drops a tab from the strip. The conversation it was running is not
// stopped: the turn belongs to the session's actor, and its answer is written to
// the store whether or not anybody is watching it. Opening it again from
// /sessions reads the transcript back, in progress and all.
func (r *tabbedModel) closeTab(i int) {
	h := r.tab(i)
	if h == nil {
		return
	}
	if len(r.tabs) == 1 {
		r.say("最后一个会话不关闭 — 用 /exit 退出")
		return
	}
	wasBusy := h.m.busy || h.m.compacting
	title := h.m.tabLabel()
	h.m.detach()
	r.tabs = append(r.tabs[:i], r.tabs[i+1:]...)
	// Indices shifted under the pointer: clear it rather than leave a × on a
	// different conversation until the next motion event arrives.
	r.hover = -1
	switch {
	case i < r.active:
		r.active--
	case r.active >= len(r.tabs):
		r.active = len(r.tabs) - 1
	}
	r.show(r.active)
	if wasBusy {
		r.say("已关闭「" + title + "」— 回合仍在后台跑，/sessions 可回去")
	} else {
		r.say("已关闭「" + title + "」")
	}
}

// closeCurrent closes the tab on screen.
func (r *tabbedModel) closeCurrent() { r.closeTab(r.active) }

// indexOfSID finds the tab showing a session, or -1.
func (r *tabbedModel) indexOfSID(sid string) int {
	if sid == "" {
		return -1
	}
	for i, h := range r.tabs {
		if h.m.sid == sid {
			return i
		}
	}
	return -1
}

// openSession takes the user to a conversation: an open tab is switched to, a
// tab with nothing running in it is reloaded in place, and a busy tab is left
// alone so its turn keeps its own screen while the conversation opens next to it.
func (r *tabbedModel) openSession(sid, label string) {
	if i := r.indexOfSID(sid); i >= 0 {
		r.show(i)
		return
	}
	cur := r.current()
	if cur == nil {
		h := r.addTab(sid, "")
		h.seen = len(h.m.messages)
		r.show(len(r.tabs) - 1)
		return
	}
	if !cur.m.busy && !cur.m.compacting {
		// The tab the user was reading becomes the other conversation, which is
		// what switching meant before there were tabs.
		cur.m.loadSession(sid, label)
		r.show(r.active)
		return
	}
	h := r.addTab(sid, "")
	h.seen = len(h.m.messages)
	r.show(len(r.tabs) - 1)
	r.say("旧回合转入后台 — 「" + label + "」在新标签")
}

// say parks a one-line mention at the right of the strip.
func (r *tabbedModel) say(s string) {
	r.alert, r.alertAt, r.alertFor = s, time.Now(), -1
}

// dropSID closes every tab showing a session that has gone away — deleting a
// conversation from /sessions while another tab held it open.
func (r *tabbedModel) dropSID(sid string) {
	for {
		i := r.indexOfSID(sid)
		if i < 0 {
			return
		}
		if len(r.tabs) == 1 {
			// The last tab cannot be closed away into nothing; give it a blank
			// conversation instead of an empty screen.
			r.tabs[0].m.detach()
			r.tabs[0].m.sid, r.tabs[0].m.title = "", ""
			r.tabs[0].m.messages, r.tabs[0].m.tasks = nil, nil
			r.tabs[0].m.compactBlock = -1
			r.tabs[0].m.needsRender = true
			r.tabs[0].seen = 0
			r.show(0)
			return
		}
		r.closeTab(i)
	}
}

// step moves through the strip, wrapping: the ends are one keystroke away.
func (r *tabbedModel) step(d int) {
	if len(r.tabs) < 2 {
		return
	}
	r.show((r.active + d + len(r.tabs)) % len(r.tabs))
}

// ---- routing ----

// msgSID reports the session a watcher's message belongs to. The second result
// says the message came from a watcher at all: one that did not, and names no
// session, belongs to whoever is on screen.
func msgSID(msg tea.Msg) (string, bool) {
	switch m := msg.(type) {
	case streamMsg:
		return m.sid, true
	case turnDoneMsg:
		return m.sid, true
	case permMsg:
		return m.sid, true
	case relayPermMsg:
		// The message names the parent: the child's request is answered from
		// the parent's screen, and no tab is showing the child.
		return m.sid, true
	case relayPermResolvedMsg:
		return m.sid, true
	case watchReportMsg:
		return m.sid, true
	case formMsg:
		return m.sid, true
	case compactMsg:
		return m.sid, true
	case compactEndMsg:
		return m.sid, true
	case noticeMsg:
		return m.sid, true
	case noticeBlockMsg:
		return m.sid, true
	case questEndMsg:
		return m.sid, true
	case taskMsg:
		return m.sid, true
	case pendingMsg:
		// The waiting area belongs to the session that holds it, and a tab that
		// is not on screen has no panel to redraw — but the reread has to happen
		// when its own tab comes back, which is what turnDone already does.
		return m.sid, true
	case titleMsg:
		return m.sid, true
	case sessionStatusMsg:
		// Whether the session is working is its own property, and the tab that
		// owns it is the one whose Esc and composer have to agree with it — on
		// screen or parked.
		return m.sid, true
	}
	return "", false
}

// keepable says a message still has to reach somebody when no tab holds its
// session. Turn traffic does not: its tab is closed and its transcript is in the
// store, which is where a run nobody is watching belongs. A notice is different —
// a job that fired is something the user asked to be told about.
func keepable(msg tea.Msg) bool {
	switch msg.(type) {
	case noticeMsg, noticeBlockMsg:
		return true
	}
	return false
}

// waitsForYou reports a message that parks a turn until the user answers: an
// approval or a question. They are the two that make a background tab useless.
func waitsForYou(msg tea.Msg) bool {
	switch msg.(type) {
	case permMsg, formMsg, relayPermMsg:
		return true
	}
	return false
}

// ---- model ----

func (r *tabbedModel) Init() tea.Cmd { return r.flushBatch(healTick()) }

// deliver runs one tab's Update and re-tags whatever command it asked for.
func (r *tabbedModel) deliver(h *tabHandle, msg tea.Msg) tea.Cmd {
	if h == nil {
		return r.flushBatch()
	}
	_, c := h.m.Update(msg)
	return r.flushBatch(forTab(h.id, c))
}

// flushBatch returns the commands the root is holding, if any.
func (r *tabbedModel) flushBatch(cmds ...tea.Cmd) tea.Cmd {
	if len(r.pending) > 0 {
		cmds = append(cmds, tea.Batch(r.pending...))
		r.pending = nil
	}
	var out []tea.Cmd
	for _, c := range cmds {
		if c != nil {
			out = append(out, c)
		}
	}
	switch len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	default:
		return tea.Batch(out...)
	}
}

func (r *tabbedModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// A command a tab scheduled comes back wrapped, and that tab is the only
	// reader that makes sense of it. Quit is the program's decision rather than a
	// tab's, so it is unwrapped here and handed on.
	if tm, ok := msg.(tabMsg); ok {
		if _, quit := tm.msg.(tea.QuitMsg); quit {
			return r, tea.Quit
		}
		return r, r.deliver(r.tabByID(tm.id), tm.msg)
	}

	// A watcher's message names the session it came from. Delivering it to that
	// tab, visible or not, is what lets two conversations stream at once without
	// either seeing the other's answer.
	if sid, fromWatcher := msgSID(msg); fromWatcher {
		if i := r.indexOfSID(sid); i >= 0 {
			// A conversation waiting on an answer the user cannot see is worth a
			// mention on the strip: the marker in its own cell is easy to miss
			// while another tab has all the attention.
			if waitsForYou(msg) && i != r.active {
				r.alert, r.alertAt, r.alertFor = "「"+r.tabs[i].m.tabLabel()+"」等待你的回答", time.Now(), i
			}
			return r, r.deliver(r.tabs[i], msg)
		}
		if !keepable(msg) {
			return r, nil
		}
		return r, r.deliver(r.current(), msg)
	}

	switch msg := msg.(type) {
	case healTickMsg:
		cmds := []tea.Cmd{healTick()}
		if r.width > 0 && r.height > 0 {
			w, h := r.width, r.height
			cmds = append([]tea.Cmd{func() tea.Msg { return tea.WindowSizeMsg{Width: w, Height: h} }}, cmds...)
		}
		return r, r.flushBatch(cmds...)

	case tea.WindowSizeMsg:
		r.width, r.height = msg.Width, msg.Height
		r.ready = true
		var cmds []tea.Cmd
		for _, h := range r.tabs {
			// The strip is chrome above every tab's frame, so each one is laid
			// out for the rows that are actually its own.
			_, c := h.m.Update(tea.WindowSizeMsg{
				Width:  msg.Width,
				Height: max(1, msg.Height-barRows),
			})
			cmds = append(cmds, forTab(h.id, c))
		}
		r.show(r.active)
		return r, r.flushBatch(cmds...)

	case tea.MouseMsg:
		// Hover (only arrives in all-motion mode; the program runs cell motion,
		// so this branch is mostly quiet). Only the strip cares about a resting
		// pointer — it grows that tab's close box — so the event is swallowed
		// here instead of being handed to the conversation, which has no hover
		// state and would repaint a long transcript for every cell the mouse
		// crosses.
		if msg.Action == tea.MouseActionMotion && msg.Button == tea.MouseButtonNone {
			if msg.Y >= 0 && msg.Y < barRows {
				r.hoverStrip(msg.X)
			} else if r.hover != -1 {
				r.hover = -1
			}
			return r, r.flushBatch()
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft &&
			msg.Y >= 0 && msg.Y < barRows {
			r.clickStrip(msg.X)
			return r, r.flushBatch()
		}
		// A press, a drag or a wheel below the strip belongs to the conversation;
		// leaving the strip must not strand a × on a tab the pointer has left.
		// Hover — a motion with no button held — is the strip's own business and
		// was already handled above. A drag carries the held button, and holding
		// it back here left the conversation blind until the release: the
		// selection covered rows the whole way but only lit up once it was over.
		r.hover = -1
		msg.Y -= barRows
		return r, r.deliver(r.current(), msg)

	case tea.KeyMsg:
		if c, ok := r.key(msg); ok {
			return r, r.flushBatch(c)
		}
		return r, r.deliver(r.current(), msg)
	}

	return r, r.deliver(r.current(), msg)
}

// tabByID looks a tab up by the number its commands carry. A tab closed since
// the command was scheduled is simply gone, and its tick chain ends there.
func (r *tabbedModel) tabByID(id int) *tabHandle {
	for _, h := range r.tabs {
		if h.id == id {
			return h
		}
	}
	return nil
}

// clickStrip maps a click on the strip's row onto a tab, a close box or the plus.
func (r *tabbedModel) clickStrip(x int) {
	for _, h := range r.hits {
		if x < h.lo || x >= h.hi {
			continue
		}
		switch h.kind {
		case "tab":
			r.show(h.idx)
		case "close":
			// The last column of every cell is its close box, whether the × is
			// currently drawn or not. It is deliberately narrow: clicking the
			// name still switches to a tab, and only the far right edge closes
			// it. Making the hit independent of hover also means a terminal that
			// does not report pointer motion (1003 is not universal) can still
			// close any tab — the × on the hovered cell is merely the affordance
			// that points at the column.
			r.closeTab(h.idx)
		case "new":
			r.newTab()
		}
		return
	}
}

// hoverStrip remembers which tab the pointer is resting on. Lookups go through
// the "tab" hits (which cover the whole cell) rather than the close hits (which
// cover only the last column), so moving anywhere over a cell is enough.
func (r *tabbedModel) hoverStrip(x int) {
	r.hover = -1
	for _, h := range r.hits {
		if h.kind == "tab" && x >= h.lo && x < h.hi {
			r.hover = h.idx
			return
		}
	}
}

// chord is the name a keystroke is compared by.
func chord(msg tea.KeyMsg) string { return strings.ToLower(msg.String()) }

// matches reports whether a chord does an action: either the alias the config
// binds to it or one of the built-in chords. The alias is an addition, not a
// replacement, because that is what the rest of the shortcuts do — a remap can
// widen what a keystroke means, and nothing in the config can unbind a chord.
func (r *tabbedModel) matches(action, c string, defs ...string) bool {
	if k := strings.ToLower(strings.TrimSpace(r.app.Cfg.Keys[action])); k != "" && c == k {
		return true
	}
	for _, d := range defs {
		if c == d {
			return true
		}
	}
	return false
}

// key handles the strip's own keystrokes and reports whether the chord was
// theirs. Everything else belongs to the conversation on screen.
func (r *tabbedModel) key(msg tea.KeyMsg) (tea.Cmd, bool) {
	c := chord(msg)
	switch {
	case r.matches("tabNew", c, "alt+n", "alt+t"):
		r.newTab()
		return nil, true
	case r.matches("tabClose", c, "alt+w"):
		r.closeCurrent()
		return nil, true
	case r.matches("tabNext", c, "ctrl+right", "alt+]"):
		r.step(1)
		return nil, true
	case r.matches("tabPrev", c, "ctrl+left", "alt+["):
		r.step(-1)
		return nil, true
	}
	// alt+1..9 jumps to a tab the way a browser does it: no counting keystrokes
	// when there are only three tabs open.
	if strings.HasPrefix(c, "alt+") && len(c) == 5 && c[4] >= '1' && c[4] <= '9' {
		if n := int(c[4] - '0'); n <= len(r.tabs) {
			r.show(n - 1)
			return nil, true
		}
	}
	return nil, false
}

// ---- the strip ----

// tabSpec is one cell of the strip as the layout pass decided to draw it.
type tabSpec struct {
	idx   int
	label string
	w     int
	mark  string
	live  bool // the mark animates: a turn or a compaction is running
	alert bool // the conversation is waiting for an answer from the user
}

// strip lays out the tab cells for a width: everything is shown if it fits,
// labels give way before tabs do, and only then do tabs get hidden — with the
// one on screen never among them.
func (r *tabbedModel) strip(w int) (specs []tabSpec, hidden int) {
	specs = make([]tabSpec, 0, len(r.tabs))
	for i, h := range r.tabs {
		m := h.m
		label := m.tabLabel()
		if lipgloss.Width(label) > tabTitleRunes {
			label = ansi.Truncate(label, tabTitleRunes, "…")
		}
		sp := tabSpec{idx: i, label: label}
		switch {
		case m.busy || m.compacting:
			sp.mark, sp.live = "‣", true
		case m.pendingPerm != nil || m.form != nil:
			sp.mark, sp.alert = "!", false
		case len(m.messages) > h.seen:
			sp.mark = "•"
		default:
			sp.mark = "·"
		}
		// A cell is a pad, the marker, a space and the name, plus one column
		// every tab keeps for its close box. It used to be only the active tab
		// that reserved that column; now a hovered tab lights up an × in place
		// without the cell growing or the click map shifting under the pointer.
		// Nothing here may be more than one row, so widths are decided up front.
		// The metrics are lipgloss's, not runewidth's: runewidth calls an
		// ambiguous-width glyph (·, •, ×, …) two cells in an East-Asian locale,
		// while the renderer draws it in one, and every column this pass over-
		// counted shifted the click map one cell right per tab — the × a frame
		// drew landed on the next tab's "switch" cell, and only the cell past it
		// closed anything.
		sp.w = lipgloss.Width(sp.mark) + lipgloss.Width(label) + 5
		specs = append(specs, sp)
	}
	// Three columns for the plus, one to spare: the row must never wrap.
	budget := w - 4
	if budget < 8 {
		budget = 8
	}
	// A mention has to have room or it is dropped, and the thing the user most
	// needs to notice is precisely what would go missing on a narrow window. So
	// it takes what the labels can spare — and never more than that, because a
	// tab that disappeared to make room for a message that fades on its own is
	// a worse trade than a message that does not fit.
	if m := r.mention(); m != "" {
		need := lipgloss.Width(m) + 1
		// Every tab keeps its close column even when squeezed to the minimum,
		// so the floor is the same for all of them: pad, mark, space, the
		// shortest name and the close box.
		floor := len(specs) * (tabMinRunes + 5)
		budget -= min(need, max(0, budget-floor))
	}
	for stripTotal(specs) > budget {
		// Squeeze the widest label first, so a long title costs itself a few
		// characters instead of pushing every other tab off the strip.
		lo := -1
		for i := range specs {
			if specs[i].w <= tabMinRunes+5 {
				continue
			}
			if lo < 0 || specs[i].w > specs[lo].w {
				lo = i
			}
		}
		if lo >= 0 {
			specs[lo].w--
			continue
		}
		if !dropOuter(&specs, &hidden, r.active) {
			break
		}
	}
	return specs, hidden
}

func stripTotal(specs []tabSpec) int {
	n := 0
	for _, s := range specs {
		n += s.w
	}
	return n
}

// dropOuter removes the tab furthest from the one being read.
func dropOuter(specs *[]tabSpec, hidden *int, active int) bool {
	s := *specs
	if len(s) < 2 {
		return false
	}
	drop := 0
	if dist(s[len(s)-1].idx-active) > dist(s[0].idx-active) {
		drop = len(s) - 1
	}
	*hidden++
	*specs = append(s[:drop], s[drop+1:]...)
	return true
}

// dist is how far a tab sits from the one being read.
func dist(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// tabBar draws the strip and records where each cell landed, so the next click
// can be mapped onto it.
func (r *tabbedModel) tabBar() string {
	r.hits = nil
	w := max(r.width, 20)
	specs, hidden := r.strip(w)
	active := inputPlate.Bold(true)
	var b strings.Builder
	col := 0
	if hidden > 0 {
		cell := dimStyle.Render("…" + fmt.Sprint(hidden) + " ")
		r.hits = append(r.hits, tabHit{lo: col, hi: col + lipgloss.Width(cell), kind: "none"})
		b.WriteString(cell)
		col += lipgloss.Width(cell)
	}
	for _, s := range specs {
		h := r.tab(s.idx)
		if h == nil {
			continue
		}
		plainMark := s.mark
		markStyle := dimStyle
		switch {
		case s.live:
			plainMark = spinFrames[h.m.spinIdx%len(spinFrames)]
			markStyle = busyStyle
		case s.alert:
			markStyle = errStyle
		case s.mark == "•":
			markStyle = addStyle
		}
		// Every cell reserves one column for a close box, borrowed from the
		// trailing padding. Because that column is always there, showing the ×
		// on a hovered tab never widens the cell or moves the click map that was
		// just drawn — the glyph simply takes a space the padding would have
		// used. The tab on screen and the one under the pointer wear the ×; the
		// rest keep a blank column painted with the cell's own ink, so the
		// active tab's plate stays one unbroken slab.
		showClose := s.idx == r.active || s.idx == r.hover
		const closeW = 1
		// The name gives way to what the cell's width leaves it: shrinking is
		// what keeps every box where the click map says it is. All widths here
		// are lipgloss's, the metric the frame is measured and cropped with.
		room := max(1, s.w-1-3-closeW)
		label := ansi.Truncate(s.label, room, "…")
		pad := max(1, s.w-1-lipgloss.Width(plainMark)-lipgloss.Width(" "+label)-closeW)
		tail := " " + label + strings.Repeat(" ", pad)
		cellw := 1 + lipgloss.Width(plainMark) + lipgloss.Width(tail) + closeW
		// Style each segment on its own. Nesting the coloured mark inside the
		// cell's Render plants a reset after the spinner, which erased the
		// plate behind the name: the grey block used to stop at the first
		// space and the running mark sat outside it. Painting the mark with
		// the same plate background keeps the spinner centred in the block.
		cellStyle, mark := tabIdleStyle, markStyle
		switch {
		case s.idx == r.active:
			cellStyle, mark = active, markStyle.Background(inputPlateBG)
		case s.idx == r.hover:
			cellStyle = tabHoverStyle
		}
		b.WriteString(cellStyle.Render(" "))
		b.WriteString(mark.Render(plainMark))
		b.WriteString(cellStyle.Render(tail))
		if showClose {
			cs := tabCloseStyle
			if s.idx == r.active {
				// The active cell sits on the composer's plate; the × has to
				// wear the same background or the slab breaks at the edge.
				cs = cs.Background(inputPlateBG)
			}
			b.WriteString(cs.Render("×"))
		} else {
			b.WriteString(cellStyle.Render(" "))
		}
		// The last column of every cell is registered as its close box, not just
		// the one that happens to be showing an ×: a click must never depend on
		// which frame was drawn when the pointer arrived. clickStrip arms the
		// close only for the tab on screen or the one under the pointer. The hit
		// reaches one column into the cell's trailing space as well: a × is one
		// cell wide, and a target that small — one column out of a strip that
		// closes only to the right of the drawn glyph, until the click map was
		// fixed — is what sent careless clicks onto the next cell. The blank in
		// front of an × nobody aims at a name's trailing space to switch to a tab.
		r.hits = append(r.hits, tabHit{lo: col + cellw - 2, hi: col + cellw, kind: "close", idx: s.idx})
		r.hits = append(r.hits, tabHit{lo: col, hi: col + cellw, kind: "tab", idx: s.idx})
		col += cellw
	}
	plus := " + "
	if col+lipgloss.Width(plus) <= w {
		r.hits = append(r.hits, tabHit{lo: col, hi: col + lipgloss.Width(plus), kind: "new"})
		b.WriteString(tabPlusStyle.Render(plus))
		col += lipgloss.Width(plus)
	}
	if m := r.mention(); m != "" {
		if left := w - col - 1; left > 4 {
			b.WriteString(strings.Repeat(" ", max(0, left-lipgloss.Width(m))) +
				dimStyle.Render(ansi.Truncate(m, left, "…")))
		}
	}
	return ansi.Truncate(b.String(), w, "")
}

// mention is the note parked at the right end of the strip, or nothing once it
// has been up long enough to have been seen.
func (r *tabbedModel) mention() string {
	if r.alert == "" || time.Since(r.alertAt) >= 8*time.Second {
		return ""
	}
	return r.alert
}

// View stacks the strip on the conversation it is showing.
func (r *tabbedModel) View() string {
	cur := r.current()
	if !r.ready || cur == nil || !cur.m.ready {
		return "loading…"
	}
	frame := lipgloss.JoinVertical(lipgloss.Left, r.tabBar(), cur.m.View())
	// No row may fill the terminal's last column. JoinVertical pads every row to
	// the widest one, so the width-1 the chrome aims for is otherwise undone here.
	// A full-width row trips the console's auto-wrap: Windows conhost wraps the
	// cursor the moment the last column is written (no deferred wrap), so the
	// renderer's following newline skips a row and the frame tears — the ghost
	// second "Ask anything..." composer row. Cropping the assembled frame keeps
	// every row one cell short; the transcript already wraps at width-1, so no
	// content is cut, only the plate/rule's rightmost padding cell.
	w := max(1, r.width-1)
	rows := strings.Split(frame, "\n")
	for i, row := range rows {
		rows[i] = ansi.Truncate(row, w, "")
	}
	if r.imeCursor != nil {
		pos := cur.m.caretScreenPos()
		r.imeCursor.setCursor(pos.row, pos.col)
	}
	return strings.Join(rows, "\n")
}

// caretScreenPos returns the 1-based screen row and column of the composer's
// insertion point. macOS Terminal.app anchors its IME candidate window to the
// terminal cursor, so the renderer puts the cursor here instead of on the
// blank last row (see imeCursorWriter).
func (m *fullModel) caretScreenPos() imeCursorPos {
	if !m.ready || !m.textarea.Focused() {
		return imeCursorPos{}
	}
	info := m.textarea.LineInfo()
	// LineInfo walks the wrapped grid of the current logical line: RowOffset is
	// the row within that wrapped line, CharOffset the display width up to the
	// caret (double-width aware). Add the wrapped rows of all preceding logical
	// lines to get the caret's row inside the field.
	lines := strings.Split(m.textarea.Value(), "\n")
	w := max(1, m.textarea.Width())
	taRow := info.RowOffset
	for i := 0; i < m.textarea.Line() && i < len(lines); i++ {
		taRow += max(1, len(wrapRows(lines[i], w)))
	}
	if taRow < 0 || taRow >= m.composerHeight() {
		return imeCursorPos{}
	}
	// The textarea's own viewport scrolls once its content exceeds its height;
	// the caret sits at the visible row, which is what the frame drew.
	taRow -= max(0, m.textarea.Line()-m.textarea.Height())
	if taRow < 0 || taRow >= m.composerHeight() {
		return imeCursorPos{}
	}
	prefix := 3 // slab padding + "   " on continuation rows
	if taRow == 0 {
		prefix = 4 // slab padding + ">_" + one-cell gap
	}
	row := barRows + m.composerFieldTop + taRow
	col := 1 + prefix + info.CharOffset
	if row < 1 || col < 1 || row > m.height || col > m.width {
		return imeCursorPos{}
	}
	return imeCursorPos{row: row, col: col}
}

// shutdown releases what every tab was watching. The runs themselves are the
// sessions' business: they finish and are written down either way.
func (r *tabbedModel) shutdown() {
	for _, h := range r.tabs {
		h.m.detach()
	}
}

// tabLabels lists what the strip shows, left to right. Tests read this instead
// of scraping the frame.
func (r *tabbedModel) tabLabels() []string {
	out := make([]string, 0, len(r.tabs))
	for _, h := range r.tabs {
		out = append(out, h.m.tabLabel())
	}
	return out
}

// hitFor returns the first clickable cell covering a column: the tests map a
// click without knowing how wide a rendered tab is.
func (r *tabbedModel) hitFor(x int) (kind string, idx int) {
	for _, h := range r.hits {
		if x >= h.lo && x < h.hi {
			return h.kind, h.idx
		}
	}
	return "", -1
}
