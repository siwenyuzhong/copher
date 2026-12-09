// Package ambient implements the "always there" desktop mode:
//
//	唤醒 (wake): the app collapses to an inspiration orb. A global hotkey wakes
//	it, the user gives an instruction, and a bypass-mode session is created and
//	run in the background, reporting progress as it goes.
//
// The package deliberately knows nothing about HTTP or Tauri. It owns state and
// orchestration; the layer above it decides how to render an orb.
package ambient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/mobile"
	"copher/internal/provider"
	"copher/internal/session"
	"copher/internal/store"
)

// Mode names. They are stored in the desktop shell's settings and passed here
// as plain strings, so both layers can speak the same language without sharing
// a type.
const (
	ModeWake = "wake"
	// NoticeMode marks a task that is not an ambient mode at all: another piece of
	// background work (a background skill's child session) filed its result here
	// so the desktop notice queue can pop it. It has no mode directory.
	NoticeMode = "notice"
)

// ModeDirs maps each mode to the directory, under copher's data directory,
// where its tasks run. Auto-created on first use.
var ModeDirs = map[string]string{
	ModeWake: "唤醒模式",
}

const ambientGroupPrefix = "ambient:"

func modeGroupID(mode string) string { return ambientGroupPrefix + mode }

var (
	// ErrUnknownMode is returned for a mode name this package does not own.
	ErrUnknownMode = errors.New("unknown ambient mode")
	// ErrTaskRunning is returned when deleting history would orphan an active task.
	ErrTaskRunning = errors.New("ambient task is not finished")
)

// IsMode reports whether name is the ambient mode this package owns.
func IsMode(name string) bool {
	_, ok := ModeDirs[name]
	return ok
}

// ModeState is the persisted state of one mode: whether it is on, the model its
// background sessions use, and the optional hotkey the desktop shell uses to
// wake it.
type ModeState struct {
	Enabled bool   `json:"enabled"`
	Model   string `json:"model,omitempty"`
	Hotkey  string `json:"hotkey,omitempty"`
}

// Task is one background task created by either mode.
type Task struct {
	ID        string `json:"id"`
	Mode      string `json:"mode"`
	SessionID string `json:"sessionID"`
	Input     string `json:"input"`
	Status    string `json:"status"`
	Progress  string `json:"progress,omitempty"`
	// Result is the assistant's final answer text, collected from text deltas
	// while the task runs. The desktop notch notice shows it as a result overview;
	// without it the notice only said "task done" and hid what the task actually
	// produced, which forced people back into the app to find out.
	Result string `json:"result,omitempty"`
	// ResultBrief is a short, markdown-free digest of Result for the desktop
	// notice. The full markdown answer buries the conclusion under headings,
	// lists and code blocks; a two-line card needs the point, not the document.
	ResultBrief string    `json:"resultBrief,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	started     bool
}

type WakeWatchdogReport struct {
	Running   []*Task `json:"running"`
	Completed []*Task `json:"completed"`
	Failed    []*Task `json:"failed"`
}

// Suggestion is what the LLM judgment returned for a piece of observed text.
type Suggestion struct {
	ShouldCreate bool    `json:"shouldCreate"`
	Confidence   float64 `json:"confidence"`
	Reason       string  `json:"reason"`
	Task         string  `json:"task"`
	// DedupKey lets the caller avoid re-offering the same text a second time.
	DedupKey string `json:"dedupKey,omitempty"`
}

// Manager owns ambient state and the background tasks created for it.
//
// It is safe for concurrent use: the desktop shell can flip the mode on one
// thread while the LLM judgment of a submitted instruction finishes on another.
type Manager struct {
	mu       sync.RWMutex
	modes    map[string]*ModeState
	tasks    map[string]*Task
	bySess   map[string]string
	stateDir string

	sessions  *session.Manager
	providers *provider.Registry
	cfg       *configRef
	hub       *mobile.Hub
	log       *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	reconcileMu sync.Mutex
	watching    map[string]struct{}
	closed      bool
}

// configRef carries just the configuration fields the judgment needs, so the
// ambient package does not import internal/config and cannot be pulled into its
// dependency cycle.
type configRef struct {
	Model      string
	SmallModel string
	Workdir    string
}

// Deps is what the HTTP layer hands to New.
type Deps struct {
	Sessions   *session.Manager
	Providers  *provider.Registry
	Model      string
	SmallModel string
	Workdir    string
	StateDir   string
	Mobile     *mobile.Hub
	Log        *slog.Logger
}

// New builds an ambient manager. A nil dependency is tolerated: the mode API
// still works, but task creation/judgment reports a clear error rather than
// panicking the server.
func New(d Deps) (*Manager, error) {
	dir := d.StateDir
	if dir == "" {
		dir = "."
	}
	dir = filepath.Join(dir, "ambient")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create ambient state dir: %w", err)
	}
	for _, name := range ModeDirs {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			return nil, fmt.Errorf("create %s dir: %w", name, err)
		}
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		modes:     map[string]*ModeState{},
		tasks:     map[string]*Task{},
		bySess:    map[string]string{},
		stateDir:  dir,
		sessions:  d.Sessions,
		providers: d.Providers,
		cfg:       &configRef{Model: d.Model, SmallModel: d.SmallModel, Workdir: d.Workdir},
		hub:       d.Mobile,
		log:       d.Log,
		ctx:       ctx,
		cancel:    cancel,
		watching:  map[string]struct{}{},
	}
	m.load()
	if m.sessions != nil {
		m.reconcile(context.Background())
	}
	return m, nil
}

// Close stops all progress-watching goroutines.
func (m *Manager) Close() error {
	m.cancel()
	m.mu.Lock()
	m.closed = true
	m.watching = make(map[string]struct{})
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}

// statePath is the JSON file holding mode switches and task history.
func (m *Manager) statePath() string { return filepath.Join(m.stateDir, "state.json") }

// persisted is the on-disk shape of the manager's state.
type persisted struct {
	Modes map[string]*ModeState `json:"modes"`
	Tasks []*Task               `json:"tasks"`
}

func (m *Manager) load() {
	raw, err := os.ReadFile(m.statePath())
	if err != nil {
		for name := range ModeDirs {
			m.modes[name] = &ModeState{}
		}
		return
	}
	var p persisted
	if err := json.Unmarshal(raw, &p); err != nil {
		m.log.Warn("ambient state unreadable, starting fresh", "err", err)
		for name := range ModeDirs {
			m.modes[name] = &ModeState{}
		}
		return
	}
	for name := range ModeDirs {
		st := p.Modes[name]
		if st == nil {
			st = &ModeState{}
		}
		m.modes[name] = st
	}
	for _, task := range p.Tasks {
		if task == nil || task.ID == "" {
			continue
		}
		task.started = true
		m.tasks[task.ID] = task
		if task.SessionID != "" {
			m.bySess[task.SessionID] = task.ID
		}
	}
}

func (m *Manager) saveLocked() {
	p := persisted{Modes: m.modes, Tasks: make([]*Task, 0, len(m.tasks))}
	for _, t := range m.tasks {
		p.Tasks = append(p.Tasks, t)
	}
	sort.Slice(p.Tasks, func(i, j int) bool { return p.Tasks[i].CreatedAt.After(p.Tasks[j].CreatedAt) })
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return
	}
	tmp := m.statePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, m.statePath())
	}
}

// State returns a snapshot of the mode and recent tasks.
func (m *Manager) State() map[string]any {
	m.reconcile(context.Background())
	m.mu.RLock()
	defer m.mu.RUnlock()
	modes := make(map[string]ModeState, len(m.modes))
	for name, st := range m.modes {
		modes[name] = *st
	}
	tasks := make([]*Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		copy := *t
		tasks = append(tasks, &copy)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].CreatedAt.After(tasks[j].CreatedAt) })
	if len(tasks) > 50 {
		tasks = tasks[:50]
	}
	dirs := make(map[string]string, len(ModeDirs))
	for name, rel := range ModeDirs {
		dirs[name] = filepath.Join(m.stateDir, rel)
	}
	return map[string]any{"modes": modes, "tasks": tasks, "dirs": dirs}
}

// SetMode turns a mode on or off and optionally sets its model and hotkey.
// Unknown modes are rejected. The state is persisted synchronously so the shell
// can read it back after a restart.
func (m *Manager) SetMode(name string, enabled *bool, model *string, hotkey *string) error {
	if !IsMode(name) {
		return ErrUnknownMode
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.modes[name]
	if st == nil {
		st = &ModeState{}
		m.modes[name] = st
	}
	if enabled != nil {
		st.Enabled = *enabled
	}
	if model != nil {
		st.Model = strings.TrimSpace(*model)
	}
	if hotkey != nil {
		st.Hotkey = strings.TrimSpace(*hotkey)
	}
	m.saveLocked()
	return nil
}

// ModeEnabled reports whether a mode is currently on.
func (m *Manager) ModeEnabled(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if st := m.modes[name]; st != nil {
		return st.Enabled
	}
	return false
}

// modeModel resolves the model a mode's background tasks run with: the mode's
// own choice first, then the configured default model. Empty when neither is
// set, in which case session.Create falls back to the agent/config default.
func (m *Manager) modeModel(name string) string {
	m.mu.RLock()
	st := m.modes[name]
	m.mu.RUnlock()
	if st != nil && strings.TrimSpace(st.Model) != "" {
		return strings.TrimSpace(st.Model)
	}
	return m.cfg.Model
}

// WorkDir returns the directory a mode's tasks run in, creating it if needed.
func (m *Manager) WorkDir(name string) (string, error) {
	rel, ok := ModeDirs[name]
	if !ok {
		return "", ErrUnknownMode
	}
	dir := filepath.Join(m.stateDir, rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s dir: %w", name, err)
	}
	return dir, nil
}

// markdown 残留的清理规则：围栏代码块、行内代码、链接、强调、标题/列表前缀、分隔线。
// 通知卡片只有两行，原文里的标题符号和代码块会把真正的结论挤没。
var (
	mdFenceBlock = regexp.MustCompile("(?s)```.*?```")
	mdInlineCode = regexp.MustCompile("`([^`]*)`")
	mdLink       = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdBold       = regexp.MustCompile(`\*\*([^*]*)\*\*|__([^_]*)__`)
	mdItalic     = regexp.MustCompile(`\*([^*\n]*)\*|_([^_\n]*)_`)
	mdPrefix     = regexp.MustCompile(`^\s{0,3}(#{1,6}\s*|[-*+]\s+|>\s*|\d+\.\s*)`)
)

// briefFromAnswer distills a full markdown answer into one short line for the
// desktop notice: strip code/markup, keep the first meaningful sentences, cap
// the length. Returns "" when the answer has no readable prose at all.
func briefFromAnswer(md string) string {
	md = mdFenceBlock.ReplaceAllString(md, " ")
	lines := strings.Split(md, "\n")
	var picked []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "|") || strings.Trim(line, "-= ") == "" {
			continue // 表格行、水平分隔线
		}
		line = mdPrefix.ReplaceAllString(line, "")
		line = mdInlineCode.ReplaceAllString(line, "$1")
		line = mdLink.ReplaceAllString(line, "$1")
		line = mdBold.ReplaceAllString(line, "$1$2")
		line = mdItalic.ReplaceAllString(line, "$1$2")
		line = strings.TrimSpace(line)
		if line != "" {
			picked = append(picked, line)
		}
	}
	brief := strings.Join(picked, " ")
	brief = strings.Join(strings.Fields(brief), " ")
	if brief == "" {
		return ""
	}
	// 通知里两行足够，超过长度按 UTF-8 安全截断，避免半个中文字符。
	const maxRunes = 96
	runes := []rune(brief)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return brief
}

func (m *Manager) broadcast(task *Task, kind, message string) {
	m.mu.RLock()
	snapshot := *task
	m.mu.RUnlock()
	if m.hub == nil {
		return
	}
	m.hub.Broadcast(core.Event{
		Type: core.EvNotice,
		Data: map[string]any{
			"channel":     "ambient",
			"kind":        kind,
			"taskID":      snapshot.ID,
			"sessionID":   snapshot.SessionID,
			"mode":        snapshot.Mode,
			"status":      snapshot.Status,
			"message":     message,
			"progress":    snapshot.Progress,
			"input":       snapshot.Input,
			"result":      snapshot.Result,
			"resultBrief": snapshot.ResultBrief,
		},
	})
}

// CreateTask starts a background task in the given mode. The session is created
// with bypassPermissions (跳过审批) and the mode's own working directory, then
// the user's text is sent as the first prompt. A goroutine follows the session
// event bus and broadcasts progress and completion to the mobile SSE hub.
func (m *Manager) CreateTask(ctx context.Context, mode, input string) (*Task, error) {
	if !IsMode(mode) {
		return nil, ErrUnknownMode
	}
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("input is empty")
	}
	if m.sessions == nil || m.providers == nil {
		return nil, errors.New("ambient tasks need a running session and provider service")
	}
	dir, err := m.WorkDir(mode)
	if err != nil {
		return nil, err
	}
	meta, err := m.sessions.Create(ctx, session.CreateInput{
		Agent:    "build",
		Model:    m.modeModel(mode),
		Mode:     core.ModeBypass,
		Title:    fmt.Sprintf("[%s] %s", mode, core.ClipBytes(input, 40)),
		Location: dir,
		GroupID:  modeGroupID(mode),
	})
	if err != nil {
		return nil, fmt.Errorf("create ambient session: %w", err)
	}
	task := &Task{
		ID:        id.New("amb"),
		Mode:      mode,
		SessionID: meta.ID,
		Input:     input,
		Status:    core.StateRunning,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	m.mu.Lock()
	m.tasks[task.ID] = task
	m.bySess[meta.ID] = task.ID
	m.saveLocked()
	m.mu.Unlock()
	m.broadcast(task, "task.created", "已创建后台任务")

	// watch 必须在 Prompt 之前启动：EvPartDelta 是 ephemeral（不进 backlog），
	// 只有挂着实时订阅才收得到助手的结果文本。
	m.startWatch(task)
	// Prompt 会等 agent 真正接受这轮任务（建 turn、跑准入判断等），可能要几秒。
	// 不能让它堵在 HTTP 请求里——那样唤醒输入框会一直卡在「创建中」。会话与
	// 任务记录都已落盘，这里立刻返回，把发提示放到后台；失败由后台置错误态并广播。
	go func() {
		if err := m.sessions.Prompt(m.ctx, meta.ID, core.Prompt{Text: input, ID: id.New("prm")}); err != nil {
			m.failTask(task, "启动任务失败: "+err.Error())
		}
	}()
	return task, nil
}

// setStatus updates a task's state and broadcasts the change.
func (m *Manager) setStatus(task *Task, status, progress string) bool {
	m.mu.Lock()
	if !taskRunningLocked(task) || task.Status == status {
		m.mu.Unlock()
		return false
	}
	task.Status = status
	if progress != "" {
		task.Progress = progress
	}
	task.UpdatedAt = time.Now().UTC()
	m.saveLocked()
	m.mu.Unlock()
	m.broadcast(task, "task.status", progress)
	return true
}

func taskRunningLocked(task *Task) bool {
	return task.Status == core.StateRunning || task.Status == core.StatusRunning ||
		task.Status == core.StatusWaiting
}

func (m *Manager) markStarted(task *Task) {
	const progress = "任务正在后台执行"
	m.mu.Lock()
	if !taskRunningLocked(task) || task.started {
		m.mu.Unlock()
		return
	}
	task.started = true
	task.Progress = progress
	task.UpdatedAt = time.Now().UTC()
	m.saveLocked()
	m.mu.Unlock()
	m.broadcast(task, "task.status", progress)
}

func (m *Manager) startWatch(task *Task) {
	m.mu.Lock()
	_, watching := m.watching[task.SessionID]
	if m.closed || !taskRunningLocked(task) || watching {
		m.mu.Unlock()
		return
	}
	m.watching[task.SessionID] = struct{}{}
	m.wg.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		defer func() {
			m.mu.Lock()
			delete(m.watching, task.SessionID)
			m.mu.Unlock()
		}()
		m.watch(m.ctx, task)
	}()
}

// ReconcileSession corrects a task after deletion or a stopped watcher.
func (m *Manager) ReconcileSession(sessionID string) {
	m.reconcileSession(context.Background(), sessionID)
}

func (m *Manager) Reconcile() {
	m.reconcile(context.Background())
}

func (m *Manager) taskSession(ctx context.Context, sessionID string) (*session.Actor, error) {
	exists, err := m.sessions.SessionExists(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, store.ErrNotFound
	}
	return m.sessions.Get(ctx, sessionID)
}

func (m *Manager) reconcile(ctx context.Context) {
	if m.sessions == nil {
		return
	}
	m.reconcileMu.Lock()
	defer m.reconcileMu.Unlock()
	m.mu.RLock()
	ids := make([]string, 0, len(m.bySess))
	for sid := range m.bySess {
		ids = append(ids, sid)
	}
	m.mu.RUnlock()
	for _, sid := range ids {
		m.reconcileSessionLocked(ctx, sid)
	}
}

func (m *Manager) reconcileSession(ctx context.Context, sessionID string) {
	m.reconcileMu.Lock()
	defer m.reconcileMu.Unlock()
	m.reconcileSessionLocked(ctx, sessionID)
}

func (m *Manager) reconcileSessionLocked(ctx context.Context, sessionID string) {
	m.mu.RLock()
	taskID, ok := m.bySess[sessionID]
	task := m.tasks[taskID]
	running := ok && task != nil && taskRunningLocked(task)
	started := ok && task != nil && task.started
	m.mu.RUnlock()
	if !running {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	a, err := m.taskSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			m.failTask(task, "会话已删除，任务无法继续")
		} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			m.log.Debug("ambient task reconciliation deferred", "task", taskID, "error", err)
		}
		return
	}
	meta := a.Meta()
	switch meta.Status {
	case core.StatusError:
		m.failTask(task, "任务失败")
	case core.StatusIdle:
		if started {
			switch meta.LastTurnOutcome {
			case core.TurnOutcomeCancelled:
				m.failTask(task, "任务已取消")
			case core.TurnOutcomeFailed:
				m.failTask(task, "任务失败")
			default:
				m.finishTask(task)
			}
			return
		}
	default:
		m.markStarted(task)
	}
	m.mu.RLock()
	_, watching := m.watching[sessionID]
	m.mu.RUnlock()
	if !watching {
		m.startWatch(task)
	}
}

func (m *Manager) finishTask(task *Task) {
	if m.setStatus(task, core.StateDone, "任务已完成") {
		m.broadcast(task, "task.done", "任务已完成")
	}
}

func (m *Manager) failTask(task *Task, progress string) {
	if m.setStatus(task, core.StateError, progress) {
		m.broadcast(task, "task.failed", progress)
	}
}

// watch follows a task's session events and turns the meaningful ones into
// progress reports, ending with a completion notice. It purposely ignores token
// deltas: the desktop shell does not need every token, just enough to know the
// task is alive and what it is doing.
func (m *Manager) watch(ctx context.Context, task *Task) {
	if ctx.Err() != nil {
		return
	}
	a, err := m.taskSession(ctx, task.SessionID)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, store.ErrNotFound) {
			m.failTask(task, "会话已删除，任务无法继续")
		} else if ctx.Err() == nil {
			m.log.Debug("ambient task watch deferred", "task", task.ID, "error", err)
		}
		return
	}
	after := a.BusLast()
	sub, _, ok := a.Subscribe(after)
	if !ok {
		m.log.Debug("ambient task subscription fell behind", "task", task.ID)
		return
	}
	defer a.Unsubscribe(sub)
	switch a.Meta().Status {
	case core.StatusError:
		m.reconcileSession(ctx, task.SessionID)
		return
	case core.StatusRunning, core.StatusWaiting:
		m.markStarted(task)
	case core.StatusIdle:
		m.mu.RLock()
		started := task.started
		m.mu.RUnlock()
		if started {
			m.reconcileSession(ctx, task.SessionID)
			return
		}
	}
	// Subscribe at the current tail so earlier turns cannot complete this task.
	var answer strings.Builder
	lastReport := time.Now()
	report := func(ev core.Event, message string) {
		if time.Since(lastReport) < 20*time.Second {
			return
		}
		lastReport = time.Now()
		m.mu.Lock()
		task.Progress = message
		task.UpdatedAt = time.Now().UTC()
		m.saveLocked()
		m.mu.Unlock()
		m.broadcast(task, "task.progress", message)
	}
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case ev, ok := <-sub.C:
			if ctx.Err() != nil {
				return
			}
			if !ok {
				m.reconcileSession(ctx, task.SessionID)
				return
			}
			if done := m.handleEvent(task, ev, report, &answer); done {
				return
			}
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			m.mu.RLock()
			running := taskRunningLocked(task)
			m.mu.RUnlock()
			if running {
				a, err := m.taskSession(ctx, task.SessionID)
				if err != nil {
					m.reconcileSession(ctx, task.SessionID)
					return
				}
				switch a.Meta().Status {
				case core.StatusError:
					m.reconcileSession(ctx, task.SessionID)
					return
				case core.StatusIdle:
					m.mu.RLock()
					started := task.started
					m.mu.RUnlock()
					if started {
						m.reconcileSession(ctx, task.SessionID)
						return
					}
					m.broadcast(task, "task.heartbeat", "等待任务启动")
				default:
					m.markStarted(task)
					m.broadcast(task, "task.heartbeat", "任务仍在后台执行")
				}
			}
		case <-ctx.Done():
			return
		}
	}
}

// storeResult keeps the full markdown answer for the session history and a
// markdown-free, length-capped brief for the desktop notice.
func (m *Manager) storeResult(task *Task, raw string) {
	full := strings.TrimSpace(raw)
	if full == "" {
		return
	}
	m.mu.Lock()
	task.Result = full
	task.ResultBrief = briefFromAnswer(full)
	m.saveLocked()
	m.mu.Unlock()
}

// handleEvent applies one session event to a task. It returns true when the
// task has reached a terminal state and the watcher should stop.
func (m *Manager) handleEvent(task *Task, ev core.Event, report func(core.Event, string), answer *strings.Builder) bool {
	switch ev.Type {
	case core.EvPartDelta:
		// 只采助手正文：field=text 是给用户看的回答，reasoning/tool 等增量不是。
		if d, ok := ev.Data.(map[string]any); ok {
			if field, _ := d["field"].(string); field == "text" {
				if delta, _ := d["delta"].(string); delta != "" && answer != nil {
					answer.WriteString(delta)
				}
			}
		}
	case core.EvTurnStarted:
		m.markStarted(task)
	case core.EvTaskUpdated:
		report(ev, "任务计划有更新")
	case core.EvToolDelta:
		report(ev, "正在调用工具")
	case core.EvTurnFinished:
		m.markStarted(task)
		if answer != nil {
			m.storeResult(task, answer.String())
		}
		m.finishTask(task)
		return true
	case core.EvTurnFailed:
		m.markStarted(task)
		if answer != nil {
			m.storeResult(task, answer.String())
		}
		m.failTask(task, "任务失败")
		return true
	case core.EvSessionIdle:
		m.mu.RLock()
		started := task.started
		m.mu.RUnlock()
		if started {
			if answer != nil {
				m.storeResult(task, answer.String())
			}
			data, _ := ev.Data.(map[string]any)
			outcome, _ := data["outcome"].(string)
			switch outcome {
			case core.TurnOutcomeCancelled:
				m.failTask(task, "任务已取消")
			case core.TurnOutcomeFailed:
				m.failTask(task, "任务失败")
			default:
				m.finishTask(task)
			}
			return true
		}
	}
	return false
}

// Judge asks a small model whether the user's instruction should become a task.
// Wake calls it when the user submits an instruction from the wake prompt.
//
// mode picks which model answers. The mode keeps its own model in the state
// file, and that choice is the point of the setting: judging with the global
// default instead ignored it, and with no default set the judging landed on the
// built-in offline provider, which answers a prompt by echoing it — the echo then
// failed to parse as JSON, surfacing as "invalid character 'b'".
func (m *Manager) Judge(ctx context.Context, mode, text string) (*Suggestion, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("text is empty")
	}
	sum := sha256.Sum256([]byte(strings.ToLower(text)))
	key := hex.EncodeToString(sum[:8])

	if m.providers == nil {
		return nil, errors.New("ambient judgment needs a provider service")
	}
	model := ""
	if IsMode(mode) {
		model = m.modeModel(mode)
	}
	if model == "" {
		model = m.cfg.SmallModel
	}
	if model == "" {
		model = m.cfg.Model
	}
	if model == "" {
		return nil, errors.New("no model configured for ambient judgment")
	}
	// The offline provider exists so the whole pipeline runs without an API key. It
	// cannot answer — it echoes the prompt — so saying that beats a JSON parse error
	// naming a character the person never wrote.
	if info, ok := m.providers.Model(model); ok && info.Hidden {
		return nil, fmt.Errorf("判定模型是离线回显模型 %q，它不会真的回答；请在设置里为这个模式选一个可用模型", model)
	}
	stream, err := m.providers.Stream(ctx, model, provider.Request{
		Model:     model,
		MaxTokens: 400,
		// 指令放 system、正文单独作为一条 user 消息：拼成一段时长文本会被弱模型
		// 当成“和示例同一类的东西”一起抄回来。
		System: judgeSystem,
		Messages: []provider.Message{
			{Role: "user", Text: core.ClipBytes(text, 8000)},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("judge model: %w", err)
	}
	defer stream.Close()
	var out strings.Builder
	for {
		delta, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("judge model stream: %w", err)
		}
		if delta.Kind == provider.DeltaText {
			out.WriteString(delta.Text)
		}
	}
	s, err := parseJudgment(out.String())
	if err != nil {
		return nil, err
	}
	// 任务描述只用于“看起来是个任务：…”这条通知。模型把示例照抄回来或干脆留空时，
	// 用用户自己的原话顶上——那本来就是最准的任务描述。
	if s.Task == "" {
		s.Task = firstLine(text, 60)
	}
	s.DedupKey = key
	return s, nil
}

// judgeSystem is the instruction half of the judgment. It is kept as a system
// message and it names each key instead of showing a filled-in answer: a small
// model handed a complete example object copies its values verbatim (observed:
// every judgment came back with the example's reason, and even "今天天气不错"
// was judged a task), while a JSON template with placeholders like "bool" is
// copied into invalid JSON. A key list written as prose has neither failure.
const judgeSystem = `You are the task detector for a desktop coding assistant. You decide whether the user's message asks for work the assistant could do in the background: writing code, fixing a bug, analyzing data, drafting a document, running a command, or researching a topic.

Decide shouldCreate=false for ordinary chat, questions about the assistant itself, passwords, private notes, or anything without a clear actionable goal.

The user's message is the only thing you judge. Do not answer it, do not restate it as instructions to yourself.

Reply with exactly one JSON object and nothing else - no prose, no explanation, no code fence. It has exactly four keys:
- shouldCreate: true or false
- confidence: a number from 0 to 1
- reason: one short sentence in Chinese saying why you decided that
- task: one short sentence in Chinese describing the work, written as a statement of what to do`

// firstLine is the first non-empty line of s, clipped to n runes.
func firstLine(s string, n int) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > n {
			return string(r[:n]) + "…"
		}
		return line
	}
	return ""
}

// parseJudgment reads the judge model's reply into a Suggestion.
//
// Models wrap JSON in prose or a code fence even when told not to, so every
// balanced {...} in the reply is a candidate and the first one carrying a
// shouldCreate field wins. Values are coerced rather than demanded (a model may
// answer "true" as a string), but shouldCreate itself has to be readable: an
// unreadable verdict is reported instead of silently becoming "not a task",
// which is the difference between a visible failure and a mode that quietly
// never fires.
func parseJudgment(reply string) (*Suggestion, error) {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return nil, errors.New("判定模型没有返回任何内容")
	}
	for _, raw := range jsonObjects(trimmed) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			continue
		}
		verdict, ok := asBool(fields["shouldCreate"])
		if !ok {
			continue
		}
		s := &Suggestion{ShouldCreate: verdict}
		s.Confidence, _ = asFloat(fields["confidence"])
		s.Reason = asString(fields["reason"])
		s.Task = asString(fields["task"])
		if s.Task == "" {
			s.Task = s.Reason
		}
		return s, nil
	}
	return nil, fmt.Errorf("判定模型没有返回可读的 JSON（原文：%s）", core.ClipBytes(trimmed, 160))
}

// jsonObjects returns every balanced {...} region in s, outermost first at each
// nesting level. Braces inside JSON strings are skipped, so a reason of
// "用 {x} 占位" does not end the object early.
func jsonObjects(s string) []string {
	var out []string
	var starts []int
	inStr, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			if len(starts) > 0 {
				inStr = true
			}
		case '{':
			starts = append(starts, i)
		case '}':
			if n := len(starts); n > 0 {
				out = append(out, s[starts[n-1]:i+1])
				starts = starts[:n-1]
			}
		}
	}
	// 内层先闭合，所以这里把最外层的候选排到前面：完整的对象比它里面的
	// 片段更可能带上 shouldCreate。
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// asBool reads a JSON boolean, or a string spelling one.
func asBool(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		switch strings.ToLower(strings.TrimSpace(str)) {
		case "true", "yes", "1", "是":
			return true, true
		case "false", "no", "0", "否":
			return false, true
		}
	}
	return false, false
}

// asFloat reads a JSON number, or a string spelling one.
func asFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f, true
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(str), 64); err == nil {
			return v, true
		}
	}
	return 0, false
}

// asString reads a JSON string; anything else is treated as absent.
func asString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil {
		return ""
	}
	return strings.TrimSpace(str)
}

// DeleteTask removes finished task history without deleting its session. It tells
// the event bus about the deletion so a task centre or wake bar that is already
// open drops the row now instead of showing it until the next poll.
func (m *Manager) DeleteTask(taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	task, ok := m.tasks[taskID]
	if !ok {
		return store.ErrNotFound
	}
	switch task.Status {
	case core.StateDone, core.StateError, "failed":
	default:
		return ErrTaskRunning
	}
	delete(m.tasks, taskID)
	if task.SessionID != "" && m.bySess[task.SessionID] == taskID {
		delete(m.bySess, task.SessionID)
	}
	m.saveLocked()
	if m.hub != nil {
		m.hub.Broadcast(core.Event{
			Type: core.EvNotice,
			Data: map[string]any{"channel": "ambient", "kind": "tasks", "taskID": taskID},
		})
	}
	return nil
}

// Tasks returns the tasks held by the manager, newest first.
func (m *Manager) Tasks() []*Task {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		copy := *t
		out = append(out, &copy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// RecordNotice files a finished piece of work that was not one of the two
// ambient modes as a task the desktop notice queue already understands, so it
// reaches the same popup the wake watchdog uses instead of only a transcript
// notice nobody outside the app sees. The result is stored the way a wake task
// stores it: full markdown plus the short brief the card shows.
func (m *Manager) RecordNotice(title, input, raw string, failed bool) {
	full := strings.TrimSpace(raw)
	now := time.Now().UTC()
	task := &Task{
		ID:        id.New("ntc"),
		Mode:      NoticeMode,
		Input:     strings.TrimSpace(input),
		Status:    core.StateDone,
		Progress:  strings.TrimSpace(title),
		Result:    full,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if failed {
		task.Status = core.StateError
	}
	if full != "" {
		task.ResultBrief = briefFromAnswer(full)
	}
	m.mu.Lock()
	m.tasks[task.ID] = task
	m.saveLocked()
	m.mu.Unlock()
}

// ScopeToBatch keeps one round of work: every running task, plus the finished
// tasks since the newest running one was created. The notice card's count is the
// same set (completed + failed), and it describes "这一轮": an unbounded list
// left hours-old notices in it while the card said "3 项".
func (m *Manager) ScopeToBatch() *WakeWatchdogReport {
	return m.scopeToBatch(m.WakeWatchdog(""))
}

// scopeToBatch is the keep-one-round cut over any report that carries the running
// tasks: every running task, plus the finished tasks since the newest one.
func (m *Manager) scopeToBatch(report *WakeWatchdogReport) *WakeWatchdogReport {
	since := time.Time{}
	for _, task := range report.Running {
		if task.CreatedAt.After(since) {
			since = task.CreatedAt
		}
	}
	if since.IsZero() {
		return report
	}
	keep := func(list []*Task) []*Task {
		out := []*Task{}
		for _, task := range list {
			if task.CreatedAt.After(since) {
				out = append(out, task)
			}
		}
		return out
	}
	report.Completed = keep(report.Completed)
	report.Failed = keep(report.Failed)
	return report
}

// WakeWatchdog returns the tasks the desktop notice queue should see: wake-mode
// tasks, plus the notices other background work (a background skill, say) filed
// through RecordNotice so its result reaches the same popup. A shell that only
// watches while the wake mode is on asks for scope=notice and gets nothing else:
// a wake task from hours ago is not something to pop up now.
func (m *Manager) WakeWatchdog(scope string) *WakeWatchdogReport {
	return m.report(func(task *Task) bool {
		if scope == ScopeNotice {
			return task.Mode == NoticeMode
		}
		return task.Mode == ModeWake || task.Mode == NoticeMode
	})
}

// ScopeNotice narrows a report to notices alone.
const ScopeNotice = "notice"

// AllDone is the whole history the task centre lists: every finished wake task and
// every notice, newest first, with no round cut off. The list on screen is the one
// the person can delete from, so a finished task stays until it is either deleted
// here or does not exist any more — it must not vanish because some other task
// happened to be running at the time.
func (m *Manager) AllDone() *WakeWatchdogReport {
	return m.report(func(task *Task) bool {
		if task.Mode != ModeWake && task.Mode != NoticeMode {
			return false
		}
		return task.Status == core.StateDone || task.Status == core.StateError || task.Status == "failed"
	})
}

// report buckets the tasks keep accepts into running / completed / failed, newest
// first, after reconciling them against their sessions.
func (m *Manager) report(keep func(*Task) bool) *WakeWatchdogReport {
	m.Reconcile()
	report := &WakeWatchdogReport{
		Running:   []*Task{},
		Completed: []*Task{},
		Failed:    []*Task{},
	}
	for _, task := range m.Tasks() {
		if !keep(task) {
			continue
		}
		switch task.Status {
		case core.StateDone:
			report.Completed = append(report.Completed, task)
		case core.StateError, "failed":
			report.Failed = append(report.Failed, task)
		default:
			report.Running = append(report.Running, task)
		}
	}
	return report
}
