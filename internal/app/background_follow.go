package app

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/event"
	"copher/internal/session"
	"copher/internal/shell"
)

// backgroundFollowDelay folds tasks that finish close together into one query.
const backgroundFollowDelay = 2 * time.Second

// backgroundFollowPromptTimeout bounds getting the actor and inspecting it, not
// the turn a follow-up starts.
const backgroundFollowPromptTimeout = 15 * time.Second

// backgroundFollow turns "a detached command ended" into a follow-up turn, but
// only when the conversation has not already concluded that task.
//
// The original follow-up asked for a conclusion unconditionally. When the
// person's own turn had already read the output and answered (or when the agent
// ended that turn with a "后台执行" hand-off that a later turn finished), the
// request arrived anyway as an extra bubble: "后台任务已结束：bg5…请读取输出并
// 给出结论" sitting under a complete answer.
//
// This watches the session's live event bus while tasks are pending:
//   - on a turn finishing, it reads the transcript of that turn to see whether
//     the agent actually read the task's output via `background op=read` and
//     then wrote an answer about it. If yes, the task is already concluded and
//     pending state is dropped — no bubble.
//   - if the finishing turn only handed the work off (no read of the task,
//     or an explicit hand-off), one follow-up is sent asking for the result.
//   - if the session is already idle when the task ends, that follow-up is
//     sent at once.
//
// Subscribing to the bus also closes the race where a finishing turn starts
// between an idle check and Prompt, landing the follow-up in the queue as
// "排队" — Prompt is only called while the actor is idle.
type backgroundFollow struct {
	mgr *session.Manager
	log *slog.Logger

	mu      sync.Mutex
	pending map[string][]shell.BackgroundInfo
	watched map[string]*backgroundWatch
}

type backgroundWatch struct {
	sub  *event.Sub
	stop chan struct{}
}

func newBackgroundFollow(mgr *session.Manager, log *slog.Logger) *backgroundFollow {
	return &backgroundFollow{
		mgr:     mgr,
		log:     log,
		pending: map[string][]shell.BackgroundInfo{},
		watched: map[string]*backgroundWatch{},
	}
}

// note records one task's final state and starts watching its session for the
// turn that will either conclude it or leave it hanging.
func (f *backgroundFollow) note(sessionID string, info shell.BackgroundInfo) {
	if sessionID == "" || info.ID == "" || info.State == "" || info.State == shell.BgRunning {
		return
	}
	f.mu.Lock()
	f.pending[sessionID] = append(f.pending[sessionID], info)
	_, watching := f.watched[sessionID]
	f.mu.Unlock()

	if !watching {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundFollowPromptTimeout)
		defer cancel()
		act, err := f.mgr.Get(ctx, sessionID)
		if err != nil {
			f.drop(sessionID)
			return
		}
		sub, _, ok := act.SubscribeInternal(act.BusLast())
		if !ok {
			f.drop(sessionID)
			return
		}
		w := &backgroundWatch{sub: sub, stop: make(chan struct{})}
		f.mu.Lock()
		if _, exists := f.watched[sessionID]; exists {
			sub.Close()
			f.mu.Unlock()
			return
		}
		f.watched[sessionID] = w
		f.mu.Unlock()
		go f.watch(sessionID, act, w)
	}
}

// watch follows one session until the pending tasks are either concluded by a
// turn or asked about in a single follow-up.
func (f *backgroundFollow) watch(sessionID string, act *session.Actor, w *backgroundWatch) {
	defer func() {
		w.sub.Close()
		f.mu.Lock()
		if f.watched[sessionID] == w {
			delete(f.watched, sessionID)
		}
		f.mu.Unlock()
		f.stopWatch(w)
	}()

	check := func() bool {
		return f.decide(sessionID, act)
	}
	if check() {
		return
	}

	// A safety net for a turn whose events were missed or that never closed
	// cleanly; decide checks the actor's own state, so it cannot fire on a turn
	// that is still running.
	ticker := time.NewTicker(backgroundFollowDelay)
	defer ticker.Stop()
	for {
		select {
		case <-w.stop:
			return
		case ev, ok := <-w.sub.C:
			if !ok {
				return
			}
			if isTurnBoundary(ev) && check() {
				return
			}
		case <-ticker.C:
			if check() {
				return
			}
		}
	}
}

func isTurnBoundary(ev core.Event) bool {
	return ev.Type == core.EvTurnFinished || ev.Type == core.EvTurnFailed || ev.Type == core.EvSessionIdle
}

// decide looks at the pending tasks and the actor's actual transcript. It
// returns true when this watcher is done, whether by finding a conclusion, by
// sending one follow-up, or because the session went away.
func (f *backgroundFollow) decide(sessionID string, act *session.Actor) bool {
	f.mu.Lock()
	pending := f.pending[sessionID]
	if len(pending) == 0 {
		delete(f.watched, sessionID)
		f.mu.Unlock()
		return true
	}
	if act == nil {
		delete(f.pending, sessionID)
		w := f.watched[sessionID]
		delete(f.watched, sessionID)
		f.mu.Unlock()
		f.stopWatch(w)
		return true
	}
	if !act.Idle() {
		// A turn is running: leave both the tasks and the watcher in place.
		f.mu.Unlock()
		return false
	}
	// Idle now: this watcher's job is over either way.
	delete(f.pending, sessionID)
	w := f.watched[sessionID]
	delete(f.watched, sessionID)
	f.mu.Unlock()
	f.stopWatch(w)

	// A task that finished while the conversation was already idle has no
	// "后台执行" hand-off to resolve: somebody asked for background execution
	// and walked away, and the notice is the terminal state. Only follow up on
	// a hand-off turn that ended without a conclusion.
	if isHandoffTurn(act.Messages()) && !turnConcluded(act.Messages()) {
		f.prompt(sessionID, act, pending)
	}
	return true
}

// isHandoffTurn reports whether the last assistant answer handed work off to
// the background instead of reporting a result. Only such a turn owes the
// person a conclusion once the task ends.
func isHandoffTurn(msgs []*core.Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != core.RoleAssistant {
			continue
		}
		text := strings.TrimSpace(m.Text())
		if text == "" {
			continue
		}
		return isHandoff(text)
	}
	return false
}

// stopWatch releases a watcher exactly once; the watch's own defer also calls
// it, so a second call after the watch has stopped is harmless.
func (f *backgroundFollow) stopWatch(w *backgroundWatch) {
	if w == nil {
		return
	}
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
}

// prompt sends one follow-up covering every pending task of this session.
func (f *backgroundFollow) prompt(sessionID string, act *session.Actor, tasks []shell.BackgroundInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundFollowPromptTimeout)
	defer cancel()
	text, directive := backgroundFollowPrompt(tasks)
	if err := act.Prompt(ctx, core.Prompt{Text: text, Context: directive}); err != nil {
		f.log.Warn("background follow-up was not queued", "session", sessionID, "err", err)
		return
	}
	f.log.Info("background follow-up queued", "session", sessionID, "tasks", len(tasks))
}

// drop forgets the tasks collected for a session that no longer exists and
// stops its watcher.
func (f *backgroundFollow) drop(sessionID string) {
	f.mu.Lock()
	delete(f.pending, sessionID)
	w := f.watched[sessionID]
	delete(f.watched, sessionID)
	f.mu.Unlock()
	f.stopWatch(w)
}

func (f *backgroundFollow) close() {
	f.mu.Lock()
	ws := make([]*backgroundWatch, 0, len(f.watched))
	for _, w := range f.watched {
		ws = append(ws, w)
	}
	f.watched = map[string]*backgroundWatch{}
	f.pending = map[string][]shell.BackgroundInfo{}
	f.mu.Unlock()
	for _, w := range ws {
		f.stopWatch(w)
	}
}

// turnConcluded reports whether the conversation's latest assistant answer
// already concluded the work, as opposed to ending on a "后台执行" hand-off.
//
// The follow-up exists for the hand-off case: the agent started a build in the
// background, told the person "后台执行，稍后看结果", and ended its turn. When the
// command later finishes, the person needs a new turn that reads the output and
// reports the outcome. If the latest answer is already a real conclusion —
// whether it came from reading the task or from the person asking "继续" —
// sending "后台任务已结束…请读取输出并给出结论" underneath it is noise.
func turnConcluded(msgs []*core.Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != core.RoleAssistant {
			continue
		}
		text := strings.TrimSpace(m.Text())
		if text == "" {
			continue
		}
		return !isHandoff(text)
	}
	return false
}

// isHandoff recognizes a model answer that explicitly left the work running in
// the background. This is the exact case where the person is still waiting for
// a conclusion and a follow-up turn is wanted.
func isHandoff(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	for _, phrase := range []string{
		"后台执行", "后台运行", "后台进行", "已经在后台", "已放到后台", "已放入后台",
		"放到后台", "放后台", "后台打包", "后台构建", "稍后", "等待构建",
		"in the background", "backgrounded", "will report", "waiting for",
	} {
		if strings.Contains(lower, strings.ToLower(phrase)) {
			return true
		}
	}
	return false
}

// backgroundFollowPrompt builds the bubble the person sees and the instruction
// the model works from.
func backgroundFollowPrompt(tasks []shell.BackgroundInfo) (text, directive string) {
	lines := make([]string, 0, len(tasks))
	detail := make([]string, 0, len(tasks))
	for _, t := range tasks {
		label := oneLine(t.Label, 120)
		if label == "" {
			label = t.Kind
		}
		lines = append(lines, t.ID+"（"+t.State+"）")
		detail = append(detail, "- "+t.ID+"："+label+"（状态："+t.State+"）")
	}
	text = "后台任务已结束：" + strings.Join(lines, "、") + "。请读取输出并给出结论。"
	directive = "这轮是系统在后台任务结束时发起的跟进，不是用户新说的话。\n\n" +
		"已结束的任务：\n" + strings.Join(detail, "\n") + "\n\n" +
		"先调用 background 工具（op=\"read\"）逐个读取这些任务的输出，然后直接给出结论：" +
		"成功还是失败、关键输出与错误、以及接下来需要做什么。" +
		"不要只说\"已完成\"，也不要把读取和判断交给用户。"
	return text, directive
}

func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if limit > 0 && len(s) > limit {
		s = s[:limit] + "…"
	}
	return s
}
