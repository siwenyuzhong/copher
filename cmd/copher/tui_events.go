package main

import (
	"context"
	"copher/internal/core"
	"copher/internal/event"
	"copher/internal/quest"
	"copher/internal/session"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type streamMsg struct {
	sid  string
	segs []turnSeg
}
type turnDoneMsg struct {
	errMsg string
	usage  core.Usage
	// segs is the watcher's ordered, full-fidelity activity trail. Each
	// reasoning segment keeps the complete text (no truncation) so it can be
	// collapsed later; it wins over the throttled streaming buffer so fast
	// turns (faster than the flush ticker) never lose their reply.
	segs []turnSeg
	sid  string
}
type permMsg struct {
	req core.PermissionRequest
	sid string
}

// relayPermMsg says, from the parent's watcher, that a child session is parked
// on an approval the person can answer right here. sid is the parent (the tab
// that owns this watcher), childSID the session holding the request. It cannot
// travel as a permMsg: the tab router sends permMsg to the tab showing msg.sid,
// and no tab is showing the child.
type relayPermMsg struct {
	sid       string
	childSID  string
	agent     string
	requestID string
}

// relayPermResolvedMsg says the child's wait ended — answered elsewhere, timed
// out, or cascade-rejected — so the parent re-checks before keeping the panel up.
type relayPermResolvedMsg struct {
	sid      string
	childSID string
}

// termDoneMsg reports the result of one terminal-mode command back to the
// Update thread from the goroutine that ran it. seq names the run: a
// preempted command's late completion must not touch the new run's state.
type termDoneMsg struct {
	seq   int
	cmd   string
	out   string
	code  int
	ms    int64
	trunc bool
	// note replaces the exit-code label when the run ended by our hand:
	// 已终止 (Esc) or 超时 (the shared shell timeout).
	note string
}

// termTickMsg asks for one live-output refresh of a still-running command.
// The chain stops by itself: seq stops matching as soon as the run is
// replaced or has landed.
type termTickMsg struct{ seq int }

func termTick(seq int) tea.Cmd {
	return tea.Tick(300*time.Millisecond, func(t time.Time) tea.Msg { return termTickMsg{seq: seq} })
}

// formMsg carries a question-tool form the runtime is waiting on.
type formMsg struct {
	form core.Form
	sid  string
}

// compactMsg reports context compaction state. active=true when the runtime
// started summarizing the conversation, false when the summary landed. tokens is
// how big the transcript being summarized is (0 when the runtime did not say),
// and on the completion it is the summary's own size.
// n and kept are the message counts the start event reports; occ and window are
// what the context holds afterwards and the model's window on the completion, so
// the footer gauge can be corrected on the spot instead of waiting for a request
// that may not come until the next turn. failed marks a completion that closes a
// fold which did not land: the bar has to stop, but there is no summary to show.
type compactMsg struct {
	active bool
	failed bool
	tokens int
	n      int
	kept   int
	occ    int
	window int
	sid    string
}

// compactMsgFromEvent decodes a compaction event's payload into the message the
// UI loop takes. The event arrives as a Go map inside this process and as JSON
// after a reload, so both shapes are read. sid names the conversation being
// compacted: with several open, the progress row belongs to that tab alone.
func compactMsgFromEvent(data any, active bool, sid string) compactMsg {
	msg := compactMsg{active: active, sid: sid}
	d, _ := data.(map[string]any)
	msg.tokens, _ = d["tokens"].(int)
	if active {
		msg.n, _ = d["messages"].(int)
		msg.kept, _ = d["kept"].(int)
		return msg
	}
	msg.occ, _ = d["contextTokens"].(int)
	msg.window, _ = d["window"].(int)
	msg.failed, _ = d["failed"].(bool)
	return msg
}

// noticeMsg is a system status line injected mid-turn (e.g. context compaction).
type noticeMsg struct {
	text string
	sid  string
}

// compactEndMsg closes a compaction row that is not going to hear about itself
// again: the run that owned it is over, and no summary ever landed. text is what
// the row says instead of the bar; an empty one keeps the neutral wording.
type compactEndMsg struct {
	text string
	sid  string
}

// taskMsg is one created or revised todo item. It repaints the task panel and
// touches nothing else: the transcript is not rebuilt, because the panel lives
// outside the viewport.
type taskMsg struct {
	task core.Task
	sid  string
}

// titleMsg is a conversation's title as the session now stores it. The strip
// labels tabs with it, so a title the model wrote after the first prompt has to
// reach the tab that owns the session.
type titleMsg struct {
	sid   string
	title string
}

// usageMsg is the engine's own reading of the session's usage, forwarded while a
// turn is still running. It carries the same struct the end of a turn hands
// over — accumulated spend plus the occupancy of the newest request — and it is
// a separate message because the gauge cannot wait for the answer: a long turn
// fills the window at step boundaries, and the fold that answers for it fires
// there, so a footer that only moves when the turn ends reports yesterday's
// window while the transcript says 正在压缩上下文.
type usageMsg struct {
	sid   string
	usage core.Usage
}

// sessionStatusMsg carries the session's durable status — the actor's own answer
// to "is work in flight". The tab's busy flag is a mirror of it, and the mirror
// is what Esc and the composer read, so it has to follow the session rather than
// the last turn this page happened to watch. A queued prompt picked up after the
// turn it watched ended, a quest round, a fired job or a compaction all start and
// end work without this tab's startTurn, and a mirror that misses any of them
// leaves Esc pressing a key that reaches nobody.
type sessionStatusMsg struct {
	sid  string
	busy bool
}

// taskFromEvent decodes a task.updated payload. The same event arrives as a Go
// value inside this process and as a JSON object after a reload, so it is read
// through JSON either way instead of asserting on one shape.
func taskFromEvent(data any) (core.Task, bool) {
	if data == nil {
		return core.Task{}, false
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return core.Task{}, false
	}
	var payload struct {
		Task core.Task `json:"task"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Task.ID == "" {
		return core.Task{}, false
	}
	return payload.Task, true
}

// mergeTask puts one task into the cache, keeping list order.
func mergeTask(in []core.Task, t core.Task) []core.Task {
	for i, cur := range in {
		if cur.ID == t.ID {
			in[i] = t
			return in
		}
	}
	in = append(in, t)
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Position != in[j].Position {
			return in[i].Position < in[j].Position
		}
		return in[i].ID < in[j].ID
	})
	return in
}

// noticeBlockMsg is a durable notice that arrives outside a turn, such as a
// background subagent finishing minutes after the answer it was started in.
type noticeBlockMsg struct {
	level string
	title string
	body  string
	sid   string
}

// pendingMsg says the session's holding area changed: a steer was handed to the
// running turn, a prompt joined the queue behind it, or one of them was read.
// It carries nothing but the session, because the actor's own lists are the
// truth and this frame has to reread them rather than tally which promptID went
// where — a bulk injection names several at once, and getting one of them wrong
// leaves a wait on screen that already ended.
type pendingMsg struct {
	sid string
}

// observedMsg says a turn running in another process wrote new progress. This page
// is watching, not running, so the transcript is rebuilt from the actor's snapshot
// rather than appended to a live trail. It is throttled at the source.
type observedMsg struct {
	sid string
}

// questEndMsg is the outer loop's own report: it stopped, and this is what the judge
// said when it did. The tab needs it because a quest is not a turn — the interface is
// free the whole time it runs, so nothing else would tell the user where it ended.
type questEndMsg struct {
	res *quest.Result
	err error
	sid string
}

// watchIdle keeps a subscription alive between turns. Notices carrying a body, todo
// updates, the compaction progress and anything the runtime is waiting on are
// forwarded; the rest belongs to the turn watcher, which has the full timeline.
// Without this the result of a background subagent would be emitted into an empty bus
// the moment the turn ended, a task revised outside a turn would leave a stale panel,
// and a /compact on an idle session would run with nothing on screen to show it.
func watchIdle(prog msgSink, act *session.Actor, sub *event.Sub) {
	defer act.Unsubscribe(sub)
	sid := act.ID()
	lastObserved := time.Time{}
	for ev := range sub.C {
		// Anything the runtime is blocked on has to reach the screen from here too:
		// a turn this page did not start — a quest round, a fired job — never arms the
		// turn watcher, so an approval or a question it raises would sit unanswered
		// until the runtime gave up on it.
		switch ev.Type {
		case core.EvPermissionRequested:
			if req, ok := ev.Data.(core.PermissionRequest); ok {
				prog.Send(permMsg{req: req, sid: sid})
			}
		case core.EvFormCreated:
			switch f := ev.Data.(type) {
			case *core.Form:
				if f != nil {
					prog.Send(formMsg{form: *f, sid: sid})
				}
			case core.Form:
				prog.Send(formMsg{form: f, sid: sid})
			}
		case core.EvInboxSteered, core.EvInboxEnqueued, core.EvInboxConsumed, core.EvInboxInjected, core.EvSteerForced:
			// The waiting area. A steer lives in neither the transcript nor the
			// queue the user can see: it is handed to the turn already running and
			// sits in the actor until the next step boundary reads it, so without
			// this the interjection leaves no trace at all until the answer comes.
			prog.Send(pendingMsg{sid: sid})
			if ev.Type == core.EvSteerForced {
				// Being cut short for a message is the news a person is waiting
				// for, and the panel above the input says it only for as long as
				// the wait lasts.
				prog.Send(noticeMsg{text: "⟶ " + steerForcedNote(ev.Data), sid: sid})
			}
		}
		if ev.Type == core.EvTaskUpdated {
			if t, ok := taskFromEvent(ev.Data); ok {
				prog.Send(taskMsg{task: t, sid: sid})
			}
			continue
		}
		if ev.Type == core.EvSessionUpdated {
			// The title is what a tab is named in the strip, and it lands a
			// moment after the first prompt: the run that made it may already be
			// a conversation the user is not looking at.
			if t := titleFromEvent(ev.Data); t != "" {
				prog.Send(titleMsg{sid: sid, title: t})
			}
			// The same payload carries the usage, which is what the context gauge
			// and the spend are read from: a session worked on from another tab, a
			// quest round or a fired job moves its window without this page ever
			// starting the turn.
			if u, ok := usageFromEvent(ev.Data); ok {
				prog.Send(usageMsg{usage: u, sid: sid})
			}
			// And the status, which is the only report of work this page did not
			// start. A busy tab refuses to send a plain prompt and turns the next
			// Enter into a steer; one that thinks it is idle starts a turn nobody
			// can see. Both answers have to come from the session, not from the
			// turn watcher that may not exist.
			if st, ok := statusFromEvent(ev.Data); ok {
				prog.Send(sessionStatusMsg{sid: sid, busy: st == core.StatusRunning || st == core.StatusWaiting})
			}
			continue
		}
		if ev.Type == core.EvMessageUpdated {
			// A turn running in another process checkpoints its progress to the
			// durable log about once a second; the observer relays it here. Refresh
			// the watching page, but no faster than the rebuild is worth.
			if act.Observing() && time.Since(lastObserved) >= 1200*time.Millisecond {
				lastObserved = time.Now()
				prog.Send(observedMsg{sid: sid})
			}
			continue
		}
		if ev.Type == core.EvCompactionStarted || ev.Type == core.EvCompactionCompleted {
			prog.Send(compactMsgFromEvent(ev.Data, ev.Type == core.EvCompactionStarted, sid))
			continue
		}
		// A run that ends without a summary still has to stop the progress row it
		// left behind — which is what happens to a /compact whose summarizer
		// fails, since no completion event is ever emitted for it. Both branches
		// say only that the compaction did not land: the error itself belongs to
		// whichever watcher owns the turn that failed, if there is one.
		if ev.Type == core.EvTurnFailed {
			prog.Send(compactEndMsg{text: "上下文压缩未完成", sid: sid})
			continue
		}
		if ev.Type == core.EvSessionIdle {
			prog.Send(compactEndMsg{sid: sid})
			continue
		}
		if ev.Type != core.EvNotice {
			continue
		}
		d, _ := ev.Data.(map[string]any)
		body, _ := d["body"].(string)
		if body == "" {
			continue
		}
		title, _ := d["title"].(string)
		if title == "" {
			title, _ = d["message"].(string)
		}
		level, _ := d["level"].(string)
		prog.Send(noticeBlockMsg{level: level, title: title, body: body, sid: sid})
	}
}

// titleFromEvent reads a session.updated payload's title. The event arrives as a
// Go struct inside this process and as JSON after a reload, so both shapes work.
func titleFromEvent(data any) string {
	raw, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	var payload struct {
		Title string `json:"title"`
		ID    string `json:"id"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Title)
}

// usageFromEvent decodes the usage a session.updated payload carries — the same
// struct the end of a turn hands over. It arrives as a Go value inside this
// process and as JSON after a reload, so it is read through JSON either way, and
// an all-zero usage is refused: a payload with nothing spent has nothing to
// correct, and the gauge would rather keep the reading it has.
func usageFromEvent(data any) (core.Usage, bool) {
	if data == nil {
		return core.Usage{}, false
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return core.Usage{}, false
	}
	var payload struct {
		Usage core.Usage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return core.Usage{}, false
	}
	u := payload.Usage
	return u, u.Input+u.Output+u.ContextTokens > 0
}

// statusFromEvent reads the status a session.updated payload carries. Like the
// title and the usage beside it, the payload arrives as a Go value inside this
// process and as JSON after a reload, so both shapes are read through JSON.
func statusFromEvent(data any) (string, bool) {
	if data == nil {
		return "", false
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return "", false
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Status == "" {
		return "", false
	}
	return payload.Status, true
}

// steerForcedNote says how long an interjection went unread before the turn was
// cut to read it. Like every payload that reaches an interface it arrives as a
// Go value inside this process and as JSON after a reload, so both are read.
func steerForcedNote(data any) string {
	raw, err := json.Marshal(data)
	if err != nil {
		return "插话已强制采纳"
	}
	var payload struct {
		WaitedMS int64 `json:"waitedMS"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.WaitedMS <= 0 {
		return "插话已强制采纳"
	}
	waited := time.Duration(payload.WaitedMS) * time.Millisecond
	return fmt.Sprintf("插话已强制采纳（等了 %s）", waited.Round(time.Second))
}

// watchSession (re)attaches the idle watcher to the session on screen.
func (m *fullModel) watchSession() {
	if m.idleSub != nil {
		m.idleAct.Unsubscribe(m.idleSub)
		m.idleSub, m.idleAct = nil, nil
	}
	if m.prog == nil {
		return
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		return
	}
	// A tab opened mid-run subscribes from the head of the bus and would hear
	// nothing until the run ended. The session record is where the run already
	// says it is running, so the mirror starts from it instead of from idle.
	meta := act.Meta()
	m.title = meta.Title
	m.busy = meta.Status == core.StatusRunning || meta.Status == core.StatusWaiting
	if m.busy && m.turnStart.IsZero() {
		m.turnStart = time.Now()
	}
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		return
	}
	m.idleSub, m.idleAct = sub, act
	go watchIdle(m.prog, act, sub)
}

// tickMsg drives the busy-state spinner in the hint line.
type tickMsg time.Time

func spinTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// dragScrollMsg keeps pulling the transcript while a drag is held on the edge of
// its window. A pointer pressed against the terminal's own border stops sending
// motion events, so without this the rows past the edge stayed out of reach.
type dragScrollMsg time.Time

func dragScrollTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return dragScrollMsg(t) })
}

// tb is one block of the visible transcript. Most blocks store their final,
// already-styled body text verbatim; reasoning blocks store the raw thinking
// so they can be collapsed (open=false) or expanded on demand.
