package main

import (
	"context"
	"copher/internal/session"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func (m *fullModel) switchToSession(sid, label string) {
	if m.tabs != nil {
		m.tabs.openSession(sid, label)
		return
	}
	if m.busy {
		m.note("回合进行中 — 先按 Esc 中断再切换")
		return
	}
	m.loadSession(sid, label)
}

// hoistPending raises whatever this session is parked on into the new screen.
// A session parked on a person has to be answerable the moment it is opened.
// The request was emitted before this tab subscribed, so nothing arrives to
// raise the panel: opening the session would show a transcript that simply
// stops, and the wait would go on with the answer nobody can hand over. This
// is the door a subagent's approval walks out through, and every entry point
// that builds a screen for a session (loadSession, addTab's newFullModel) has
// to open it.
func (m *fullModel) hoistPending(act *session.Actor) {
	if act == nil {
		return
	}
	if reqs := act.PendingPermissions(); len(reqs) > 0 {
		req := reqs[len(reqs)-1]
		if m.pendingPerm == nil {
			m.pendingPerm = &req
			m.permSel = 0
		}
	} else if forms := act.PendingForms(); len(forms) > 0 && m.form == nil {
		m.form = &formState{form: forms[len(forms)-1], answers: map[string]any{}}
	}
}

// loadSession replaces this tab's conversation with another one's, rebuilding
// the transcript from what the session has persisted.
func (m *fullModel) loadSession(sid, label string) {
	act, err := m.app.Sessions.Get(context.Background(), sid)
	if err != nil {
		m.push(errStyle.Render("error: " + err.Error()))
		return
	}
	meta := act.Meta()
	m.sid = meta.ID
	m.title = meta.Title
	m.agent = meta.Agent
	m.model = meta.Model
	m.mode = modeOr(meta.Mode)
	m.usage = meta.Usage
	m.watchSession()

	m.loadHistory(act)
	m.hoistPending(act)
	m.note("switched to session: " + label)
	m.stickBottom = true
	m.render()
}

// tabLabel names the conversation in the strip. A session that has never been
// asked anything has no title, and neither has a tab whose row is still
// deferred: both are a new conversation as far as the user is concerned.
func (m *fullModel) tabLabel() string {
	if t := strings.TrimSpace(m.title); t != "" {
		return oneLine(t, tabTitleRunes)
	}
	if m.sid == "" {
		return "新会话"
	}
	return "会话 " + shortSID(m.sid)
}

// shortSID is the tail of a session id, which is all the strip has room for.
func shortSID(sid string) string {
	if i := strings.LastIndex(sid, "_"); i >= 0 && len(sid)-i >= 6 {
		return sid[len(sid)-6:]
	}
	if len(sid) > 8 {
		return sid[len(sid)-8:]
	}
	return sid
}

// detach releases what this tab was watching. The conversation itself keeps
// running: closing a tab has never been an interrupt, and the answer is written
// to the store whether or not anybody is left to read it here.
func (m *fullModel) detach() {
	if m.idleSub != nil && m.idleAct != nil {
		m.idleAct.Unsubscribe(m.idleSub)
		m.idleSub, m.idleAct = nil, nil
	}
	// A raw shell command the user typed into this tab has no screen left to
	// report to, so it goes with it. A model turn is different: it belongs to the
	// session and finishes on its own.
	if m.termCancel != nil {
		m.termCancel()
		m.termCancel = nil
	}
	m.termRun = false
}

// histPageSize is how many transcript blocks a loaded session starts with. The
// number bounds the first frame, not the history: render turns every block it is
// given into rows, so opening a session of a thousand turns would re-wrap all of
// them to show a screenful. Blocks are one per reasoning part, per answer, and
// per tool call, so this is a handful of turns — which is where the reader is
// when they open a session. The older ones come in when they ask.
const histPageSize = 200

// loadHistory rebuilds the transcript from a session's persisted messages,
// preserving reasoning (collapsed) so nothing silently disappears on startup
// or when switching sessions. Only the newest page of blocks is built here; the
// rest stays in histMsgs until the reader scrolls back into it.
func (m *fullModel) loadHistory(act *session.Actor) {
	m.blockMemo = nil // every block is about to be replaced
	// The rebuilt transcript numbers its rows from scratch, so a highlight
	// held from the previous conversation would land on other text.
	m.clearSel()
	m.title = act.Meta().Title
	// The rebuilt transcript numbers its rows from scratch, so a compaction row
	// remembered from the previous session would point at whatever block happens
	// to sit at that index now.
	m.compactBlock = -1
	msgs := act.Messages()
	// The file tally follows the conversation on screen, so a session
	// switch or a start rebuilds it from this actor's messages — and from the
	// delegated children, which is where most of the reading happens.
	m.refreshFileStats(msgs)
	// A turn's wall time is only visible across its messages: the per-call
	// stamps pair the question with the turn's last completion. Durations are
	// taken from the whole history rather than the page, because a turn's last
	// completion is frequently the message the window starts at.
	m.histMsgs = msgs
	m.histDurs = turnDurations(msgs)
	m.histConcl = turnConclusions(msgs, m.histDurs)
	m.histOld = len(msgs)
	m.histMarker = -1
	page, more := m.takeOlderPage()
	var blocks []tb
	if more {
		m.histMarker = 0
		blocks = append(blocks, m.histRow())
	}
	blocks = append(blocks, page...)
	m.messages = blocks
	m.watchTail = nil
	// The waiting area belongs to the conversation on screen, so it is taken
	// from this actor in the same breath as the transcript: a switch that left
	// the previous session's interjections cached would keep counting a wait
	// somebody was never in.
	m.pendSteers, m.pendQueue = act.Steers(), act.Inbox()
	// The panel reads from the cache, and a session switch has to fill it in one
	// go; live updates then arrive as task.updated events.
	m.tasks = nil
	m.refreshTasks()
}

// takeOlderPage turns one page of the messages above the loaded window into
// blocks, oldest first, and moves the boundary. It says whether any older
// messages are left, which is what the marker row and loadOlder both count on.
func (m *fullModel) takeOlderPage() ([]tb, bool) {
	// The page is built newest-first and then stitched back, because the
	// messages arrive from the boundary upwards while the transcript reads
	// downwards. One message can be several blocks, so a page can overshoot the
	// size by a turn: that is the unit a reader scrolls in, not a line count.
	var pages [][]tb
	n := 0
	i := m.histOld
	for i > 0 && n < histPageSize {
		msg := m.histMsgs[i-1]
		// The concluding message of a tool-using turn carries the whole turn's
		// step count and wall time, so its card reads like the live trail's;
		// every other message keeps its own header duration and no frame.
		dur, tools := m.histDurs[msg.ID], 0
		if c, ok := m.histConcl[msg.ID]; ok {
			dur, tools = c.dur, c.tools
		}
		bs := blocksFromMessage(msg, m.expandReason, dur, m.width, tools)
		pages = append(pages, bs)
		n += len(bs)
		i--
	}
	out := make([]tb, 0, n)
	for j := len(pages) - 1; j >= 0; j-- {
		out = append(out, pages[j]...)
	}
	m.histOld = i
	return out, i > 0
}

// histRow is the line that says history exists above this page. It is a
// transcript block rather than a notice because it belongs to the conversation
// and to the scroll: a hint row would expire, and the fact that the oldest turn
// of a session is not yet on screen does not stop being true in six seconds.
func (m *fullModel) histRow() tb {
	return tb{body: dimStyle.Render(fmt.Sprintf("— 更早还有 %d 条消息 · PgUp 或滚轮向上加载 —", m.histOld))}
}

// loadOlder pulls the next page of history onto the top of the transcript and
// keeps the reader where they were: the line at the top of the window before the
// page came in is still at the top after, so a scroll that reaches the past does
// not move the present out from under them. Every field that addresses a block
// by number has to follow the shift — the rows the compaction progress and a
// live terminal command are drawn into are the two that are still being written
// to from below, and a page that lands above them without telling them is a
// progress bar that starts updating somebody else's turn.
func (m *fullModel) loadOlder() bool {
	if m.histOld <= 0 {
		return false
	}
	page, more := m.takeOlderPage()
	if len(page) == 0 {
		return false
	}
	// The marker is the transcript's first row while older messages remain, so
	// dropping the old one is a question of whether one is there at all, not of
	// re-finding it.
	wasMarked := m.histMarker >= 0
	if wasMarked {
		m.messages = m.messages[1:]
		m.histMarker = -1
	}
	m.messages = append(page, m.messages...)
	shift := len(page)
	if more {
		m.messages = append([]tb{m.histRow()}, m.messages...)
		m.histMarker = 0
		shift++
	}
	if wasMarked {
		shift--
	}
	if m.compactBlock >= 0 {
		m.compactBlock += shift
	}
	if m.termBlock >= 0 {
		m.termBlock += shift
	}
	// Prepending invalidates every remembered position: the memo is indexed by
	// block, and an entry that has slid four hundred places is not the block it
	// was made for. Rebuilding it is the point — a page is a user action, not a
	// stream chunk, and it is the same one-time wrap the first frame already pays.
	m.blockMemo = nil
	// The page landed above the rows a held highlight was counted in.
	m.clearSel()
	// What was on screen ends up just below the new page: the reader asked for
	// older content, so older content is what fills the screen, and the block they
	// were looking at begins on the first row past its bottom edge instead of
	// being pushed a page further down. The offset is read off the rendered
	// ranges rather than counted out, because a block's row count is exactly what
	// an arithmetic guess gets wrong — the marker, for one, is not one line.
	firstOld := len(page)
	if more {
		firstOld++ // the marker row sits above the page it is pointing at
	}
	m.stickBottom = false
	m.render()
	if start, ok := m.blockStart(firstOld); ok {
		m.viewport.SetYOffset(max(0, start-m.viewport.Height))
	}
	m.stickBottom = m.viewport.AtBottom()
	return true
}

// blockStart is the content line a transcript block begins on.
func (m *fullModel) blockStart(idx int) (int, bool) {
	for _, r := range m.ranges {
		if r.idx == idx {
			return r.start, true
		}
	}
	return 0, false
}

// push appends a plain (non-reasoning) transcript block.
//
// It repaints because pushing is how a slash command reports back: the viewport
// text is only rebuilt here, so without the render the new line would stay
// invisible until some unrelated event happened to draw a frame.
func (m *fullModel) push(s string) {
	m.messages = append(m.messages, tb{body: s})
	m.render()
}

// statusNotice is a one-line notice shown in the hint row for a few seconds,
// then repainted away by the status tick it schedules.
type statusNotice struct {
	text string
	at   time.Time
}

// note shows a one-line system notice in the hint row. Command feedback
// belongs there, not in the transcript: pushed between turns it reads like
// conversation and pushes real content out of view.
// echoTurn is what the transcript shows for a message about to be sent: the text
// plus one line per attachment, because a picture has nothing else to say.
// renderUserTurn paints one submitted user turn as a single grey slab:
// ">_ " in the plate's own ink, then the user's own words in the same ink. The
// marker and the words share one colour and one background so the slab reads
// as one block against the thought and answer below it. The width is capped
// like every other transcript row so a long message wraps inside the plate,
// not past the terminal edge.
func renderUserTurn(body string) string {
	plate := userPlate.Width(max(20, transcriptWidth))
	mark := lipgloss.NewStyle().Foreground(userPlateInk).Bold(true).Render(">_")
	out := plate.Render(mark + " " + body)
	// The marker's own reset wipes the plate's background for everything that
	// follows it. Put the slab's ink back after every reset so the marker and
	// the words sit on the same unbroken grey board.
	seq := userPlateInkSeq()
	if seq != "" {
		out = strings.ReplaceAll(out, "\x1b[0m", "\x1b[0m"+seq)
		out = strings.TrimSuffix(out, "\x1b[0m"+seq)
	}
	return out
}

// userPlateInkSeq is the bare SGR (no padding, no text) that paints the user
// plate's background and ink. Read from the live style so a theme or plate
// swap lands on the next frame.
func userPlateInkSeq() string {
	styled := lipgloss.NewStyle().Background(userPlateBG).Render("X")
	if k := strings.Index(styled, "\x1b["); k >= 0 {
		if j := strings.IndexByte(styled[k:], 'm'); j > 0 {
			return styled[k : k+j+1]
		}
	}
	return ""
}

func (m *fullModel) echoTurn(text string) string {
	if len(m.attachments) == 0 {
		return text
	}
	names := make([]string, 0, len(m.attachments))
	for _, a := range m.attachments {
		names = append(names, "📎 "+firstNonEmptyStr(a.Name, a.Path))
	}
	return text + "\n" + strings.Join(names, "\n")
}

// attachArgs takes the paths the user named — one drag-and-drop hands over several
// at once — and holds them for the next message. Nothing is read here: a file the
// model cannot use is reported when the turn reads it, with the reason.
