package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/shell"
)

// backgroundFollowDelay groups tasks that finish together. Two commands ending
// within a couple of seconds become one follow-up turn rather than two.
const backgroundFollowDelay = 2 * time.Second

// backgroundFollowPromptTimeout bounds the enqueue, not the turn it starts. A
// prompt queued on a busy session returns at once; the timeout only stops a
// shutdown or a wedged store from pinning this timer's goroutine.
const backgroundFollowPromptTimeout = 15 * time.Second

// backgroundFollow turns "a detached command ended" into a turn of its own.
//
// A background task is deliberately detached from the turn that started it: the
// agent returns to the person, or goes idle, and the command keeps running. When
// it ends the only things that happen are a task update and a notice — neither of
// which wakes a finished conversation. That is the gap this closes: a build that
// finished while nobody was asking must produce the turn that reads its output
// and says whether it worked.
//
// The follow-up is a real prompt, so it queues behind whatever the person said
// next instead of interrupting it, and it travels the same permission and event
// path as any other turn.
type backgroundFollow struct {
	mgr *session.Manager
	log *slog.Logger

	mu      sync.Mutex
	pending map[string][]shell.BackgroundInfo
	timers  map[string]*time.Timer
}

func newBackgroundFollow(mgr *session.Manager, log *slog.Logger) *backgroundFollow {
	return &backgroundFollow{
		mgr:     mgr,
		log:     log,
		pending: map[string][]shell.BackgroundInfo{},
		timers:  map[string]*time.Timer{},
	}
}

// note records one task's final state. Tasks for the same session are folded
// into one follow-up by a short delay, so a fan-out of commands that all end
// together does not produce a burst of turns.
func (f *backgroundFollow) note(sessionID string, info shell.BackgroundInfo) {
	if sessionID == "" || info.ID == "" {
		return
	}
	// BgRunning arrives for a task that was merely listed or produced an update
	// mid-flight; only a terminal state is worth a follow-up.
	if info.State == "" || info.State == shell.BgRunning {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending[sessionID] = append(f.pending[sessionID], info)
	if t, ok := f.timers[sessionID]; ok {
		t.Stop()
	}
	f.timers[sessionID] = time.AfterFunc(backgroundFollowDelay, func() { f.deliver(sessionID) })
}

// deliver is the debounce firing: it asks about the tasks collected for the
// session — but only when the session is actually idle.
//
// A busy session is exactly where a burst of finished tasks used to pile up as
// one "queued" message per task, each waiting behind the turn in front of it.
// Holding the tasks until that turn ends means the person sees a single
// follow-up naming all of them, and the model reads them in one pass.
func (f *backgroundFollow) deliver(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundFollowPromptTimeout)
	defer cancel()
	act, err := f.mgr.Get(ctx, sessionID)
	if err != nil {
		// The session was closed or deleted between the task ending and this
		// timer firing. There is nobody left to report to.
		f.drop(sessionID)
		f.log.Debug("background follow-up skipped: session is gone", "session", sessionID, "err", err)
		return
	}
	if !act.Idle() {
		f.retryLater(sessionID)
		return
	}
	tasks := f.take(sessionID)
	if len(tasks) == 0 {
		return
	}
	text, directive := backgroundFollowPrompt(tasks)
	if err := act.Prompt(ctx, core.Prompt{Text: text, Context: directive}); err != nil {
		f.log.Warn("background follow-up was not queued", "session", sessionID, "err", err)
		return
	}
	f.log.Info("background follow-up queued", "session", sessionID, "tasks", len(tasks))
}

// take removes the collected tasks, so the next timer that fires has nothing to
// say unless new tasks arrived meanwhile.
func (f *backgroundFollow) take(sessionID string) []shell.BackgroundInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	tasks := f.pending[sessionID]
	delete(f.pending, sessionID)
	delete(f.timers, sessionID)
	return tasks
}

// drop forgets what was collected for a session that no longer exists.
func (f *backgroundFollow) drop(sessionID string) {
	f.take(sessionID)
}

// retryLater keeps the tasks and checks again shortly. The wait is the busy
// turn's own length, not a cap: a follow-up that fired mid-turn would land in the
// queue wearing exactly the "queued" label that made a burst of tasks unreadable.
func (f *backgroundFollow) retryLater(sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pending[sessionID]) == 0 {
		return
	}
	if t, ok := f.timers[sessionID]; ok {
		t.Stop()
	}
	f.timers[sessionID] = time.AfterFunc(backgroundFollowDelay, func() { f.deliver(sessionID) })
}

// close stops the timers a shutdown no longer wants to fire.
func (f *backgroundFollow) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.timers {
		t.Stop()
	}
	f.timers = map[string]*time.Timer{}
	f.pending = map[string][]shell.BackgroundInfo{}
}

// backgroundFollowPrompt builds the bubble the person sees and the instruction
// the model works from. The bubble is plain language because it lands in the
// transcript like any other user message; the directive is a separate context
// line so the model treats this as a system wake-up rather than as something the
// person just typed and asked it to explain.
func backgroundFollowPrompt(tasks []shell.BackgroundInfo) (text, directive string) {
	lines := make([]string, 0, len(tasks))
	detail := make([]string, 0, len(tasks))
	for _, t := range tasks {
		label := oneLine(t.Label, 120)
		if label == "" {
			label = t.Kind
		}
		lines = append(lines, fmt.Sprintf("%s（%s）", t.ID, t.State))
		detail = append(detail, fmt.Sprintf("- %s：%s（状态：%s）", t.ID, label, t.State))
	}
	text = "后台任务已结束：" + strings.Join(lines, "、") + "。请读取输出并给出结论。"
	directive = "这轮是系统在后台任务结束时发起的跟进，不是用户新说的话。\n\n" +
		"已结束的任务：\n" + strings.Join(detail, "\n") + "\n\n" +
		"先调用 background 工具（op=\"read\"）逐个读取这些任务的输出，然后直接给出结论：" +
		"成功还是失败、关键输出与错误、以及接下来需要做什么。" +
		"不要只说\"已完成\"，也不要把读取和判断交给用户。"
	return text, directive
}

// oneLine collapses whitespace and cuts a command down to something that reads
// as a label in a transcript.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if limit > 0 && len(s) > limit {
		s = s[:limit] + "…"
	}
	return s
}
