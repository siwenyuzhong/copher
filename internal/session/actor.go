package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/event"
	"copher/internal/id"
	"copher/internal/policy"
	"copher/internal/store"
	"copher/internal/tool"
	"copher/internal/undo"
)

// ErrBusy is returned when an operation requires an idle session.
var ErrBusy = errors.New("session is busy")

// ErrClosed is returned after a session actor has been stopped.
var ErrClosed = errors.New("session is closed")

type runHandle struct {
	id     string
	cancel context.CancelFunc
}

type pendingPermission struct {
	req core.PermissionRequest
	ch  chan core.Decision
}

type pendingForm struct {
	form core.Form
	ch   chan map[string]any
}

const (
	cmdPrompt      = "prompt"
	cmdRunDone     = "run.done"
	cmdCompactDone = "compact.done"
	cmdStop        = "stop"
	// cmdStartQueued is the nudge a recovered queue needs: the prompts came back
	// from a process that is gone, and nothing will finish a turn to set them off.
	cmdStartQueued = "queue.start"
)

type command struct {
	kind string
	p    core.Prompt
	err  error
	ctx  context.Context
}

// Actor owns one session's state. All mutations happen on its event loop or
// through Host methods, which serialize publishing with a mutex.
type Actor struct {
	id   string
	mgr  *Manager
	ctx  context.Context
	stop context.CancelFunc
	done chan struct{}

	bus *event.Bus

	mu        sync.RWMutex
	meta      core.Session
	messages  []*core.Message
	inbox     []core.Prompt
	steers    []core.Prompt
	queued    int
	seen      map[string]struct{}
	seenList  []string
	pol       *policy.Engine
	pending   map[string]*pendingPermission
	forms     map[string]*pendingForm
	run       *runHandle
	autoTitle bool
	// uiLang is the language the person is viewing in the UI. A steer can change
	// it mid-turn; the engine reads it through LangReader when rebuilding the
	// system prompt so thinking and answers switch with the interface.
	uiLang string
	// turnAskMuted is the conversation's answer to "should this keep going": an
	// "always" buys the rest of the session, so nobody is asked twice for the same
	// thing. It lives here rather than in the approval table because it is not an
	// approval — see ContinueTurn.
	turnAskMuted bool
	idle         chan struct{}
	stateCh      chan struct{}
	// steerWake is the running turn's ear for steering: closed by a wakeSteerLocked
	// on every steer, replaced so the next waiter arms on the next event.
	steerWake chan struct{}
	// steerForceNow is closed while a 「立即」 force is pending and replaced when
	// the steers are taken (TakeSteers). Unlike steerWake it stays closed until
	// consumed, so a watchdog arming after the request still sees the force.
	steerForceNow    chan struct{}
	steerForceClosed bool
	// interrupted marks a turn the user explicitly stopped. finishRun must not
	// re-queue prompts behind such a turn: the user chose to end the turn, so
	// anything still waiting for its own turn was implicitly abandoned, not
	// carried over. A fresh Prompt clears the flag and starts a new turn.
	interrupted bool
	closed      bool
	lastUsed    time.Time
	// observing is true while this actor watches a turn another process runs. It
	// reconciles nothing and refuses mutations; see own.go.
	observing bool
	// ownStop ends the claim heartbeat when the turn this process runs finishes.
	ownStop chan struct{}

	pubMu sync.Mutex
	seq   uint64
	// 压缩进度的内存快照：compaction.progress 是 ephemeral 事件，切走会话后 SSE
	// 断开、重连只能从游标续读新事件；把最近一次读数留在 actor 上，切回来时
	// 通过 /compaction 补上，进度条才不会归零。completed 时清掉。
	compactionMu      sync.RWMutex
	compactionStarted time.Time
	compactionLast    map[string]any

	// msgHashes remembers, per message id, the content hash of the snapshot that was
	// last published. Engine code calls UpdateMessage at every structural boundary of
	// a step — each tool start, each state migration — and each call used to push the
	// whole message again: every part, every reasoning block, every tool result. On a
	// long turn that is the same 30–100 KB snapshot re-sent hundreds of times, and a
	// client reading the stream spends the turn parsing bytes it already has. A
	// snapshot whose content did not change says nothing, so it is not sent; the
	// fine-grained delta events carry what actually moved.
	msgHashes map[string]string

	// 流式快照落盘限频：persistAt 记每条消息最近一次持久化的时刻，persistDirty
	// 是被限流窗口扣住、待 flush 写盘的消息 id，persistTimer 单飞那个 flush。
	// 只影响 events 表的写盘密度，wire 广播照旧全量。
	persistAt    map[string]time.Time
	persistDirty map[string]bool
	persistTimer *time.Timer

	mailbox chan command
	wg      sync.WaitGroup
}

func newActor(mgr *Manager, meta core.Session, messages []core.Message, seq uint64, approvals []core.Approval) *Actor {
	ctx, cancel := context.WithCancel(mgr.baseCtx)
	a := &Actor{
		id:            meta.ID,
		mgr:           mgr,
		ctx:           ctx,
		stop:          cancel,
		done:          make(chan struct{}),
		bus:           event.New(mgr.busSize),
		meta:          meta,
		seen:          map[string]struct{}{},
		pending:       map[string]*pendingPermission{},
		forms:         map[string]*pendingForm{},
		mailbox:       make(chan command, 64),
		stateCh:       make(chan struct{}),
		steerWake:     make(chan struct{}),
		steerForceNow: make(chan struct{}),
		lastUsed:      time.Now(),
		seq:           seq,
		msgHashes:     map[string]string{},
	}
	a.pol = buildPolicy(mgr.cfg, meta.Agent, meta.Mode, approvals)
	for i := range messages {
		a.messages = append(a.messages, messages[i].Clone())
	}
	// Seed the hashes with what is already on disk, so reopening a session and
	// updating an untouched message does not look like a change.
	a.msgHashes = make(map[string]string, len(a.messages))
	for _, m := range a.messages {
		a.msgHashes[m.ID] = messageHash(m)
	}
	return a
}

// buildPolicy layers, in order: the defaults, the ASK mode's mutation floor,
// the configured rules, the agent's own rules and finally the mode preset,
// because a later rule wins. That order is what lets a mode widen an agent's
// permissions while `policies` still denies, and what keeps a configured
// allow above the ASK floor.
func buildPolicy(cfg *config.Config, agentName, mode string, approvals []core.Approval) *policy.Engine {
	rules := make([]policy.Rule, 0, len(cfg.Permissions)+8)
	rules = append(rules, policy.Defaults()...)
	rules = append(rules, policy.ModeAsks(mode)...)
	rules = append(rules, cfg.Permissions...)
	if ag, ok := cfg.Agent(agentName); ok {
		rules = append(rules, ag.Permissions...)
	}
	rules = append(rules, policy.Preset(mode)...)
	hard := make([]policy.Rule, 0, len(cfg.Policies)+2)
	hard = append(hard, cfg.Policies...)
	hard = append(hard, policy.PresetPolicies(mode)...)
	pol := policy.New(rules, hard)
	for _, ap := range approvals {
		pol.AddApproval(policy.Rule{Action: ap.Action, Resource: ap.Resource, Effect: policy.Allow})
	}
	return pol
}

func (a *Actor) start() {
	go a.loop()
}

func (a *Actor) loop() {
	defer close(a.done)
	for {
		select {
		case <-a.ctx.Done():
			a.shutdown()
			return
		case c := <-a.mailbox:
			switch c.kind {
			case cmdPrompt:
				a.handlePrompt(c.p)
			case cmdRunDone:
				a.finishRun(c.err)
			case cmdCompactDone:
				a.finishRun(c.err)
			case cmdStop:
				a.shutdown()
				return
			case cmdStartQueued:
				a.startQueued()
			}
		}
	}
}

func (a *Actor) shutdown() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	run := a.run
	a.run = nil
	a.closeIdleLocked()
	pending := a.pending
	a.pending = map[string]*pendingPermission{}
	forms := a.forms
	a.forms = map[string]*pendingForm{}
	a.queued = 0
	a.notifyLocked()
	a.mu.Unlock()

	// Hand the claim back so the next process to load this session does not read a
	// turn this one was running as abandoned.
	a.stopOwnerHeartbeat()
	if run != nil {
		run.cancel()
	}
	for _, p := range pending {
		select {
		case p.ch <- core.DecisionReject:
		default:
		}
	}
	for _, f := range forms {
		select {
		case f.ch <- nil:
		default:
		}
	}
	tool.StopBrowserForSession(a.id)
	a.mgr.reg.remove(a.id)
}

// ID returns the session id.
func (a *Actor) ID() string { return a.id }

// Done is closed when the actor has stopped.
func (a *Actor) Done() <-chan struct{} { return a.done }

// Workdir returns the session working directory.
func (a *Actor) Workdir() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.meta.Location
}

// Meta returns a snapshot of the session record.
func (a *Actor) Meta() core.Session {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.meta
}

// Inbox returns a copy of prompts waiting behind the running turn.
func (a *Actor) Inbox() []core.Prompt {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]core.Prompt, len(a.inbox))
	copy(out, a.inbox)
	return out
}

// Steers returns a copy of the prompts already handed to the running turn. They are
// not waiting for a turn of their own, so they are not in the inbox — but a client
// that reloads has to learn they exist, or the one place that says "插话待读" goes
// silent while the work is still in flight.
func (a *Actor) Steers() []core.Prompt {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]core.Prompt, len(a.steers))
	copy(out, a.steers)
	return out
}

// SteerWake implements core.SteerWatch: every tool that can react to a steer
// arms on the channel it returns, and a steer into the running turn closes it.
func (a *Actor) SteerWake() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.steerWake
}

func (a *Actor) wakeSteerLocked() {
	if a.steerWake != nil {
		close(a.steerWake)
		a.steerWake = make(chan struct{})
	}
}

// SteerForceNow implements core.SteerForcer: the channel is closed while a force
// is pending and replaced when the steers are taken, so a watchdog that arms
// after the request still sees it closed and adopts at once.
func (a *Actor) SteerForceNow() <-chan struct{} {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.steerForceNow
}

// ForceSteer asks the running turn to adopt its waiting steers immediately,
// cutting the step that is ignoring them rather than waiting out the force
// window. It reports whether there was anything to force: no running turn or no
// waiting steer means nothing to do, and the interface only offers the button
// while a steer is pending. The cut itself rides the same watchdog as the timed
// force, so the transcript says 「插话已强制采纳」, not 「已中断」.
func (a *Actor) ForceSteer() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.run == nil || len(a.steers) == 0 {
		return false
	}
	if !a.steerForceClosed {
		close(a.steerForceNow)
		a.steerForceClosed = true
	}
	return true
}

// SetUILanguage and UILanguage carry the interface language across a mid-turn
// steer. SetUILanguage is called from Engine.Run before the steer is consumed.
func (a *Actor) SetUILanguage(lang string) {
	a.mu.Lock()
	a.uiLang = lang
	a.mu.Unlock()
}

func (a *Actor) UILanguage() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.uiLang
}

// TakeSteers removes the prompts handed to the running turn. The engine reads
// them at a step boundary, which is what makes steering an interruption rather
// than a queue.
func (a *Actor) TakeSteers() []core.Prompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.steers
	a.steers = nil
	// The force has been answered: reopen the channel so the next 「立即」 is a
	// fresh request rather than a permanently closed one.
	if a.steerForceClosed {
		a.steerForceNow = make(chan struct{})
		a.steerForceClosed = false
	}
	return out
}

// CancelQueued removes a prompt that has not started yet. Prompts already
// handed to the actor loop or currently running cannot be cancelled this way.
func (a *Actor) CancelQueued(promptID string) bool {
	a.mu.Lock()
	idx := -1
	for i := range a.inbox {
		if a.inbox[i].ID == promptID {
			idx = i
			break
		}
	}
	if idx < 0 {
		a.mu.Unlock()
		return false
	}
	a.inbox = append(a.inbox[:idx], a.inbox[idx+1:]...)
	a.decQueuedLocked()
	a.notifyLocked()
	a.mu.Unlock()
	a.Save(core.EvInboxEnqueued, map[string]any{
		"sessionID": a.id,
		"promptID":  promptID,
		"queued":    a.queueLen(),
		"cancelled": true,
	})
	return true
}

// Messages returns deep copies of all messages.
func (a *Actor) Messages() []*core.Message {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]*core.Message, 0, len(a.messages))
	for _, m := range a.messages {
		out = append(out, m.Clone())
	}
	return out
}

// MessagesPage returns the last `limit` messages, optionally ending just before
// the message with id `before`. It clones only the returned window, so the
// /messages?limit=N path no longer deep-copies the whole transcript first.
// hasMore reports whether anything was left out at the front.
func (a *Actor) MessagesPage(limit int, before string) ([]*core.Message, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	end := len(a.messages)
	if before != "" {
		for i, m := range a.messages {
			if m != nil && m.ID == before {
				end = i
				break
			}
		}
	}
	start := end - limit
	if start < 0 {
		start = 0
	}
	out := make([]*core.Message, 0, end-start)
	for _, m := range a.messages[start:end] {
		out = append(out, m.Clone())
	}
	return out, start > 0
}

// Touch updates the last-used timestamp.
func (a *Actor) Touch() {
	a.mu.Lock()
	a.lastUsed = time.Now()
	a.mu.Unlock()
}

// Prompt accepts a prompt. It returns once the prompt is queued; completion is
// signalled by session.idle events or WaitIdle.
func (a *Actor) Prompt(ctx context.Context, p core.Prompt) error {
	if strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0 {
		return errors.New("prompt text is empty")
	}
	if p.ID == "" {
		p.ID = id.New("prm")
	}
	if err := a.guardForeign(); err != nil {
		return err
	}
	// Count the prompt before enqueuing so WaitIdle cannot observe an idle
	// actor between Prompt returning and the actor starting the turn.
	a.mu.Lock()
	a.queued++
	a.notifyLocked()
	a.mu.Unlock()

	var err error
	select {
	case a.mailbox <- command{kind: cmdPrompt, p: p}:
		a.Touch()
		return nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-a.ctx.Done():
		err = ErrClosed
	}
	a.mu.Lock()
	a.decQueuedLocked()
	a.notifyLocked()
	a.mu.Unlock()
	return err
}

func (a *Actor) decQueuedLocked() {
	if a.queued > 0 {
		a.queued--
	}
}

// markSeenLocked remembers a prompt id that this actor has already taken. The list
// is bounded because a session that runs for a week must not grow a memory of every
// id it was ever handed; the window only has to cover a client retrying its last few.
func (a *Actor) markSeenLocked(promptID string) {
	if promptID == "" {
		return
	}
	if _, dup := a.seen[promptID]; dup {
		return
	}
	a.seen[promptID] = struct{}{}
	a.seenList = append(a.seenList, promptID)
	if len(a.seenList) > 512 {
		delete(a.seen, a.seenList[0])
		a.seenList = a.seenList[1:]
	}
}

// post hands a command to the actor loop. The mailbox is buffered, and a full or
// closed one means this actor is on its way out, which is the answer either way.
func (a *Actor) post(c command) {
	select {
	case a.mailbox <- c:
	case <-a.ctx.Done():
	default:
	}
}

// startQueued sets the head of a queue going. It is what the process that died would
// have done when its turn ended, so a restart does not leave prompts waiting for a
// run that already finished.
func (a *Actor) startQueued() {
	a.mu.Lock()
	// A runner has to exist before a queue is spent: starting a prompt that cannot
	// run would consume it to report a failure, and the user would lose the text.
	// A turn the user stopped leaves its queue abandoned; only a fresh prompt
	// clears interrupted and starts work again.
	if a.closed || a.interrupted || a.run != nil || len(a.inbox) == 0 || a.mgr.agentRunner() == nil {
		a.mu.Unlock()
		return
	}
	next := a.inbox[0]
	a.inbox = a.inbox[1:]
	a.mu.Unlock()
	a.consumeQueued(next)
	a.startRun(next)
}

func (a *Actor) notifyLocked() {
	if a.stateCh != nil {
		close(a.stateCh)
		a.stateCh = make(chan struct{})
	}
}

func (a *Actor) handlePrompt(p core.Prompt) {
	// A prompt made only of @mentions of background skills is not a turn for this
	// session: it is a request to look at work elsewhere. The CLI answers these
	// in the TUI before sending anything; on the desktop the same prompt would
	// otherwise sit in the inbox until the current turn ends, which defeats the
	// whole point (ask about progress while work is running, get an answer now).
	// Check before taking the actor lock: the hook may spawn a child session, and
	// that path can look this actor up again.
	if a.mgr.instantSkillFor(a.ctx, a, p.Text) {
		a.mu.Lock()
		a.decQueuedLocked()
		a.notifyLocked()
		a.mu.Unlock()
		return
	}
	a.mu.Lock()
	if a.closed {
		a.decQueuedLocked()
		a.notifyLocked()
		a.mu.Unlock()
		return
	}
	if _, dup := a.seen[p.ID]; dup {
		a.decQueuedLocked()
		a.notifyLocked()
		a.mu.Unlock()
		return
	}
	a.interrupted = false
	a.markSeenLocked(p.ID)
	title := a.meta.Title
	changed := false
	if title == "" {
		title = makeTitle(p.Text)
		// The placeholder is what a model-generated title may later replace; a
		// session the user already named is left alone.
		a.autoTitle = true
	}
	if title != a.meta.Title {
		a.meta.Title = title
		a.meta.UpdatedAt = time.Now().UTC()
		a.meta.Revision++
		changed = true
	}
	running := a.run != nil
	if running && p.Delivery == "steer" {
		// The running turn reads this one between steps, so it is not a turn
		// waiting behind the current one.
		// The arrival is stamped here, not from the caller's clock: what has to
		// be measured is how long this session has been ignoring a person who
		// already spoke.
		p.ArrivedAt = time.Now().UTC()
		a.steers = append(a.steers, p)
		a.decQueuedLocked()
		a.notifyLocked()
		// And the work in flight hears about it now, not at the next step
		// boundary: a fetch that will be re-planned around this message has
		// no reason to finish.
		a.wakeSteerLocked()
		a.lastUsed = time.Now()
		a.mu.Unlock()
		if changed {
			a.Save(core.EvSessionUpdated, a.Meta())
		}
		a.Save(core.EvInboxSteered, map[string]any{"sessionID": a.id, "promptID": p.ID, "prompt": p})
		return
	}
	if running {
		a.inbox = append(a.inbox, p)
	}
	a.lastUsed = time.Now()
	a.mu.Unlock()

	if changed {
		a.Save(core.EvSessionUpdated, a.Meta())
	}
	if running {
		// The prompt itself travels with the event, because this record is what a
		// restarted process reads to put the queue back: a prompt that was only ever
		// held in memory is otherwise gone, and its id on its own cannot be run again.
		a.Save(core.EvInboxEnqueued, map[string]any{
			"sessionID": a.id, "promptID": p.ID, "queued": a.queueLen(), "prompt": p,
		})
		return
	}
	a.startRun(p)
}

func (a *Actor) queueLen() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.inbox)
}

func makeTitle(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if utf8.RuneCountInString(s) > 60 {
		r := []rune(s)
		s = string(r[:60]) + "…"
	}
	return s
}

func (a *Actor) startRun(p core.Prompt) {
	a.mu.RLock()
	agentName := a.meta.Agent
	a.mu.RUnlock()
	runner := a.mgr.runnerFor(agentName)
	if runner == nil {
		a.mu.Lock()
		a.decQueuedLocked()
		a.notifyLocked()
		a.mu.Unlock()
		a.SetStatus(core.StatusError)
		a.publish(core.EvTurnFailed, map[string]any{"error": "no agent runner configured"}, false)
		a.finishRun(errors.New("no agent runner configured"))
		return
	}
	timeout := a.mgr.cfg.Limits.TurnTimeout
	if timeout <= 0 {
		// The same number config.Defaults writes for limits.turnTimeout. A manager
		// built without a loaded config should not hand out a shorter clock than
		// the documented one, or the first long turn is cut in half by a default
		// nobody configured.
		timeout = 60 * time.Minute
	}
	ctx, cancel := context.WithTimeout(a.ctx, timeout)
	a.mu.Lock()
	if a.closed {
		a.decQueuedLocked()
		a.notifyLocked()
		a.mu.Unlock()
		cancel()
		return
	}
	a.run = &runHandle{id: id.New("run"), cancel: cancel}
	a.idle = make(chan struct{})
	a.decQueuedLocked()
	a.notifyLocked()
	needTitle := a.autoTitle
	a.autoTitle = false
	a.lastUsed = time.Now()
	a.mu.Unlock()

	// Take the cross-process claim before the record says a turn is running, so a
	// second process loading this session sees a live owner rather than an
	// abandoned turn to recover.
	if !a.claimTurn() {
		cancel()
		a.mu.Lock()
		a.run = nil
		a.closeIdleLocked()
		a.notifyLocked()
		a.mu.Unlock()
		a.SetStatus(core.StatusIdle)
		a.publish(core.EvNotice, map[string]any{
			"sessionID": a.id, "level": "warn",
			"text": "this session's turn is running in another process; it was not started here",
		}, true)
		a.Emit(core.EvSessionIdle, map[string]any{"sessionID": a.id})
		return
	}
	a.startOwnerHeartbeat()
	a.SetStatus(core.StatusRunning)
	if needTitle {
		a.maybeTitle(runner, p.Text)
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		err := runner.Run(ctx, a, p)
		cancel()
		select {
		case a.mailbox <- command{kind: cmdRunDone, err: err}:
		case <-a.ctx.Done():
		}
	}()
}

// maybeTitle replaces a session's placeholder title with one a model writes. It
// runs beside the turn because the answer is about the session, not its history,
// and it only overwrites a title nobody has touched in the meantime.
func (a *Actor) maybeTitle(runner core.Runner, text string) {
	t, ok := runner.(core.Titler)
	if !ok {
		return
	}
	placeholder := a.Meta().Title
	model := a.Meta().Model
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		title, err := t.Title(ctx, text, model)
		if err != nil {
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				a.mgr.log.Warn("automatic title failed", "session", a.id, "err", err)
			}
			return
		}
		a.mu.RLock()
		untouched := a.meta.Title == placeholder && !a.closed
		a.mu.RUnlock()
		if untouched {
			a.SetTitle(title)
		}
	}()
}

// steersAndQueue holds prompts removed from an actor under its lock so their
// cancellation records can be written after the lock is released.
type steersAndQueue struct {
	steers []core.Prompt
	inbox  []core.Prompt
}

func (a *Actor) finishRun(err error) {
	a.mu.Lock()
	// Interrupt sets interrupted before it cancels the run, so this reads the
	// user's choice rather than guessing from the error's cause chain.
	interrupted := a.interrupted
	a.run = nil
	a.closeIdleLocked()
	var cancelled steersAndQueue
	if interrupted {
		// The user chose to end this turn. Steers that never got read and prompts
		// that were waiting behind it are abandoned with it; leaving them in the
		// inbox would make the session answer "just a moment later", which is the
		// resurrection the stop button is meant to prevent.
		cancelled.steers = a.steers
		cancelled.inbox = a.inbox
		a.steers = nil
		a.inbox = nil
		a.queued = 0
		a.interrupted = true
	} else if len(a.steers) > 0 {
		// The turn ended before it could read them. They are still prompts, so
		// they rejoin the queue rather than disappearing.
		a.queued += len(a.steers)
		a.inbox = append(a.steers, a.inbox...)
		a.steers = nil
	}
	var next core.Prompt
	hasNext := false
	if len(a.inbox) > 0 {
		next = a.inbox[0]
		a.inbox = a.inbox[1:]
		hasNext = true
	}
	a.lastUsed = time.Now()
	a.notifyLocked()
	a.mu.Unlock()

	// The cancellation records are durable: a restart must not restore the
	// prompts the stop button abandoned. Publish them after the lock so the
	// store write never blocks the actor loop.
	for _, steer := range cancelled.steers {
		a.Save(core.EvInboxEnqueued, map[string]any{
			"sessionID": a.id,
			"promptID":  steer.ID,
			"cancelled": true,
		})
	}
	for _, queued := range cancelled.inbox {
		a.Save(core.EvInboxEnqueued, map[string]any{
			"sessionID": a.id,
			"promptID":  queued.ID,
			"cancelled": true,
		})
	}

	outcome := core.TurnOutcomeCompleted
	status := core.StatusIdle
	if errors.Is(err, context.Canceled) {
		outcome = core.TurnOutcomeCancelled
	} else if err != nil {
		outcome = core.TurnOutcomeFailed
		status = core.StatusError
	}
	a.updateMeta(func(s *core.Session) bool {
		changed := s.Status != status || s.LastTurnOutcome != outcome
		s.Status = status
		s.LastTurnOutcome = outcome
		return changed
	})
	// The turn is over. turn.failed follows because something has to say the turn
	// means "failed" to a client that is not reading the session record, and
	// turn.finished says the same to a client that is. Neither is durable: this
	// function is the one closing the turn, and a copy left in the event log would
	// be replayed to every client that opens the session later as if the turn had
	// just ended. Saying it here, before the settlement write below, also keeps a
	// watchdog for a hung turn from waiting on the store.
	if err != nil && !errors.Is(err, context.Canceled) {
		a.Emit(core.EvTurnFailed, map[string]any{"sessionID": a.id, "error": err.Error()})
	}
	a.Emit(core.EvTurnFinished, map[string]any{"sessionID": a.id, "outcome": outcome})
	// A turn that answered normally closes the steps it left in progress: the
	// final answer is the work those steps described, so leaving them beside an
	// idle session only draws a spinner for nobody. Cancelled, failed and
	// step-limited turns keep their steps open — those are the cases the paused
	// icon exists for.
	//
	// This runs before session.idle rather than after. Clients take "idle" as the
	// moment the turn stopped, and read a step in progress beside it as a step
	// being worked on: with the settlement behind the idle event, every turn ended
	// in a window where the list still showed work in flight after the session said
	// it had stopped. The steps are settled first, so the idle event is the last
	// thing a client hears about this turn.
	if err == nil {
		a.settleTasks()
	}
	a.Emit(core.EvSessionIdle, map[string]any{"sessionID": a.id, "outcome": outcome})
	if hasNext {
		// The claim and its heartbeat carry over to the next turn, so a watching
		// process never sees the session go unclaimed mid-queue.
		a.consumeQueued(next)
		a.startRun(next)
		return
	}
	a.stopOwnerHeartbeat()
}

// settleTasks closes the todo steps a normally finished turn left in progress.
// It runs after the turn's messages are durably written, and every step it
// changes is published so clients see the same list the store now holds. The
// caller runs it before session.idle, so no client ever sees an idle session
// beside a step that still claims to be in flight.
func (a *Actor) settleTasks() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 15*time.Second)
	defer cancel()
	tasks, err := a.mgr.store.ListTasks(ctx, a.id)
	if err != nil {
		return
	}
	var changed []core.Task
	for _, t := range tasks {
		if t.Status != core.TaskDoing {
			continue
		}
		t.Status = core.TaskDone
		t.UpdatedAt = time.Now().UTC()
		if err := a.mgr.store.SaveTask(ctx, t); err != nil {
			continue
		}
		changed = append(changed, t)
	}
	// One event for the whole settlement, not one per step: clients key tasks by
	// id, so a client that receives it twice draws the same list either way — and a
	// client that receives the first one alone has already been told about the
	// second by the time it redraws.
	if len(changed) > 0 {
		a.publish(core.EvTaskUpdated, map[string]any{"sessionID": a.id, "tasks": changed}, true)
		if a.mgr.log != nil {
			a.mgr.log.Info("settled tasks left in progress at turn end", "session", a.id, "tasks", len(changed))
		}
	}
}

// consumeQueued records that the queue handed this prompt to a run. It is the
// difference, for a process that starts over, between a prompt that is still
// waiting and one whose turn already happened.
func (a *Actor) consumeQueued(p core.Prompt) {
	a.Save(core.EvInboxConsumed, map[string]any{"sessionID": a.id, "promptID": p.ID})
}

func (a *Actor) closeIdleLocked() {
	if a.idle != nil {
		close(a.idle)
		a.idle = nil
	}
}

// WaitIdle blocks until the current turn and queued prompts have finished.
func (a *Actor) WaitIdle(ctx context.Context) error {
	for {
		a.mu.RLock()
		run := a.run
		queued := a.queued
		ch := a.stateCh
		a.mu.RUnlock()
		if run == nil && queued == 0 {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		case <-a.ctx.Done():
			return ErrClosed
		}
	}
}

// Interrupt cancels the active turn.
func (a *Actor) Interrupt() bool {
	a.mu.Lock()
	r := a.run
	if r == nil {
		a.mu.Unlock()
		return false
	}
	// Mark the stop before cancelling so finishRun can tell a user's decision
	// from a timeout or a crashed provider, and abandon this turn's queue.
	a.interrupted = true
	a.mu.Unlock()
	r.cancel()
	return true
}

// Idle reports whether no turn is active.
func (a *Actor) Idle() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.run == nil
}

// Compact starts a compaction turn.
func (a *Actor) Compact(ctx context.Context) error {
	if err := a.guardForeign(); err != nil {
		return err
	}
	comp, ok := a.mgr.agentRunner().(core.Compactor)
	if !ok {
		return errors.New("compaction is not supported by this runner")
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return ErrClosed
	}
	if a.run != nil {
		a.mu.Unlock()
		return ErrBusy
	}
	// The fold is work in flight like any turn and gets a cancel handle the
	// session can actually reach. A no-op cancel here is why Esc could not end a
	// /compact whose summarizer stalled: Interrupt reported "requested" and the
	// conversation stayed parked behind a request with no deadline.
	timeout := a.mgr.cfg.Limits.TurnTimeout
	if timeout <= 0 {
		timeout = 60 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	a.run = &runHandle{id: id.New("run"), cancel: cancel}
	a.idle = make(chan struct{})
	a.mu.Unlock()

	if !a.claimTurn() {
		cancel()
		a.mu.Lock()
		a.run = nil
		a.closeIdleLocked()
		a.mu.Unlock()
		return ErrForeignBusy
	}
	a.startOwnerHeartbeat()
	a.SetStatus(core.StatusRunning)
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		err := comp.Compact(runCtx, a)
		cancel()
		select {
		case a.mailbox <- command{kind: cmdCompactDone, err: err}:
		case <-a.ctx.Done():
		}
	}()
	return nil
}

// Stop cancels the actor's context. Done closes when it has exited.
func (a *Actor) Stop() {
	a.stop()
}

// Undo rolls back the files the last journaled turn changed.
func (a *Actor) Undo(ctx context.Context, force bool) (undo.Result, error) {
	return a.revert(ctx, false, force)
}

// Redo re-applies the group Undo rolled back.
func (a *Actor) Redo(ctx context.Context, force bool) (undo.Result, error) {
	return a.revert(ctx, true, force)
}

// revert steps the journal one group in one direction. It only runs while the
// session is idle: reverting files underneath a turn that is still writing them
// would produce a state neither the agent nor the user asked for.
func (a *Actor) revert(ctx context.Context, redo, force bool) (undo.Result, error) {
	if err := a.guardForeign(); err != nil {
		return undo.Result{}, err
	}
	j := a.mgr.Undo()
	if j == nil || !j.Enabled() {
		return undo.Result{}, errors.New("undo is disabled")
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return undo.Result{}, ErrClosed
	}
	if a.run != nil || len(a.inbox) > 0 || len(a.pending) > 0 {
		a.mu.Unlock()
		return undo.Result{}, ErrBusy
	}
	a.mu.Unlock()

	var res undo.Result
	var err error
	if redo {
		res, err = j.Redo(ctx, a.id, force)
	} else {
		res, err = j.Undo(ctx, a.id, force)
	}
	if err != nil {
		return res, err
	}
	typ := core.EvTurnUndone
	if redo {
		typ = core.EvTurnRedone
	}
	a.Save(typ, map[string]any{
		"sessionID": a.id, "turn": res.Turn, "label": res.Label, "files": res.Files,
	})
	a.Touch()
	return res, nil
}

// Evictable reports whether the actor can be unloaded without losing pending
// work or subscribers.
func (a *Actor) Evictable(ttl time.Duration) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.closed || a.run != nil || len(a.inbox) > 0 || len(a.pending) > 0 || len(a.forms) > 0 {
		return false
	}
	if a.bus.Subscribers() > 0 {
		return false
	}
	return time.Since(a.lastUsed) > ttl
}

// Subscribe attaches an SSE subscriber.
func (a *Actor) Subscribe(after uint64) (*event.Sub, []core.Event, bool) {
	return a.bus.Subscribe(after)
}

// SubscribeInternal attaches a relay subscriber that never answers.
func (a *Actor) SubscribeInternal(after uint64) (*event.Sub, []core.Event, bool) {
	return a.bus.SubscribeInternal(after)
}

// Unsubscribe detaches an SSE subscriber.
func (a *Actor) Unsubscribe(s *event.Sub) { a.bus.Unsubscribe(s) }

// BusLast returns the latest published sequence.
func (a *Actor) BusLast() uint64 { return a.bus.Last() }

// PendingPermissions returns unresolved permission requests.
func (a *Actor) PendingPermissions() []core.PermissionRequest {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]core.PermissionRequest, 0, len(a.pending))
	for _, p := range a.pending {
		out = append(out, p.req)
	}
	return out
}

// PendingForms returns unresolved forms.
func (a *Actor) PendingForms() []core.Form {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]core.Form, 0, len(a.forms))
	for _, f := range a.forms {
		out = append(out, f.form)
	}
	return out
}

// ReplyPermission resolves a pending permission request.
func (a *Actor) ReplyPermission(requestID string, d core.Decision) error {
	a.mu.Lock()
	p, ok := a.pending[requestID]
	if !ok {
		a.mu.Unlock()
		return store.ErrNotFound
	}
	delete(a.pending, requestID)
	rejected := []string{}
	if d == core.DecisionReject {
		for id, other := range a.pending {
			delete(a.pending, id)
			rejected = append(rejected, id)
			select {
			case other.ch <- core.DecisionReject:
			default:
			}
		}
	}
	a.mu.Unlock()
	select {
	case p.ch <- d:
	default:
	}
	a.Save(core.EvPermissionReplied, map[string]any{
		"sessionID": a.id, "requestID": requestID, "decision": string(d), "rejected": rejected,
	})
	return nil
}

// ReplyForm resolves a pending form.
func (a *Actor) ReplyForm(formID string, answers map[string]any) error {
	a.mu.Lock()
	f, ok := a.forms[formID]
	if !ok {
		a.mu.Unlock()
		return store.ErrNotFound
	}
	delete(a.forms, formID)
	a.mu.Unlock()
	if answers == nil {
		answers = map[string]any{}
	}
	select {
	case f.ch <- answers:
	default:
	}
	a.Save(core.EvFormReplied, map[string]any{"sessionID": a.id, "formID": formID, "answers": answers})
	return nil
}

// SetStatus updates the durable status.
func (a *Actor) SetStatus(status string) {
	a.updateMeta(func(s *core.Session) bool {
		if s.Status == status {
			return false
		}
		s.Status = status
		return true
	})
}

// markWaiting says in the session's own status that its turn is parked on a person:
// running becomes waiting while a permission request, a form or the plan gate is
// unanswered, and waiting goes back to running when it is answered.
//
// Nothing else did this. A turn blocked on a question was reported as "running",
// which is how a session waiting for you three tabs away became indistinguishable
// from one making progress — and why the only honest reading of "任务被中断了" was that
// something had killed it.
func (a *Actor) markWaiting(waiting bool) {
	a.updateMeta(func(s *core.Session) bool {
		switch {
		case waiting && s.Status == core.StatusRunning:
			s.Status = core.StatusWaiting
		case !waiting && s.Status == core.StatusWaiting:
			s.Status = core.StatusRunning
		default:
			return false
		}
		return true
	})
}

// syncWaiting republishes "this session is sitting on a question" from the two
// pending tables, so two questions asked in one turn do not count each other out:
// the status leaves "waiting" only when the last unanswered one is answered.
func (a *Actor) syncWaiting() {
	a.mu.Lock()
	waiting := len(a.pending) > 0 || len(a.forms) > 0
	a.mu.Unlock()
	a.markWaiting(waiting)
}

// SetTitle updates the title.
func (a *Actor) SetTitle(title string) {
	a.updateMeta(func(s *core.Session) bool {
		if s.Title == title {
			return false
		}
		s.Title = title
		return true
	})
}

// SetLocation changes the working directory for subsequent turns.
func (a *Actor) SetLocation(location string) {
	a.updateMeta(func(s *core.Session) bool {
		if s.Location == location {
			return false
		}
		s.Location = location
		return true
	})
}

// MoveTo changes the working directory only when no turn or queued prompt is
// active, so a running tool batch cannot observe a half-moved session.
func (a *Actor) MoveTo(location string) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return ErrClosed
	}
	if a.run != nil || len(a.inbox) > 0 || a.queued > 0 {
		a.mu.Unlock()
		return ErrBusy
	}
	if a.meta.Location == location {
		a.mu.Unlock()
		return nil
	}
	a.meta.Location = location
	// A session standing in the shared tree again is not confined anywhere but the
	// workspace: the private checkout that used to bound it has been, or is about to
	// be, deleted, and a root that does not exist would leave it unable to write.
	a.meta.SandboxRoot = ""
	a.meta.UpdatedAt = time.Now().UTC()
	a.meta.Revision++
	snap := a.meta
	a.mu.Unlock()
	a.Save(core.EvSessionUpdated, snap)
	return nil
}

// SetProject moves a session to another project on disk: the tenant it lists under
// and whose usage its turns are filed as. A running turn keeps the project it
// started in, so this refuses while one is going and the caller can retry later.
func (a *Actor) SetProject(project string) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return ErrClosed
	}
	if a.run != nil {
		a.mu.Unlock()
		return ErrBusy
	}
	if a.meta.ProjectID == project {
		a.mu.Unlock()
		return nil
	}
	a.meta.ProjectID = project
	a.meta.UpdatedAt = time.Now().UTC()
	a.meta.Revision++
	snap := a.meta
	a.mu.Unlock()
	a.Save(core.EvSessionUpdated, snap)
	return nil
}

// SetModel changes the model for subsequent turns.
func (a *Actor) SetModel(model string) {
	if model == "" {
		return
	}
	a.updateMeta(func(s *core.Session) bool {
		if s.Model == model {
			return false
		}
		s.Model = model
		return true
	})
}

// SetQuest records the outer loop's bookkeeping on the session.
//
// It is a durable write rather than something the runner keeps in memory because a quest
// that ran for an hour in a process that has since exited still has to be able to say
// which round it stopped on, and which spec it was working toward.
func (a *Actor) SetQuest(st core.QuestState) {
	a.updateMeta(func(s *core.Session) bool {
		s.Quest = &st
		return true
	})
}

// SetAgent changes the agent and rebuilds the permission engine.
func (a *Actor) SetAgent(ctx context.Context, agentName string) error {
	ag, ok := a.mgr.cfg.Agent(agentName)
	if !ok || ag.Mode == "internal" {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	approvals, _ := a.mgr.store.ListApprovals(ctx, a.Meta().ProjectID)
	pol := buildPolicy(a.mgr.cfg, agentName, a.Meta().Mode, approvals)

	a.mu.Lock()
	if a.meta.Agent == agentName {
		a.mu.Unlock()
		return nil
	}
	a.pol = pol
	a.meta.Agent = agentName
	// Only a model the config authored for this agent moves the session. Which model
	// to answer with is the user's per-session choice, so an agent that merely has no
	// opinion of its own must leave it alone rather than hand back the global default.
	if ag.Model != "" {
		a.meta.Model = ag.Model
	}
	a.meta.UpdatedAt = time.Now().UTC()
	a.meta.Revision++
	snap := a.meta
	a.mu.Unlock()
	a.Save(core.EvSessionUpdated, snap)
	return nil
}

// SetMode changes the permission mode and rebuilds the permission engine.
//
// Plan is the one mode that is also a persona: the mode alone would still offer the
// model its write tools only to refuse them, so entering it moves the session onto
// the read-only plan agent and leaving it hands the session back to the agent it ran
// before. That decision belongs here rather than in the client, because every way in
// — the TUI's /plan and Shift+Tab, `--plan`, and a PATCH from the desktop window —
// has to mean the same thing. A caller that wants build's tools while the write gate
// still refuses them names the agent explicitly after entering.
func (a *Actor) SetMode(ctx context.Context, mode string) error {
	if !core.ModeValid(mode) {
		return fmt.Errorf("unknown mode %q (want one of %s)", mode, strings.Join(core.Modes, ", "))
	}
	if mode == "" {
		mode = core.ModeDefault
	}
	was := modeOr(a.Meta().Mode)
	if was == mode {
		return nil
	}
	if mode == core.ModePlan {
		// Remembered before the switch, so leaving plan returns to a custom agent
		// rather than to the built-in default.
		prev := a.Meta().Agent
		if err := a.setModeOnly(ctx, mode); err != nil {
			return err
		}
		if _, ok := a.mgr.cfg.Agent(config.AgentPlan); ok && prev != config.AgentPlan {
			a.setPlanReturn(prev)
			if err := a.SetAgent(ctx, config.AgentPlan); err != nil {
				a.mgr.log.Warn("plan agent switch failed", "session", a.id, "err", err)
			}
		}
		return nil
	}
	if err := a.setModeOnly(ctx, mode); err != nil {
		return err
	}
	if was == core.ModePlan {
		back := a.Meta().PlanReturn
		if back == "" || back == config.AgentPlan {
			back = a.mgr.cfg.PlanExitAgent()
		}
		if a.Meta().Agent != back {
			if err := a.SetAgent(ctx, back); err != nil {
				return err
			}
		}
		a.setPlanReturn("")
	}
	return nil
}

// setModeOnly writes the mode and its policy without touching the agent. Entering or
// leaving plan goes through here first, because SetAgent rebuilds the policy from the
// mode already stored.
func (a *Actor) setModeOnly(ctx context.Context, mode string) error {
	approvals, _ := a.mgr.store.ListApprovals(ctx, a.Meta().ProjectID)
	pol := buildPolicy(a.mgr.cfg, a.Meta().Agent, mode, approvals)

	a.mu.Lock()
	if a.meta.Mode == mode {
		a.mu.Unlock()
		return nil
	}
	a.pol = pol
	a.meta.Mode = mode
	a.meta.UpdatedAt = time.Now().UTC()
	a.meta.Revision++
	snap := a.meta
	a.mu.Unlock()
	a.Save(core.EvSessionUpdated, snap)
	return nil
}

// ApprovePlan asks the client to let a finished plan turn start executing.
//
// It deliberately does not go through Ask: the base policy allows anything it has
// no rule for, so a "plan" action would be answered before anyone was asked and
// the gate the user is waiting for would never appear.
func (a *Actor) ApprovePlan(ctx context.Context) (core.Decision, error) {
	a.Save(core.EvPlanProposed, map[string]any{"sessionID": a.id})
	req := a.newRequest("plan", []string{"switch:" + a.mgr.cfg.PlanExitAgent()}, "执行该计划")
	return a.askClient(ctx, req, false)
}

// ContinueTurn asks whether a long turn keeps going. It goes straight to the client
// rather than through Ask because the policy engine allows every action it is not
// told about, so a rule-shaped gate would answer itself before anybody saw the
// question; "always" is remembered here instead of as a project approval because
// what a person agreed to is this conversation's length, not this machine's.
//
// The wait is the same ten minutes every other permission gets, and only while
// somebody could answer: a client watching this session, or the automatic responder a
// headless run installs. Nobody answering is not an answer — the ordinary reason for
// it is that the browser's one event stream is pointed at another session, and a
// turn that ended on that silence read to the user as "新建一个会话把上一个任务打断了".
// With nobody in the room the turn goes on and the gate is asked again at the next
// threshold, so coming back mid-task still gets a say.
func (a *Actor) ContinueTurn(ctx context.Context, reason string) (core.Decision, error) {
	a.mu.Lock()
	muted := a.turnAskMuted
	full := a.meta.Mode == core.ModeFull
	a.mu.Unlock()
	if muted || full {
		return core.DecisionAlways, nil
	}
	if !a.answerable() {
		return core.DecisionOnce, nil
	}
	req := a.newRequest("turn", []string{"continue"}, reason)
	d, err := a.askClient(ctx, req, false)
	if d == core.DecisionAlways {
		a.mu.Lock()
		a.turnAskMuted = true
		a.mu.Unlock()
	}
	return d, err
}

// PreviewGate waits for the user to finish inspecting the finished result of a
// substantive turn. The browser has already been opened by OpenPreview; the
// "验证完毕" button answers the ordinary permission request below.
//
// Like ApprovePlan and ContinueTurn this goes straight to askClient instead of the
// policy engine: the default policy allows unregistered actions, so a rule-shaped
// gate would answer itself before anyone saw the preview. Closing the browser is
// this method's responsibility, on every path, so a parked preview never leaves a
// headless Chrome behind.
func (a *Actor) WaitPreview(ctx context.Context, previewURL string) (core.Decision, error) {
	a.Save(core.EvPreviewOpened, map[string]any{
		"sessionID": a.id,
		"url":       previewURL,
	})
	defer func() {
		tool.StopBrowserForSession(a.id)
		a.Save(core.EvPreviewClosed, map[string]any{"sessionID": a.id})
	}()
	if !a.answerable() {
		return core.DecisionOnce, nil
	}
	req := a.newRequest("preview", []string{previewURL}, "成品预览 · 验证完毕")
	return a.askClient(ctx, req, false)
}

// Plan turns planning on or off. It is SetMode with the target chosen, because
// switching into plan now carries the persona switch with it; keeping a second
// implementation of that here is how the two ways in drifted apart in the first
// place.
func (a *Actor) Plan(ctx context.Context, on bool) error {
	target := core.ModeDefault
	if on {
		target = core.ModePlan
	}
	return a.SetMode(ctx, target)
}

// modeOr normalizes a stored mode: sessions written before modes existed carry an
// empty string, which means the default.
func modeOr(s string) string {
	if s == "" {
		return core.ModeDefault
	}
	return s
}

func (a *Actor) setPlanReturn(agent string) {
	a.updateMeta(func(s *core.Session) bool {
		if s.PlanReturn == agent {
			return false
		}
		s.PlanReturn = agent
		return true
	})
}

// AddUsage accumulates usage.
func (a *Actor) AddUsage(u core.Usage) {
	if u == (core.Usage{}) {
		return
	}
	a.updateMeta(func(s *core.Session) bool {
		s.Usage.Input += u.Input
		s.Usage.Output += u.Output
		s.Usage.CacheRead += u.CacheRead
		s.Usage.CacheWrite += u.CacheWrite
		s.Usage.Cost += u.Cost
		if u.ContextTokens > 0 {
			// Occupancy of the newest request, not another running total.
			s.Usage.ContextTokens = u.ContextTokens
		}
		return true
	})
}

func (a *Actor) updateMeta(fn func(*core.Session) bool) {
	a.mu.Lock()
	if !fn(&a.meta) {
		a.mu.Unlock()
		return
	}
	a.meta.UpdatedAt = time.Now().UTC()
	a.meta.Revision++
	snap := a.meta
	a.mu.Unlock()
	a.Save(core.EvSessionUpdated, snap)
}

// ---------------------------------------------------------------- Host

func (a *Actor) AppendMessage(m *core.Message) {
	if m == nil {
		return
	}
	cp := m.Clone()
	if cp.SessionID == "" {
		cp.SessionID = a.id
	}
	hash := messageHash(cp)
	a.mu.Lock()
	a.messages = append(a.messages, cp)
	// 新消息是一条结构边界：把它从限流窗口里放出来，保证第一条快照必落盘。
	if a.persistDirty != nil {
		delete(a.persistDirty, cp.ID)
	}
	a.mu.Unlock()
	a.rememberHash(cp.ID, hash)
	a.Save(core.EvMessageUpdated, cp)
}

// DeleteMessage withdraws a message from this session. The message leaves the
// in-memory transcript (so the very next turn's request cannot carry it into the
// model's context) and a durable event removes it from the projection, so a
// restart does not bring it back. Returns false when no message had that id.
func (a *Actor) DeleteMessage(messageID string) bool {
	if messageID == "" {
		return false
	}
	a.mu.Lock()
	found := false
	out := a.messages[:0]
	for _, m := range a.messages {
		if m != nil && m.ID == messageID {
			found = true
			continue
		}
		out = append(out, m)
	}
	if found {
		a.messages = out
		delete(a.msgHashes, messageID)
		delete(a.persistDirty, messageID)
		delete(a.persistAt, messageID)
	}
	a.mu.Unlock()
	if !found {
		return false
	}
	a.Save(core.EvMessageDeleted, map[string]any{
		"sessionID": a.id,
		"messageID": messageID,
	})
	return true
}

// UpdateMessage replaces a message and publishes it, unless the snapshot says
// exactly what the last published one already said. The engine calls this at every
// structural boundary of a step, so the check is what keeps a long turn from
// re-sending its whole transcript hundreds of times; see Actor.msgHashes.
//
// Durable writes are throttled separately from the wire. A streaming turn used to
// persist a full snapshot on every delta, and a single wake task grew its event log
// to thirty thousand rows / a hundred-plus megabytes — every later open of that
// session paid for all of them. Live clients still see every snapshot (the wire
// publish is never throttled); the store just keeps only what it needs: at most one
// snapshot per message per window, plus the final one when the message completes.
func (a *Actor) UpdateMessage(m *core.Message) {
	if m == nil {
		return
	}
	cp := m.Clone()
	if cp.SessionID == "" {
		cp.SessionID = a.id
	}
	hash := messageHash(cp)
	a.mu.Lock()
	found := false
	for i, existing := range a.messages {
		if existing.ID == cp.ID {
			a.messages[i] = cp
			found = true
			break
		}
	}
	if !found {
		a.messages = append(a.messages, cp)
	}
	a.mu.Unlock()
	if !a.rememberHash(cp.ID, hash) {
		// Same content as the snapshot already on the wire: nothing moved that a
		// client would draw differently.
		return
	}
	if a.persistSnapshot(cp) {
		a.Save(core.EvMessageUpdated, cp)
		a.mu.Lock()
		if a.persistDirty != nil {
			delete(a.persistDirty, cp.ID)
		}
		a.mu.Unlock()
		return
	}
	// Inside the throttle window: publish to live subscribers without paying for a
	// durable row, and let the flush timer write the newest state shortly after.
	a.Emit(core.EvMessageUpdated, cp)
	a.mu.Lock()
	if a.persistDirty == nil {
		a.persistDirty = map[string]bool{}
	}
	a.persistDirty[cp.ID] = true
	a.mu.Unlock()
	a.schedulePersistFlush()
}

// persistWindow is the minimum spacing between durable snapshots of one message
// during a streaming turn. The flush timer closes the window, so the newest state
// lands within it; a crash inside the window loses at most its length of streamed
// tail, which the recovery path already closes as "interrupted".
const persistWindow = 400 * time.Millisecond

// persistSnapshot decides whether this snapshot is worth a durable row: the first
// one after a quiet stretch, or any final one. It records the write when it
// recommends one.
func (a *Actor) persistSnapshot(m *core.Message) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	final := !m.CompletedAt.IsZero() || m.Error != ""
	if !final {
		if last, ok := a.persistAt[m.ID]; ok && time.Since(last) < persistWindow {
			return false
		}
	}
	if a.persistAt == nil {
		a.persistAt = map[string]time.Time{}
	}
	a.persistAt[m.ID] = time.Now()
	return true
}

// schedulePersistFlush arms (or re-arms) the timer that drains dirty snapshots.
func (a *Actor) schedulePersistFlush() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.persistTimer != nil {
		return
	}
	a.persistTimer = time.AfterFunc(persistWindow, a.flushPersist)
}

// flushPersist writes the newest in-memory state of every message whose snapshot
// was held back by the throttle, then clears the schedule.
func (a *Actor) flushPersist() {
	a.mu.Lock()
	if a.closed || len(a.persistDirty) == 0 {
		a.persistTimer = nil
		a.mu.Unlock()
		return
	}
	ids := make([]string, 0, len(a.persistDirty))
	for id := range a.persistDirty {
		ids = append(ids, id)
	}
	a.persistDirty = nil
	a.persistTimer = nil
	a.mu.Unlock()

	for _, id := range ids {
		a.mu.Lock()
		var m *core.Message
		for _, existing := range a.messages {
			if existing.ID == id {
				m = existing.Clone()
				break
			}
		}
		a.mu.Unlock()
		if m == nil {
			continue
		}
		// 直接写最新状态，不再问窗口：flush 本来就在窗口之外，这里的任务是把
		// 被扣住的快照收敛进 store，再判断一次窗口只会让尾巴悬着。
		if a.persistAt == nil {
			a.persistAt = map[string]time.Time{}
		}
		a.persistAt[m.ID] = time.Now()
		a.Save(core.EvMessageUpdated, m)
	}
}

// rememberHash records the content hash published for one message and reports
// whether it differed from the one before.
func (a *Actor) rememberHash(id, hash string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.msgHashes == nil {
		a.msgHashes = map[string]string{}
	}
	if prev, ok := a.msgHashes[id]; ok && prev == hash {
		return false
	}
	a.msgHashes[id] = hash
	return true
}

// messageHash fingerprints everything a client draws from a message. Order is the
// message's own, so two snapshots with the same content hash identically, and a
// snapshot that only reorders or rewrites a part does not.
func messageHash(m *core.Message) string {
	h := sha256.New()
	writeField := func(s string) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	writeField(m.ID)
	writeField(m.SessionID)
	writeField(m.Role)
	writeField(m.Agent)
	writeField(m.Model)
	writeField(m.Error)
	writeField(m.CreatedAt.UTC().Format(time.RFC3339Nano))
	writeField(m.CompletedAt.UTC().Format(time.RFC3339Nano))
	if m.Usage != nil {
		writeField(strconv.Itoa(m.Usage.Input) + "/" + strconv.Itoa(m.Usage.Output) + "/" +
			strconv.Itoa(m.Usage.CacheRead) + "/" + strconv.Itoa(m.Usage.CacheWrite) + "/" +
			strconv.Itoa(m.Usage.ContextTokens) + "/" + strconv.FormatFloat(m.Usage.Cost, 'g', -1, 64))
	}
	for _, p := range m.Parts {
		if p == nil {
			writeField("\x00nil")
			continue
		}
		writeField(p.ID)
		writeField(p.Type)
		writeField(p.Text)
		writeField(p.State)
		writeField(p.Mime)
		writeField(p.URL)
		if p.Tool != nil {
			writeField(p.Tool.Name)
			writeField(p.Tool.CallID)
			writeField(p.Tool.State)
			writeField(p.Tool.RawInput)
			writeField(p.Tool.Output)
			writeField(p.Tool.Error)
			for _, img := range p.Tool.Images {
				writeField(img)
			}
			if p.Tool.Terminal != nil {
				b, err := json.Marshal(p.Tool.Terminal)
				if err == nil {
					writeField(string(b))
				}
			}
			writeField(p.Tool.StartedAt.UTC().Format(time.RFC3339Nano))
			writeField(p.Tool.EndedAt.UTC().Format(time.RFC3339Nano))
			// Input is a map, which has no stable iteration order. Its keys are
			// sorted and its values are rendered by encoding/json, so the same map
			// always hashes the same way.
			if len(p.Tool.Input) > 0 {
				keys := make([]string, 0, len(p.Tool.Input))
				for k := range p.Tool.Input {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					writeField(k)
					b, err := json.Marshal(p.Tool.Input[k])
					if err != nil {
						writeField("\x00err")
						continue
					}
					writeField(string(b))
				}
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (a *Actor) Emit(typ string, data any) {
	a.publish(typ, data, false)
}

func (a *Actor) Save(typ string, data any) {
	a.publish(typ, data, true)
}

// Events returns the session's durable event log in sequence order. Engine turns
// read it to carry repetition-correction state across the turns of one task.
func (a *Actor) Events() []core.Event {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	evs, err := a.mgr.store.Events(ctx, a.id, 0, 5000)
	if err != nil {
		return nil
	}
	return evs
}

func (a *Actor) Delta(messageID, partID, field, delta string) {
	a.Emit(core.EvPartDelta, map[string]any{
		"sessionID": a.id,
		"messageID": messageID,
		"partID":    partID,
		"field":     field,
		"delta":     delta,
	})
}

// CheckAcceptance reports whether a person has approved this quest acceptance command in
// this session's policy.
//
// The judge that runs a quest's acceptance commands sits outside every turn, so it passes
// through no tool's Ask. It asks here instead, and gets the same answer an equivalent tool
// call would: an approval a person gave is folded into this same engine when the session
// loads.
//
// A command is runnable when a person named that exact command, except in fullAccess,
// which explicitly includes this gate. The distinction matters because the answer cannot
// come from Check alone: bypassPermissions answers every action with `{*, *, Allow}`, so
// under `-yolo` a plain Check reports Allow for a command nobody has looked at.
func (a *Actor) CheckAcceptance(cmd string) policy.Effect {
	if a.pol == nil {
		return policy.Ask
	}
	// A policy that denies still denies: a configuration can forbid what a person approved,
	// and that direction is never the one a mode loosens.
	if a.pol.Check("acceptance", []string{cmd}) == policy.Deny {
		return policy.Deny
	}
	a.mu.RLock()
	full := a.meta.Mode == core.ModeFull
	a.mu.RUnlock()
	if full || a.pol.ApprovedExactly("acceptance", cmd) {
		return policy.Allow
	}
	return policy.Ask
}

// Ask is the one gate every tool action passes, and therefore the one place that can
// honestly claim to have recorded the decisions that mattered.
func (a *Actor) Ask(ctx context.Context, check core.PermissionCheck) (core.Decision, error) {
	switch a.pol.CheckIn(check.Action, check.Resources, a.Workdir()) {
	case policy.Allow:
		// A rule that allowed a local action is the expected path, not an event: in a
		// configuration that allows everything this would be the transcript over again.
		// A remote one is recorded even when nothing was weighed, because the promise
		// made to the person reading the trail later is that every command on another
		// machine appears in it — including the ones that looked harmless here.
		if policy.IsRemoteAction(check.Action) {
			a.RecordAudit(core.DecisionOnce, "policy", check)
		}
		return core.DecisionOnce, nil
	case policy.Deny:
		a.RecordAudit(core.DecisionReject, "policy", check)
		return core.DecisionReject, fmt.Errorf("permission denied by policy: %s %s", check.Action, strings.Join(check.Resources, ", "))
	}
	d, err := a.askClient(ctx, a.newRequest(check.Action, check.Resources, check.Title), true)
	a.RecordAudit(d, "client", check)
	return d, err
}

// RecordAuditOutcome writes what one of the session's tool calls returned onto the
// trail row its decision was recorded on.
//
// It is the gate's own half of the record completed rather than a second row: a
// reader asking what happened on a server wants one line saying that this command was
// allowed, by whom, and that it failed with status 1 — not two rows to join by hand.
// A call with no row behind it — a local command a permissive rule let through
// without weighing anything — updates nothing, which is the same answer as the trail
// already gives.
func (a *Actor) RecordAuditOutcome(ctx context.Context, callID string, o core.AuditOutcome) {
	if callID == "" {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := a.mgr.store.SetAuditOutcome(writeCtx, a.id, callID, o); err != nil {
		a.mgr.log.Warn("audit: could not record what a call did", "call", callID, "err", err)
	}
}

// RecordAudit writes one trail entry and stays quiet about failure: an audit row that
// cannot be written is a problem for the log to report, not a reason to let a tool
// call hang or fail.
//
// It is exported because the gate has two doors — a turn asks a client, the MCP front
// door answers from the policy alone — and the promise the trail makes is about the
// command reaching another machine, not about which door was walked through.
func (a *Actor) RecordAudit(d core.Decision, origin string, check core.PermissionCheck) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Every segment of one remote command carries the same host, so the first names
	// the machine for the row. A local resource has no host to read out of it, which
	// is the empty string the column already means.
	host := ""
	if len(check.Resources) > 0 {
		if h, _, ok := policy.SplitRemoteResource(check.Resources[0]); ok {
			host = h
		}
	}
	meta := a.Meta()
	err := a.mgr.store.SaveAudit(ctx, core.Audit{
		ID:        id.New("aud"),
		ProjectID: meta.ProjectID,
		SessionID: a.id,
		Agent:     meta.Agent,
		Model:     meta.Model,
		CallID:    check.CallID,
		Action:    check.Action,
		Resource:  strings.Join(check.Resources, " "),
		Host:      host,
		Decision:  string(d),
		Origin:    origin,
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		a.mgr.log.Warn("audit: could not record a decision", "action", check.Action, "err", err)
	}
}

func (a *Actor) newRequest(action string, resources []string, title string) core.PermissionRequest {
	return core.PermissionRequest{
		ID:        id.New("per"),
		SessionID: a.id,
		Action:    action,
		Resources: resources,
		Title:     title,
		CreatedAt: time.Now().UTC(),
	}
}

// 一句问话在"有人能答"时等多久 —— 有人在看这条会话，或装着自动应答器。answerable
// 说清了为什么两者都没有的时候不能拿沉默当答案：那条 10 分钟到点就 Reject 的旧规则，
// 正是"新建一个会话把上一个任务打断了"的真凶。
const defaultAskTimeout = 10 * time.Minute

// waitingForClient reports whether a client that could answer is subscribed to
// this session's event stream, which is the only way a permission request, a form
// or the turn gate can reach a person. A browser has one stream for the whole app,
// so the ordinary way this goes false is "the user is looking at another session" —
// not "nobody cares". Relay subscriptions (the parent's subagent watcher) are not
// clients: they move events, they never answer, and counting them would put a
// parked approval on a silent 10-minute reject clock that nobody can stop.
//
// Silence is therefore not an answer. When nothing is watching, the request stays
// pending (and GET /api/pending says so) instead of timing out into a rejection: a
// long task must not end because someone opened a second chat. The wait is still
// bounded by the turn's own deadline and by the actor closing.
func (a *Actor) waitingForClient() bool {
	return a.bus.ClientSubscribers() > 0
}

// answerable reports whether a question put by this session has anybody who could
// answer it: either a client watching its event stream, or the automatic responder a
// headless run installs (the CLI's --print, a quest, the eval harness).
//
// The two are not the same question as waitingForClient. "Nobody is looking" is not
// grounds for answering on someone's behalf, but "nobody could answer even if they
// wanted to" is, and that is what the timeout is for.
func (a *Actor) answerable() bool {
	return a.waitingForClient() || a.mgr.AutoDecision() != nil
}

// askWait is this session's timeout for a watched question.
func (a *Actor) askWait() time.Duration {
	if d := a.mgr.askWait; d > 0 {
		return d
	}
	return defaultAskTimeout
}

// askClient blocks on a client's answer. remember says whether an "always" is
// stored as a project approval; the plan gate is not an approval, it is this
// turn's decision, so it never records one.
func (a *Actor) askClient(ctx context.Context, req core.PermissionRequest, remember bool) (core.Decision, error) {
	if d, ok := a.mgr.autoDecision(req); ok {
		if d == core.DecisionReject {
			return d, fmt.Errorf("permission refused without a client: %s %s", req.Action, strings.Join(req.Resources, ", "))
		}
		return d, nil
	}
	ch := make(chan core.Decision, 1)
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return core.DecisionReject, ErrClosed
	}
	a.pending[req.ID] = &pendingPermission{req: req, ch: ch}
	a.mu.Unlock()
	a.Save(core.EvPermissionRequested, req)
	// Tell every registered mobile device about the pending approval. A nil
	// push manager means push is disabled; a send failure is already
	// logged inside the manager and never blocks the permission flow.
	if pm := a.mgr.Push(); pm != nil {
		pm.NotifyPermission(context.Background(), a.id, req.Title, req.Action, req.ID)
	}
	// Broadcast to every live mobile SSE connection — the self-built replacement
	// for FCM, which a phone on a domestic carrier cannot reach. A nil hub means
	// the mobile bridge is not installed; the broadcast is a no-op and never
	// blocks the permission flow.
	if hub := a.mgr.Mobile(); hub != nil {
		hub.Broadcast(core.Event{
			Type: core.EvPermissionRequested,
			Data: map[string]any{
				"sessionID": a.id,
				"requestID": req.ID,
				"title":     req.Title,
				"action":    req.Action,
			},
		})
	}
	a.syncWaiting()
	defer func() {
		a.mu.Lock()
		delete(a.pending, req.ID)
		a.mu.Unlock()
		a.syncWaiting()
	}()

	timer := time.NewTimer(a.askWait())
	defer timer.Stop()
	for {
		select {
		case d := <-ch:
			if d == core.DecisionAlways && remember {
				a.saveAlways(req)
			}
			return d, nil
		case <-ctx.Done():
			return core.DecisionReject, ctx.Err()
		case <-a.ctx.Done():
			return core.DecisionReject, ErrClosed
		case <-timer.C:
			if a.answerable() {
				// Say it out loud: a silent rejection left the parent's
				// "waiting for you" relay up forever, because nothing told
				// the watchers the question had been answered.
				a.Save(core.EvPermissionReplied, map[string]any{
					"sessionID": a.id, "requestID": req.ID, "decision": string(core.DecisionReject), "reason": "timeout",
				})
				return core.DecisionReject, errors.New("permission request timed out")
			}
			// 既没人订阅这一条会话、也没装自动应答器：这一句问出去了，只是问的人此刻在
			// 别的页面上。到点就 Reject 等于替他答"不同意"，长任务会因此断在这儿 ——
			// 重新计时，等他回来答，或等这一回合自己的截止时间把它带走。
			timer.Reset(a.askWait())
		}
	}
}

// ApproveCommand records one person's yes for one action and resource, and folds it into
// this session's policy so it holds now rather than from the next process start.
//
// A quest's acceptance commands need this because the judge asks about them outside every
// turn: there is no permission request travelling through Ask to carry the approval, and an
// approval written only to the table would leave the running quest stopped at a gate a
// person has already opened.
func (a *Actor) ApproveCommand(ctx context.Context, action, resource string) error {
	if action == "" || strings.TrimSpace(resource) == "" || len(resource) > 512 {
		return fmt.Errorf("approval needs a bounded action and resource")
	}
	ap := core.Approval{
		ID:        id.New("apr"),
		ProjectID: a.Meta().ProjectID,
		Action:    action,
		Resource:  resource,
		CreatedBy: "quest",
		CreatedAt: time.Now().UTC(),
	}
	if err := a.mgr.store.SaveApproval(ctx, ap); err != nil {
		return err
	}
	a.pol.AddApproval(policy.Rule{Action: action, Resource: resource, Effect: policy.Allow})
	return nil
}

func (a *Actor) saveAlways(req core.PermissionRequest) {
	resources := req.Resources
	if len(resources) == 0 {
		resources = []string{"*"}
	}
	if len(resources) > 8 {
		resources = []string{"*"}
	}
	seen := map[string]bool{}
	for _, res := range resources {
		if seen[res] || len(res) > 512 {
			continue
		}
		seen[res] = true
		ap := core.Approval{
			ID:        id.New("apr"),
			ProjectID: a.Meta().ProjectID,
			Action:    req.Action,
			Resource:  res,
			CreatedBy: "session:" + a.id,
			CreatedAt: time.Now().UTC(),
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := a.mgr.store.SaveApproval(ctx, ap)
		cancel()
		if err == nil {
			a.pol.AddApproval(policy.Rule{Action: ap.Action, Resource: ap.Resource, Effect: policy.Allow})
		}
	}
}

func (a *Actor) Form(ctx context.Context, f *core.Form) (map[string]any, error) {
	if f == nil {
		return nil, errors.New("nil form")
	}
	if f.ID == "" {
		f.ID = id.New("frm")
	}
	f.SessionID = a.id
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now().UTC()
	}
	ch := make(chan map[string]any, 1)
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, ErrClosed
	}
	a.forms[f.ID] = &pendingForm{form: *f, ch: ch}
	a.mu.Unlock()
	a.Save(core.EvFormCreated, f)
	a.syncWaiting()
	defer func() {
		a.mu.Lock()
		delete(a.forms, f.ID)
		a.mu.Unlock()
		a.syncWaiting()
	}()

	timer := time.NewTimer(a.askWait())
	defer timer.Stop()
	for {
		select {
		case ans := <-ch:
			if ans == nil {
				return nil, errors.New("form cancelled")
			}
			return ans, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-a.ctx.Done():
			return nil, ErrClosed
		case <-timer.C:
			if a.answerable() {
				return nil, errors.New("form timed out")
			}
			// 和权限那一句同一个道理：提问的那张表单已经发出去了，只是人此刻在另一条
			// 会话里。到点就报错会让这一回合莫名其妙断掉，所以重新计时等他回来。
			timer.Reset(a.askWait())
		}
	}
}

// Spawn runs a subagent as this session's child. Without an explicit progress sink
// the child's ephemeral events are re-emitted on this session's bus as
// subagent.delta, which is how the TUI shows a running child.
func (a *Actor) Spawn(ctx context.Context, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
	if opts.OnDelta == nil {
		opts.OnDelta = func(d core.SubagentDelta) { a.Emit(core.EvSubagentDelta, d) }
	}
	return a.mgr.Spawn(ctx, a.Meta(), agent, prompt, opts)
}

// publish serializes sequence assignment, durable append and fan-out. This is
// the only place events enter the bus, keeping ordering per session.
func (a *Actor) publish(typ string, data any, durable bool) {
	a.pubMu.Lock()
	defer a.pubMu.Unlock()
	// While this actor watches a turn another process owns, it must not append: its
	// sequence counter only follows the owner's log through relay, and two writers
	// on one session hand out colliding sequences. The owner is the only writer of
	// the record for the duration of the turn.
	if durable && a.Observing() {
		if a.mgr.log != nil {
			a.mgr.log.Warn("refusing durable write while observing another process's turn",
				"session", a.id, "type", typ)
		}
		return
	}
	a.seq++
	ev := core.Event{Seq: a.seq, Type: typ, Time: time.Now().UTC(), Data: data}
	if durable {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := a.mgr.store.AppendEvent(ctx, a.id, ev)
		cancel()
		if errors.Is(err, store.ErrNotFound) {
			// The session is gone: whatever this turn still has to say about it is
			// said to nobody. Broadcasting it would only hand every client the row
			// the person just deleted.
			return
		}
		if err != nil {
			// The append did not land, so the record does not hold this event. Two
			// processes sharing one database can hand out the same sequence number
			// for one session; the loser's INSERT collides with the winner's and the
			// whole transaction — including the session row it would have updated —
			// rolls back. Fanning the event out anyway would tell every attached
			// client a status the record never took, and the next poll would read
			// the other one back: a session that flips between running and idle.
			if a.mgr.log != nil {
				a.mgr.log.Error("append event", "session", a.id, "type", typ, "seq", ev.Seq, "err", err)
			}
			return
		}
	}
	a.trackCompaction(ev)
	a.bus.Publish(ev)
}

// trackCompaction keeps the live compaction reading in memory: progress is
// ephemeral and cannot be restored from the durable log when a client switches
// away and back. Called before bus.Publish so a subscriber seeing completed
// already observes the cleared snapshot.
func (a *Actor) trackCompaction(ev core.Event) {
	switch ev.Type {
	case core.EvCompactionStarted:
		a.compactionMu.Lock()
		a.compactionStarted = ev.Time
		a.compactionLast = map[string]any{"messages": 0, "summaryTokens": 0}
		a.compactionMu.Unlock()
	case core.EvCompactionProgress:
		if m, ok := ev.Data.(map[string]any); ok {
			a.compactionMu.Lock()
			if !a.compactionStarted.IsZero() {
				a.compactionLast = m
			}
			a.compactionMu.Unlock()
		}
	case core.EvCompactionCompleted:
		a.compactionMu.Lock()
		a.compactionStarted = time.Time{}
		a.compactionLast = nil
		a.compactionMu.Unlock()
	}
}

// CompactionSnapshot returns the live compaction progress for a client that
// just switched back to this session. Ephemeral progress events are not in the
// durable log, so the SSE cursor alone cannot restore the bar.
func (a *Actor) CompactionSnapshot() map[string]any {
	a.compactionMu.RLock()
	defer a.compactionMu.RUnlock()
	if a.compactionStarted.IsZero() {
		return map[string]any{"active": false}
	}
	out := map[string]any{
		"active":    true,
		"startedAt": a.compactionStarted.UnixMilli(),
	}
	for k, v := range a.compactionLast {
		out[k] = v
	}
	return out
}

var _ core.Host = (*Actor)(nil)
