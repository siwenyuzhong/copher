package ambient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
	"copher/internal/store"
)

// The judge model used to be handed a placeholder-shaped template
// ({"shouldCreate":bool,...}) and copied it back verbatim, which failed as
// `invalid character 'b' looking for beginning of value`. These cases are what a
// real model actually writes: a fenced object, an object in prose, string
// booleans, and the old placeholder shape, which must fail readably rather than
// silently turn into "no task".
func TestParseJudgment(t *testing.T) {
	cases := []struct {
		name    string
		reply   string
		want    bool
		wantErr bool
	}{
		{
			name:  "bare object",
			reply: `{"shouldCreate":true,"confidence":0.9,"reason":"要改一个 bug","task":"修掉空指针"}`,
			want:  true,
		},
		{
			name:  "code fence and trailing prose",
			reply: "好的：\n```json\n{\"shouldCreate\": false, \"confidence\": 0.2, \"reason\": \"闲聊\", \"task\": \"\"}\n```\n以上。",
			want:  false,
		},
		{
			name:  "string boolean and string number",
			reply: `{"shouldCreate":"true","confidence":"0.7","reason":"有明确目标","task":"写文档"}`,
			want:  true,
		},
		{
			name:  "object after an unrelated object",
			reply: `先说明 {"note":"下面才是答案"} 然后 {"shouldCreate":true,"reason":"要跑命令","task":"跑测试"}`,
			want:  true,
		},
		{
			name:  "braces inside a string do not end the object",
			reply: `{"shouldCreate":true,"confidence":0.5,"reason":"用户提到 {占位符} 的写法","task":"改模板"}`,
			want:  true,
		},
		{
			name:  "task falls back to reason",
			reply: `{"shouldCreate":true,"reason":"只有理由没有任务"}`,
			want:  true,
		},
		{
			name:    "placeholder shape copied from the old prompt",
			reply:   `{"shouldCreate":bool,"confidence":0..1,"reason":"...","task":"..."}`,
			wantErr: true,
		},
		{
			name:    "empty reply",
			reply:   "   ",
			wantErr: true,
		},
		{
			name:    "prose only",
			reply:   "这看起来像是一个任务。",
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseJudgment(tc.reply)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got.ShouldCreate != tc.want {
				t.Fatalf("ShouldCreate = %v, want %v", got.ShouldCreate, tc.want)
			}
			if got.Task == "" {
				t.Fatal("Task must never be empty: the UI shows it as the offer")
			}
		})
	}
}

// A confidence the model spelled as a number must survive as one; a missing or
// unreadable one must not make the whole judgment fail.
func TestParseJudgmentConfidence(t *testing.T) {
	s, err := parseJudgment(`{"shouldCreate":true,"confidence":"0.65","reason":"要分析数据","task":"分析 csv"}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if s.Confidence != 0.65 {
		t.Fatalf("Confidence = %v, want 0.65", s.Confidence)
	}
	if s.Reason != "要分析数据" || s.Task != "分析 csv" {
		t.Fatalf("reason/task = %q/%q", s.Reason, s.Task)
	}
}

// The desktop notice has two lines. A full markdown answer buries the point
// under headings, fences and tables; briefFromAnswer must keep only prose.
func TestBriefFromAnswer(t *testing.T) {
	cases := []struct {
		name string
		md   string
		want string
	}{
		{
			name: "strips markdown keeps point",
			md:   "# 结论\n\n**结果是** 42，见 [文档](http://x)。\n\n- 第一步\n- 第二步\n\n| a | b |\n| - | - |",
			want: "结论 结果是 42，见 文档。 第一步 第二步",
		},
		{
			name: "drops fenced code",
			md:   "答案如下：\n\n```go\nfmt.Println(\"hello\")\n```\n\n就这么简单。",
			want: "答案如下： 就这么简单。",
		},
		{
			name: "empty for no prose",
			md:   "```\ncode only\n```\n---\n| a | b |",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := briefFromAnswer(tc.md); got != tc.want {
				t.Fatalf("briefFromAnswer = %q, want %q", got, tc.want)
			}
		})
	}
}

type ambientTestEnv struct {
	stateDir string
	cfg      *config.Config
	st       store.Store
	mgr      *session.Manager
}

func newAmbientTestEnv(t *testing.T) *ambientTestEnv {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_MODEL", "")
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenSQLite(filepath.Join(dir, "ambient.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := session.NewManager(st, cfg, log)
	t.Cleanup(func() {
		mgr.Close()
		_ = st.Close()
	})
	return &ambientTestEnv{stateDir: dir, cfg: cfg, st: st, mgr: mgr}
}

func (e *ambientTestEnv) createSession(t *testing.T, status string) string {
	t.Helper()
	meta, err := e.mgr.Create(context.Background(), session.CreateInput{Title: "wake fixture"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.SetStatus(status)
	return meta.ID
}

func writeAmbientState(t *testing.T, stateDir string, tasks ...*Task) {
	t.Helper()
	dir := filepath.Join(stateDir, "ambient")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(persisted{Modes: map[string]*ModeState{}, Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

type ambientFixedRunner struct{ err error }

func (r ambientFixedRunner) Run(context.Context, core.Host, core.Prompt) error { return r.err }

func ambientFixtureTask(sessionID, status string) *Task {
	now := time.Now().UTC()
	return &Task{
		ID: "amb_" + sessionID, Mode: ModeWake, SessionID: sessionID,
		Input: "fixture", Status: status, CreatedAt: now, UpdatedAt: now,
	}
}

func openAmbientForTest(t *testing.T, e *ambientTestEnv) *Manager {
	t.Helper()
	m, err := New(Deps{
		Sessions: e.mgr, StateDir: e.stateDir,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func persistedTaskStatus(t *testing.T, stateDir, taskID string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(stateDir, "ambient", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p persisted
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	for _, task := range p.Tasks {
		if task.ID == taskID {
			return task.Status
		}
	}
	t.Fatalf("task %q missing from persisted state", taskID)
	return ""
}

func waitAmbientStatus(t *testing.T, m *Manager, taskID, want string) *Task {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, task := range m.State()["tasks"].([]*Task) {
			if task.ID == taskID && task.Status == want {
				return task
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %q did not settle on %q: %+v", taskID, want, m.State()["tasks"])
	return nil
}

func TestCreatedWakeSessionUsesSeparatePresentationGroup(t *testing.T) {
	e := newAmbientTestEnv(t)
	providers, err := provider.NewRegistry(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Deps{
		Sessions: e.mgr, Providers: providers, StateDir: e.stateDir,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	task, err := m.CreateTask(context.Background(), ModeWake, "grouping fixture")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := e.st.GetSession(context.Background(), task.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.GroupID != modeGroupID(ModeWake) {
		t.Fatalf("wake session group = %q, want %q", stored.GroupID, modeGroupID(ModeWake))
	}
	if stored.ProjectID == "" {
		t.Fatal("wake session lost its permission project")
	}
}

func TestStartupReconcilesOrphanedAndFinishedTasks(t *testing.T) {
	e := newAmbientTestEnv(t)
	idle := e.createSession(t, core.StatusIdle)
	failed := e.createSession(t, core.StatusError)
	orphan := ambientFixtureTask("ses_deleted", core.StatusRunning)
	idleTask := ambientFixtureTask(idle, core.StatusRunning)
	failedTask := ambientFixtureTask(failed, core.StatusRunning)
	writeAmbientState(t, e.stateDir, orphan, idleTask, failedTask)

	openAmbientForTest(t, e)
	for taskID, want := range map[string]string{
		orphan.ID:     core.StateError,
		idleTask.ID:   core.StateDone,
		failedTask.ID: core.StateError,
	} {
		if got := persistedTaskStatus(t, e.stateDir, taskID); got != want {
			t.Errorf("persisted task %s = %q, want %q", taskID, got, want)
		}
	}
}

func TestStartupReattachesWatcherToRunningSession(t *testing.T) {
	e := newAmbientTestEnv(t)
	sid := e.createSession(t, core.StatusIdle)
	a, err := e.mgr.Get(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	a.Emit(core.EvSessionIdle, map[string]any{"sessionID": sid})
	a.SetStatus(core.StatusRunning)
	task := ambientFixtureTask(sid, core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m := openAmbientForTest(t, e)

	deadline := time.Now().Add(3 * time.Second)
	for {
		m.mu.RLock()
		_, watching := m.watching[sid]
		m.mu.RUnlock()
		if watching {
			break
		}
		if time.Now().After(deadline) {
			m.mu.RLock()
			current := *m.tasks[task.ID]
			m.mu.RUnlock()
			t.Fatalf("recovered running task did not reattach its session watcher: %+v", current)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := persistedTaskStatus(t, e.stateDir, task.ID); got != core.StatusRunning {
		t.Fatalf("an earlier turn's idle event completed the recovered task: %q", got)
	}
	a.SetStatus(core.StatusIdle)
	a.Emit(core.EvSessionIdle, map[string]any{"sessionID": sid})
	waitAmbientStatus(t, m, task.ID, core.StateDone)
}

func TestDeletingSessionFailsItsAmbientTask(t *testing.T) {
	e := newAmbientTestEnv(t)
	sid := e.createSession(t, core.StatusRunning)
	task := ambientFixtureTask(sid, core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m := openAmbientForTest(t, e)
	if err := e.mgr.Delete(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	got := waitAmbientStatus(t, m, task.ID, core.StateError)
	if got.Progress != "会话已删除，任务无法继续" {
		t.Fatalf("deleted session progress = %q", got.Progress)
	}
}

func TestDirectStoreDeletionFailsItsAmbientTask(t *testing.T) {
	e := newAmbientTestEnv(t)
	sid := e.createSession(t, core.StatusRunning)
	task := ambientFixtureTask(sid, core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m := openAmbientForTest(t, e)
	if err := e.st.DeleteSession(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	m.ReconcileSession(sid)
	got := waitAmbientStatus(t, m, task.ID, core.StateError)
	if got.Progress != "会话已删除，任务无法继续" {
		t.Fatalf("deleted session progress = %q", got.Progress)
	}
}

func TestClosingAmbientDoesNotFailRunningTasks(t *testing.T) {
	e := newAmbientTestEnv(t)
	sid := e.createSession(t, core.StatusRunning)
	task := ambientFixtureTask(sid, core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m, err := New(Deps{
		Sessions: e.mgr, StateDir: e.stateDir,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if got := persistedTaskStatus(t, e.stateDir, task.ID); got != core.StatusRunning {
		t.Fatalf("shutdown rewrote a live task as %q", got)
	}
}

func TestReconcileIgnoresACanceledContext(t *testing.T) {
	e := newAmbientTestEnv(t)
	task := ambientFixtureTask("ses_missing", core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m, err := New(Deps{
		StateDir: e.stateDir,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.sessions = e.mgr
	m.load()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.reconcileSession(ctx, task.SessionID)
	if got := persistedTaskStatus(t, e.stateDir, task.ID); got != core.StatusRunning {
		t.Fatalf("canceled reconciliation changed task to %q", got)
	}
}

func TestMissingSessionReconciliationIsIdempotent(t *testing.T) {
	e := newAmbientTestEnv(t)
	task := ambientFixtureTask("ses_missing", core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m := openAmbientForTest(t, e)
	m.Reconcile()
	m.Reconcile()
	got := waitAmbientStatus(t, m, task.ID, core.StateError)
	if got.Progress == "" {
		t.Fatal("orphan task has no explanation")
	}
}

func TestIdleSessionDoesNotFinishTaskBeforeTurnStarts(t *testing.T) {
	e := newAmbientTestEnv(t)
	sid := e.createSession(t, core.StatusIdle)
	task := ambientFixtureTask(sid, core.StatusRunning)
	writeAmbientState(t, e.stateDir, task)
	m, err := New(Deps{StateDir: e.stateDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	m.sessions = e.mgr
	m.load()
	m.mu.Lock()
	m.tasks[task.ID].started = false
	live := m.tasks[task.ID]
	m.mu.Unlock()

	m.reconcileSession(context.Background(), sid)
	if got := persistedTaskStatus(t, e.stateDir, task.ID); got != core.StatusRunning {
		t.Fatalf("idle session completed a task before its turn started: %q", got)
	}
	m.markStarted(live)
	m.reconcileSession(context.Background(), sid)
	if got := persistedTaskStatus(t, e.stateDir, task.ID); got != core.StateDone {
		t.Fatalf("idle session did not finish the started task: %q", got)
	}
}

func TestCanceledWakeTaskFailsInsteadOfCompleting(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "live watcher"
		if restart {
			name = "restart reconciliation"
		}
		t.Run(name, func(t *testing.T) {
			e := newAmbientTestEnv(t)
			e.mgr.SetRunner(ambientFixedRunner{err: context.Canceled})
			status := core.StatusRunning
			if restart {
				status = core.StatusIdle
			}
			sid := e.createSession(t, status)
			a, err := e.mgr.Get(context.Background(), sid)
			if err != nil {
				t.Fatal(err)
			}
			task := ambientFixtureTask(sid, core.StatusRunning)
			if restart {
				if err := a.Prompt(context.Background(), core.Prompt{ID: "p1", Text: "cancel me"}); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := a.WaitIdle(ctx); err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(3 * time.Second)
				for a.Meta().LastTurnOutcome != core.TurnOutcomeCancelled {
					if time.Now().After(deadline) {
						t.Fatal("cancelled outcome was not persisted")
					}
					time.Sleep(time.Millisecond)
				}
			}
			writeAmbientState(t, e.stateDir, task)
			m := openAmbientForTest(t, e)
			if !restart {
				if err := a.Prompt(context.Background(), core.Prompt{ID: "p1", Text: "cancel me"}); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := a.WaitIdle(ctx); err != nil {
					t.Fatal(err)
				}
			}
			got := waitAmbientStatus(t, m, task.ID, core.StateError)
			if got.Progress != "任务已取消" {
				t.Fatalf("cancelled task progress = %q", got.Progress)
			}
		})
	}
}

func TestWakeWatchdogGroupsOnlyWakeTasks(t *testing.T) {
	e := newAmbientTestEnv(t)
	running := ambientFixtureTask("ses_running", core.StatusRunning)
	done := ambientFixtureTask("ses_done", core.StateDone)
	failed := ambientFixtureTask("ses_failed", core.StateError)
	other := ambientFixtureTask("ses_other", core.StatusRunning)
	other.Mode = "other"
	writeAmbientState(t, e.stateDir, running, done, failed, other)
	m, err := New(Deps{StateDir: e.stateDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	report := m.WakeWatchdog()
	if len(report.Running) != 1 || report.Running[0].ID != running.ID {
		t.Fatalf("running wake tasks = %+v", report.Running)
	}
	if len(report.Completed) != 1 || report.Completed[0].ID != done.ID {
		t.Fatalf("completed wake tasks = %+v", report.Completed)
	}
	if len(report.Failed) != 1 || report.Failed[0].ID != failed.ID {
		t.Fatalf("failed wake tasks = %+v", report.Failed)
	}
}

// A background skill's result has no session of its own in ambient, so it can
// only reach the desktop notice through the watchdog report. Without this it
// arrived as an in-transcript notice nobody was looking at.
func TestNoticeReachesWatchdog(t *testing.T) {
	e := newAmbientTestEnv(t)
	m, err := New(Deps{StateDir: e.stateDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	m.RecordNotice("后台技能 watch-task 已完成：watch-task", "看看任务跑得怎么样", "**结论**\n\n## 两个任务在跑\n- 一个卡在审批", false)
	m.RecordNotice("后台技能 watch-task 失败：watch-task", "看看任务", "连不上服务器", true)

	report := m.WakeWatchdog()
	if len(report.Completed) != 1 {
		t.Fatalf("completed = %+v", report.Completed)
	}
	got := report.Completed[0]
	if got.Mode != NoticeMode {
		t.Fatalf("mode = %q, want %q", got.Mode, NoticeMode)
	}
	if got.Result == "" || got.ResultBrief == "" {
		t.Fatalf("the notice carries no result for the card: %+v", got)
	}
	// 卡片只有两行，markdown 标记不能原样进去。
	if strings.Contains(got.ResultBrief, "**") || strings.Contains(got.ResultBrief, "##") {
		t.Fatalf("brief still carries markdown: %q", got.ResultBrief)
	}
	if len(report.Failed) != 1 || report.Failed[0].Mode != NoticeMode {
		t.Fatalf("failed = %+v", report.Failed)
	}
}

func TestDeleteTaskPersistsWithoutDeletingSession(t *testing.T) {
	e := newAmbientTestEnv(t)
	sid := e.createSession(t, core.StatusError)
	task := ambientFixtureTask(sid, core.StateError)
	writeAmbientState(t, e.stateDir, task)
	m := openAmbientForTest(t, e)

	if err := m.DeleteTask(task.ID); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if got := m.Tasks(); len(got) != 0 {
		t.Fatalf("task still present after deletion: %+v", got)
	}
	exists, err := e.mgr.SessionExists(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("deleting task history deleted its session")
	}
	m.mu.RLock()
	_, indexed := m.bySess[sid]
	m.mu.RUnlock()
	if indexed {
		t.Fatal("deleted task remains in the session index")
	}
	raw, err := os.ReadFile(filepath.Join(e.stateDir, "ambient", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p persisted
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Tasks) != 0 {
		t.Fatalf("deleted task was persisted: %+v", p.Tasks)
	}
}

func TestDeleteTaskRejectsActiveAndMissingTasks(t *testing.T) {
	e := newAmbientTestEnv(t)
	running := ambientFixtureTask("ses_running", core.StatusRunning)
	waiting := ambientFixtureTask("ses_waiting", core.StatusWaiting)
	done := ambientFixtureTask("ses_done", core.StateDone)
	writeAmbientState(t, e.stateDir, running, waiting, done)
	m, err := New(Deps{StateDir: e.stateDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })

	for _, task := range []*Task{running, waiting} {
		if err := m.DeleteTask(task.ID); !errors.Is(err, ErrTaskRunning) {
			t.Fatalf("DeleteTask(%s) = %v, want ErrTaskRunning", task.ID, err)
		}
	}
	if err := m.DeleteTask("amb_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteTask(missing) = %v, want ErrNotFound", err)
	}
	if err := m.DeleteTask(done.ID); err != nil {
		t.Fatalf("DeleteTask(done): %v", err)
	}
}
