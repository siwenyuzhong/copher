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

// packagingSignals decide whether a finished task still owes the person a
// conclusion. Only a build or package job counts: its result is what the
// person is actually waiting for. A plain command or a background sleep ends
// inside the turn that started it, and asking "请给出结论" for one is the
// extra bubble that kept appearing under a finished answer.
var packagingSignals = []string{"打包", "编译", "xcodebuild", "dmg"}

// isPackagingTask reports whether a detached task is a build/package job.
func isPackagingTask(info shell.BackgroundInfo) bool {
	if info.Kind == shell.TaskWait {
		return false
	}
	cmd := strings.ToLower(strings.TrimSpace(info.Label))
	if cmd == "" {
		return false
	}
	if strings.Contains(cmd, "build") {
		return true
	}
	for _, sig := range packagingSignals {
		if strings.Contains(cmd, sig) {
			return true
		}
	}
	return false
}

// note records one task's final state and starts watching its session for the
// turn that will either conclude it or leave it hanging. Non-packaging tasks
// are ignored outright: their output belongs to the turn that started them.
func (f *backgroundFollow) note(sessionID string, info shell.BackgroundInfo) {
	if sessionID == "" || info.ID == "" || info.State == "" || info.State == shell.BgRunning {
		return
	}
	if !isPackagingTask(info) {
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

	// Only ask for a conclusion about tasks whose output nobody has read yet.
	// A task the agent read and answered about is already concluded, whatever
	// wording it used ("构建成功", "继续等", "已处理" ...) — matching phrases in
	// the answer was the source of both false follow-ups and missed ones.
	unread := unreadTasks(act.Messages(), pending)
	if len(unread) > 0 {
		f.prompt(sessionID, act, unread)
	}
	return true
}

// unreadTasks filters out tasks whose finished output has already been read
// with `background op=read`. The tool's read result carries resultReadAt only
// after the task ended, so a read while it was still running does not count.
func unreadTasks(msgs []*core.Message, tasks []shell.BackgroundInfo) []shell.BackgroundInfo {
	read := map[string]bool{}
	// A model that already reported the build from another source (a shell
	// `cat` of the log, a CI API, a tool result mentioning the label) has
	// concluded the task even without calling background op=read.
	tail := ""
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == core.RoleAssistant {
			if text := strings.TrimSpace(msgs[i].Text()); text != "" {
				tail = text
				break
			}
		}
	}
	for _, m := range msgs {
		for _, part := range m.Parts {
			if part.Tool == nil || part.Tool.Name != "background" || part.Type != core.PartTool {
				continue
			}
			if !strings.Contains(part.Tool.RawInput, `"op":"read"`) &&
				!strings.Contains(part.Tool.RawInput, `"op": "read"`) {
				continue
			}
			if !strings.Contains(part.Tool.Output, "resultReadAt ") {
				continue
			}
			readAny := false
			for _, t := range tasks {
				if strings.Contains(part.Tool.RawInput, t.ID) || strings.Contains(part.Tool.Output, t.ID) {
					read[t.ID] = true
					readAny = true
				}
			}
			// A read of the newest task without naming its id still closes the
			// loop for that one task; it cannot stand in for other tasks.
			if len(tasks) == 1 && !readAny {
				read[tasks[0].ID] = true
			}
		}
	}
	var out []shell.BackgroundInfo
	for _, t := range tasks {
		if read[t.ID] {
			continue
		}
		// If the last assistant answer already contains a concrete outcome
		// for this task — its id or label plus a result word — do not ask again.
		if tail != "" && mentionsOutcome(tail, t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// mentionsOutcome reports whether the answer already says how a task ended,
// as opposed to saying "继续等" / "后台执行" while still waiting for it.
func mentionsOutcome(answer string, t shell.BackgroundInfo) bool {
	lower := strings.ToLower(answer)
	names := []string{t.ID}
	if t.Label != "" {
		names = append(names, t.Label)
	}
	named := false
	for _, n := range names {
		if n != "" && strings.Contains(lower, strings.ToLower(n)) {
			named = true
			break
		}
	}
	if !named {
		return false
	}
	for _, word := range []string{
		"成功", "失败", "完成", "结束", "报错", "错误", "exit code", "succeeded",
		"failed", "finished", "passed", "built", "completed",
	} {
		if strings.Contains(lower, word) {
			return true
		}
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
