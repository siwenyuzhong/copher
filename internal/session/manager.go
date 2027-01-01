package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/event"
	"copher/internal/hooks"
	"copher/internal/id"
	"copher/internal/mobile"
	"copher/internal/push"
	"copher/internal/store"
	"copher/internal/undo"
)

// ErrLimit is returned when the resident session limit is reached.
var ErrLimit = errors.New("session limit reached")

// CreateInput specifies a new session.
type CreateInput struct {
	Agent    string `json:"agent"`
	Model    string `json:"model"`
	Title    string `json:"title"`
	Mode     string `json:"mode"`
	ParentID string `json:"parentID"`
	Location string `json:"location"`
	// SandboxRoot confines this session's tools to one directory. Empty means the
	// workspace's root; a session working in a private copy of the repository gets the
	// copy, so it cannot reach the tree it was copied from by naming it.
	SandboxRoot string `json:"sandboxRoot,omitempty"`
	// ProjectID is the tenant the session belongs to. Empty means this server's own
	// project; an API key scoped to a tenant names that tenant here, so a session a
	// client creates is a session that client can list afterwards.
	ProjectID string `json:"projectID,omitempty"`
	// GroupID separates background sessions in history without changing their permission tenant.
	GroupID string `json:"-"`
	// Depth is the subagent chain length above the new session; 0 for a top-level one.
	Depth int `json:"depth"`
	// SkillLine marks the new session as a background skill's execution line; its
	// prompts are machine text whose @ids are documentation, not new requests.
	SkillLine bool `json:"skillLine,omitempty"`
	// UserID is the account the session belongs to. Empty means no account behind
	// the credential (master token, scheduled job): the session stays visible to
	// every account, matching the ownerless rows from before isolation.
	UserID string `json:"-"`
}

// Manager owns session actors and their persistence lifecycle.
type Manager struct {
	store   store.Store
	cfg     *config.Config
	log     *slog.Logger
	busSize int

	baseCtx context.Context
	cancel  context.CancelFunc

	reg *registry
	sf  singleflight.Group

	// askWait is how long a question waits for an answer while somebody is watching
	// this session. NewManager sets it to defaultAskTimeout; tests that would rather
	// not sit through ten minutes of silence lower it.
	askWait time.Duration

	mu     sync.RWMutex
	runner core.Runner
	// runtimes are the external agent programs a session may run in instead of
	// the built-in engine, keyed by the name an agent config names. The built-in
	// runner stays the default: only an agent that asked for a runtime gets one,
	// and only while that runtime reports itself available, so a missing binary
	// degrades to the engine rather than failing every turn of that agent.
	runtimes map[string]runtimeEntry
	// instantSkill answers a prompt made only of @mentions of skills that run on
	// their own line (watch-task and friends). The desktop has no TUI-side
	// interception, so without this the prompt lands in the inbox behind the
	// current turn and the "independent" skill waits for that turn to finish.
	// Returning true means the call was handled and the prompt must not be
	// queued or started as a normal turn.
	instantSkill func(context.Context, core.Host, string) bool
	undo         *undo.Journal
	hooks        *hooks.Runner
	// autoDec answers permission requests without a client, so a headless run
	// cannot hang on an approval nobody is watching.
	autoDec func(core.PermissionRequest) core.Decision
	// release lets the runtime clean up whatever a deleted conversation owns
	// outside the store, such as the shells and terminals it left running.
	release func(scope string)
	// push is the FCM manager that notifies mobile devices of permission
	// requests. Nil when push is disabled; the actor treats nil as "no push".
	push *push.Manager
	// mobile is the cross-session SSE bridge the mobile client subscribes to.
	// The actor broadcasts permission requests to it directly, as the self-built
	// replacement for FCM. Nil means no mobile bridge is installed.
	mobile *mobile.Hub
}

// SetPush installs the push manager that sends permission notifications to
// mobile devices. A nil value restores the no-push default.
func (m *Manager) SetPush(p *push.Manager) {
	m.mu.Lock()
	m.push = p
	m.mu.Unlock()
}

// Push returns the current push manager, or nil if none is installed.
func (m *Manager) Push() *push.Manager {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.push
}

// SetMobile installs the cross-session SSE bridge the mobile client subscribes to.
// A nil value restores the no-mobile-bridge default.
func (m *Manager) SetMobile(h *mobile.Hub) {
	m.mu.Lock()
	m.mobile = h
	m.mu.Unlock()
}

// Mobile returns the current mobile bridge, or nil if none is installed.
func (m *Manager) Mobile() *mobile.Hub {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mobile
}

// SetProcessReaper installs the cleanup a deleted or closed conversation needs.
func (m *Manager) SetProcessReaper(fn func(scope string)) {
	m.mu.Lock()
	m.release = fn
	m.mu.Unlock()
}

// releaseScope hands a conversation's owned processes to the reaper, if there is
// one. Deleting a chat must not leave a shell serving a port behind.
func (m *Manager) releaseScope(scope string) {
	m.mu.RLock()
	fn := m.release
	m.mu.RUnlock()
	if fn != nil {
		fn(scope)
	}
}

// SetAutoDecision installs a permission responder used when policy says "ask".
// The CLI sets it for non-interactive runs; a nil function restores the blocking
// approval flow.
func (m *Manager) SetAutoDecision(fn func(core.PermissionRequest) core.Decision) {
	m.mu.Lock()
	m.autoDec = fn
	m.mu.Unlock()
}

// AutoDecision returns the hook that answers a permission request with nobody in the room.
//
// A caller that installs its own needs this to put the previous one back: a quest runs for
// an hour inside a process that also serves a person who expects to be asked, and leaving
// the quest's responder installed after it stops would answer for that person silently.
func (m *Manager) AutoDecision() func(core.PermissionRequest) core.Decision {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.autoDec
}

func (m *Manager) autoDecision(req core.PermissionRequest) (core.Decision, bool) {
	m.mu.RLock()
	fn := m.autoDec
	m.mu.RUnlock()
	if fn == nil {
		return "", false
	}
	return fn(req), true
}

// NewManager builds a manager and starts its eviction loop.
func NewManager(st store.Store, cfg *config.Config, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		store:   st,
		cfg:     cfg,
		log:     log,
		busSize: cfg.Server.RingSize,
		baseCtx: ctx,
		cancel:  cancel,
		reg:     newRegistry(),
	}
	if m.busSize <= 0 {
		m.busSize = 512
	}
	m.askWait = defaultAskTimeout
	go m.evictLoop()
	return m
}

// SetRunner attaches the agent engine.
func (m *Manager) SetRunner(r core.Runner) {
	m.mu.Lock()
	m.runner = r
	m.mu.Unlock()
}

func (m *Manager) agentRunner() core.Runner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.runner
}

// runtimeEntry is one external runtime a session may be routed to.
type runtimeEntry struct {
	runner    core.Runner
	available func() bool
}

// SetRuntime registers an external agent runtime under the name an agent
// config uses. Available is consulted per turn rather than at registration,
// because the binary can be installed or removed while the server runs and a
// turn is the first place that would notice.
func (m *Manager) SetRuntime(name string, r core.Runner, available func() bool) {
	m.mu.Lock()
	if m.runtimes == nil {
		m.runtimes = map[string]runtimeEntry{}
	}
	m.runtimes[name] = runtimeEntry{runner: r, available: available}
	m.mu.Unlock()
}

// runnerFor returns the runner a session's agent asks for.
//
// The agent's Runtime field names an external program; anything else — empty,
// unknown, or a runtime whose binary is not on this machine — falls back to the
// built-in engine. That fallback is deliberate rather than an error: an agent
// configured for a runtime that is not installed should still answer, and a
// turn that fails with "binary not found" reads to a person as the assistant
// being broken rather than as one feature being unavailable.
func (m *Manager) runnerFor(agent string) core.Runner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if name := m.runtimeFor(agent); name != "" {
		if entry, ok := m.runtimes[name]; ok && entry.runner != nil {
			if entry.available == nil || entry.available() {
				return entry.runner
			}
		}
	}
	return m.runner
}

// runtimeFor reads the runtime an agent config names. It takes the read lock
// itself or not at all; callers below hold it.
func (m *Manager) runtimeFor(agent string) string {
	if m.cfg == nil {
		return ""
	}
	if ag, ok := m.cfg.Agent(agent); ok {
		return ag.Runtime
	}
	return ""
}

// SetInstantSkill installs the hook that answers standalone @mentions of
// background skills outside the normal turn queue. Nil disables it.
func (m *Manager) SetInstantSkill(fn func(context.Context, core.Host, string) bool) {
	m.mu.Lock()
	m.instantSkill = fn
	m.mu.Unlock()
}

func (m *Manager) instantSkillFor(ctx context.Context, h core.Host, text string) bool {
	m.mu.RLock()
	fn := m.instantSkill
	m.mu.RUnlock()
	return fn != nil && fn(ctx, h, text)
}

// Config returns the server configuration.
func (m *Manager) Config() *config.Config { return m.cfg }

// SetUndo attaches the file journal that /undo and /redo step through.
func (m *Manager) SetUndo(j *undo.Journal) {
	m.mu.Lock()
	m.undo = j
	m.mu.Unlock()
}

// Undo returns the attached journal, or nil.
func (m *Manager) Undo() *undo.Journal {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.undo
}

// SetHooks attaches the lifecycle hooks.
func (m *Manager) SetHooks(r *hooks.Runner) {
	m.mu.Lock()
	m.hooks = r
	m.mu.Unlock()
}

// sessionStart fires the SessionStart hooks for a session that just began. What
// a hook has to say is shown to the user; refusing a session that already exists
// would leave nowhere to put the reason.
func (m *Manager) sessionStart(meta core.Session) {
	m.mu.RLock()
	r := m.hooks
	m.mu.RUnlock()
	if r == nil || !r.Enabled() {
		return
	}
	v := r.Run(m.baseCtx, hooks.SessionStart, hooks.Payload{
		SessionID: meta.ID, Workdir: meta.Location, Prompt: meta.Title,
	})
	if len(v.Notes) == 0 {
		return
	}
	if a, ok := m.reg.get(meta.ID); ok {
		a.Emit(core.EvNotice, map[string]any{"level": "info", "message": strings.Join(v.Notes, "\n")})
	}
}

// Store returns the backing store.
func (m *Manager) Store() store.Store { return m.store }

// Create makes a new session and starts its actor.
func (m *Manager) Create(ctx context.Context, in CreateInput) (core.Session, error) {
	if max := m.cfg.Limits.MaxSessions; max > 0 && m.reg.len() >= max {
		return core.Session{}, fmt.Errorf("%w (limit %d)", ErrLimit, max)
	}
	agentName := in.Agent
	if agentName == "" {
		agentName = m.cfg.DefaultAgent
	}
	ag, ok := m.cfg.Agent(agentName)
	if !ok {
		return core.Session{}, fmt.Errorf("unknown agent %q", agentName)
	}
	if ag.Mode == "internal" {
		return core.Session{}, fmt.Errorf("agent %q cannot be used for sessions", agentName)
	}
	model := in.Model
	if model == "" {
		model = ag.Model
	}
	if model == "" {
		model = m.cfg.Model
	}
	loc := in.Location
	if loc == "" {
		loc = m.cfg.Workdir
	}
	// 没带目录的会话落在系统临时目录下的一个专属子目录里，而不是 serve -dir 那个
	// 工作区：桌面端「新任务」在选工作区之前就能直接发，没人想在启动 copher 的
	// 那个仓库里不知不觉建出一堆会话、改到里面的文件。专属子目录（copher-sessions）
	// 既是所有者能写的地方，也让这些会话的文件不乱撒在 /tmp 根上。
	if in.Location == "" {
		scratch, err := EnsureScratch()
		if err != nil {
			return core.Session{}, err
		}
		loc = scratch
	}
	mode := in.Mode
	if mode == "" {
		mode = core.ModeDefault
	}
	if !core.ModeValid(mode) {
		return core.Session{}, fmt.Errorf("unknown permission mode %q", mode)
	}
	now := time.Now().UTC()
	project := m.cfg.Project
	if in.ProjectID != "" {
		project = in.ProjectID
	}
	meta := core.Session{
		ID:          id.New("ses"),
		ProjectID:   project,
		UserID:      strings.TrimSpace(in.UserID),
		GroupID:     strings.TrimSpace(in.GroupID),
		Location:    loc,
		SandboxRoot: in.SandboxRoot,
		ParentID:    in.ParentID,
		Depth:       in.Depth,
		SkillLine:   in.SkillLine,
		Title:       in.Title,
		Agent:       agentName,
		Model:       model,
		Mode:        mode,
		Status:      core.StatusIdle,
		Revision:    1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := m.store.CreateSession(ctx, meta); err != nil {
		return core.Session{}, err
	}
	approvals, _ := m.store.ListApprovals(ctx, meta.ProjectID)
	a := newActor(m, meta, nil, 0, approvals)
	m.reg.add(a)
	a.start()
	a.Save(core.EvSessionCreated, meta)
	m.sessionStart(meta)
	return meta, nil
}

// ForkInput selects the history to copy into a new session.
type ForkInput struct {
	MessageID string `json:"messageID"`
	Title     string `json:"title"`
}

// Fork creates an independent session from another session's history. When
// MessageID is set, only messages up to and including it are copied.
func (m *Manager) Fork(ctx context.Context, sid string, in ForkInput) (core.Session, error) {
	src, err := m.Get(ctx, sid)
	if err != nil {
		return core.Session{}, err
	}
	msgs := src.Messages()
	if in.MessageID != "" {
		idx := -1
		for i, msg := range msgs {
			if msg.ID == in.MessageID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return core.Session{}, fmt.Errorf("message %q not found in session", in.MessageID)
		}
		msgs = msgs[:idx+1]
	}
	parent := src.Meta()
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = strings.TrimSpace(parent.Title)
		if title == "" {
			title = "session"
		}
		title += " (fork)"
	}
	meta, err := m.Create(ctx, CreateInput{
		Agent:     parent.Agent,
		Model:     parent.Model,
		Title:     title,
		Mode:      parent.Mode,
		Location:  parent.Location,
		ProjectID: parent.ProjectID,
		GroupID:   parent.GroupID,
	})
	if err != nil {
		return core.Session{}, err
	}
	dst, err := m.Get(ctx, meta.ID)
	if err != nil {
		return core.Session{}, err
	}
	for _, msg := range msgs {
		cp := msg.Clone()
		cp.ID = id.New("msg")
		cp.SessionID = meta.ID
		dst.AppendMessage(cp)
	}
	return dst.Meta(), nil
}

// Move changes a session's working directory. It refuses to move a session
// while a turn is running or prompts are queued.
func (m *Manager) Move(ctx context.Context, sid, location string) (core.Session, error) {
	location = strings.TrimSpace(location)
	if location == "" {
		return core.Session{}, errors.New("location is empty")
	}
	abs, err := filepath.Abs(location)
	if err != nil {
		return core.Session{}, fmt.Errorf("invalid location: %w", err)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return core.Session{}, fmt.Errorf("location must be an existing directory: %w", err)
	}
	if !st.IsDir() {
		return core.Session{}, errors.New("location must be an existing directory")
	}
	a, err := m.Get(ctx, sid)
	if err != nil {
		return core.Session{}, err
	}
	if err := a.MoveTo(abs); err != nil {
		return core.Session{}, err
	}
	return a.Meta(), nil
}

// ScratchLocation is the directory a session works in when it was created without
// one: a folder of its own under the system temp directory, which is /tmp on Unix
// and %TEMP% on Windows. The same call answers both, so a fresh task on a Windows
// machine does not land in a Unix path that does not exist there. It is exported
// because /api/config reports it: the composer names the directory a new task will
// use before the task exists, and only this call knows which temp directory that is.
func ScratchLocation() string {
	return filepath.Join(os.TempDir(), "copher-sessions")
}

// IsScratchLocation reports whether dir is the scratch workspace. The client is
// told this path before the first session lands there, so a draft that pins it
// as its location is asking for a directory that may not have been made yet.
func IsScratchLocation(dir string) bool {
	return filepath.Clean(dir) == ScratchLocation()
}

// EnsureScratch makes the scratch workspace exist and returns it. Creating it is
// the session layer's job — a task that arrives without a location gets it lazily —
// but the same directory is reported to the client up front, so a draft that names
// it explicitly must be able to rely on this call rather than on os.Stat.
func EnsureScratch() (string, error) {
	loc := ScratchLocation()
	if err := os.MkdirAll(loc, 0o700); err != nil {
		return "", fmt.Errorf("create scratch workspace %s: %w", loc, err)
	}
	return loc, nil
}

// SetProjectFiles moves a session to another project on disk — the tenant it lists
// under and whose usage its turns are filed as. The caller owns the policy of when
// that is right (moving a session into another workspace); this only keeps it.
func (m *Manager) SetProject(ctx context.Context, sid, project string) (core.Session, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return core.Session{}, errors.New("project is empty")
	}
	a, err := m.Get(ctx, sid)
	if err != nil {
		return core.Session{}, err
	}
	if err := a.SetProject(project); err != nil {
		return core.Session{}, err
	}
	return a.Meta(), nil
}

// SessionExists checks persistence even if retention left an actor resident.
func (m *Manager) SessionExists(ctx context.Context, sid string) (bool, error) {
	_, err := m.store.GetSession(ctx, sid)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Get loads a session actor, creating it from persistence if needed.
func (m *Manager) Get(ctx context.Context, sid string) (*Actor, error) {
	if a, ok := m.reg.get(sid); ok {
		a.Touch()
		return a, nil
	}
	v, err, _ := m.sf.Do(sid, func() (any, error) {
		if a, ok := m.reg.get(sid); ok {
			return a, nil
		}
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		meta, err := m.store.GetSession(loadCtx, sid)
		if err != nil {
			return nil, err
		}
		msgs, err := m.store.Messages(loadCtx, sid)
		if err != nil {
			return nil, err
		}
		seq, err := m.store.LastSeq(loadCtx, sid)
		if err != nil {
			return nil, err
		}
		approvals, _ := m.store.ListApprovals(loadCtx, meta.ProjectID)
		a := newActor(m, meta, msgs, seq, approvals)
		// A turn running in another process is watched, not recovered: its open
		// parts belong to a run still in flight. The observer relays the durable
		// log onto this actor's bus and takes the session back when the owner ends.
		if m.foreignOwner(meta) {
			a.observing = true
			m.reg.add(a)
			a.start()
			go a.observe()
			return a, nil
		}
		// Before anything can ask this session what it thinks happened: close the
		// turn a killed process left open, and take the queue back from the record.
		// If the record still says mid-turn, read it once more first — an owner that
		// finished while this load was in flight must not be mistaken for one that
		// died, and the freshest record is what reconcile has to judge.
		if meta.Status == core.StatusRunning || meta.Status == core.StatusWaiting {
			a.refreshFromStore()
		}
		recovered := a.reconcileAfterLoad()
		m.reg.add(a)
		a.start()
		if recovered > 0 {
			// Nothing else sets a recovered queue going: the turn that would have
			// finished and handed it over belongs to a process that is gone.
			a.post(command{kind: cmdStartQueued})
		}
		return a, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*Actor), nil
}

// List returns a page of sessions. A userID scopes the page to that account's
// rows plus the ownerless ones; empty lists everything (admin, scheduler).
func (m *Manager) List(ctx context.Context, projectID, userID string, limit int, cursor string) ([]core.Session, string, error) {
	return m.store.ListSessionsUser(ctx, projectID, userID, limit, cursor)
}

// Delete stops a session and removes its persisted data.
func (m *Manager) Delete(ctx context.Context, sid string) error {
	// SessionEnd is a notification hook: the session is already being torn down,
	// so a verdict cannot keep it alive. Best effort — a broken hook never leaves
	// a session undeleted.
	if m.hooks != nil && m.hooks.Enabled() {
		_ = m.hooks.Run(ctx, hooks.SessionEnd, hooks.Payload{SessionID: sid, Workdir: m.cfg.Root})
	}
	if a, ok := m.reg.get(sid); ok {
		a.Stop()
		select {
		case <-a.Done():
		case <-time.After(10 * time.Second):
			m.log.Warn("session did not stop cleanly", "session", sid)
		}
		m.reg.remove(sid)
	}
	m.releaseScope(sid)
	if err := m.store.DeleteSession(ctx, sid); err != nil {
		return err
	}
	// A conversation deleted on the desktop must vanish from a phone's task list
	// at once. The phone keeps one cross-session SSE open, so tell it here instead
	// of waiting for the user to leave and re-enter the tab. Nil hub is a no-op.
	if hub := m.Mobile(); hub != nil {
		hub.Broadcast(core.Event{
			Type: core.EvSessionDeleted,
			Data: map[string]any{"sessionID": sid},
		})
	}
	return nil
}

// Wait waits for a session to become idle.
func (m *Manager) Wait(ctx context.Context, sid string, timeout time.Duration) error {
	a, err := m.Get(ctx, sid)
	if err != nil {
		return err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return a.WaitIdle(ctx)
}

// Prompt submits a prompt to a session.
func (m *Manager) Prompt(ctx context.Context, sid string, p core.Prompt) error {
	a, err := m.Get(ctx, sid)
	if err != nil {
		return err
	}
	return a.Prompt(ctx, p)
}

// agentBudget is how many subagent levels an agent may open: -1 means unlimited.
func (m *Manager) agentBudget(agentName string) int {
	ag, ok := m.cfg.Agent(agentName)
	if !ok {
		return 1
	}
	return ag.DepthBudget()
}

// maxNestingDepth is the hard ceiling on how deep a delegation tree may go,
// whatever budget an agent or a fresh line was given. It is the real nesting, not
// the budget: a background line restarts the budget but is still one more level.
const maxNestingDepth = 8

// childDepth is the depth stamped on a spawned session: one level below its
// caller, always. A fresh line does not reset it — see delegatable: the depth is
// what keeps a self-spawning skill from descending forever, so it has to count the
// real tree rather than the budget the line was handed.
func childDepth(parent core.Session) int {
	return parent.Depth + 1
}

// Spawn creates a child session, runs it to completion and returns its final
// assistant text plus the actions that produced it. While it runs, the child's
// ephemeral events are forwarded to opts.OnDelta: progress arrives, but nothing is
// added to the parent's history, so a chatty child cannot bloat the transcript.
//
// opts.Isolate sends the child into a private copy of the working tree instead of
// the shared one, and its changes come back as a patch.
func (m *Manager) Spawn(ctx context.Context, parent core.Session, agentName, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
	if err := m.delegatable(parent, agentName, opts.FreshLine); err != nil {
		return core.SpawnResult{}, err
	}
	if !opts.Isolate {
		return m.spawn(ctx, parent, agentName, prompt, opts, runAt{location: parent.Location})
	}
	return m.spawnIsolated(ctx, parent, agentName, prompt, opts)
}

// delegatable is what every child run answers before anything is opened: a chain
// that has spent its depth, or an agent that is not for delegation, says so here
// rather than after a checkout has been made. A fresh line (a background skill
// watching work elsewhere) starts a new chain at depth 0, so it is never refused
// for the caller's spent budget; only the agent's existence and mode still apply.
//
// The ceiling below applies to a fresh line as well, and it is on the real nesting
// rather than on the budget: a background skill spawned from a background skill is
// still one more level of the same tree, however independent each line is meant to
// be. Without it a skill that is itself handed a @ of that skill descends without
// end — each level re-spawning the next, each prompt carrying a copy of the body —
// which is not a hypothetical: one afternoon of it left a thousand child sessions
// and 4 GB of duplicated prompts in a single database.
func (m *Manager) delegatable(parent core.Session, agentName string, freshLine bool) error {
	if parent.Depth >= maxNestingDepth {
		return fmt.Errorf(
			"subagent depth limit reached: %s sits at depth %d and may open %d level(s)",
			parent.Agent, parent.Depth, maxNestingDepth)
	}
	if !freshLine {
		budget := m.agentBudget(parent.Agent)
		if budget >= 0 && parent.Depth >= budget {
			return fmt.Errorf(
				"subagent depth limit reached: %s sits at depth %d and may open %d level(s)",
				parent.Agent, parent.Depth, budget)
		}
	}
	ag, ok := m.cfg.Agent(agentName)
	if !ok {
		return fmt.Errorf("unknown subagent %q", agentName)
	}
	if ag.Mode == "internal" {
		return fmt.Errorf("agent %q is internal", agentName)
	}
	return nil
}

// spawnIsolated runs the child in a copy of the caller's tree and takes the copy
// away again. The order of the closing steps is the contract: the child's own shells
// are reaped first, because a command still sitting in that directory is what makes
// it undeletable; the diff is read before the tree it describes goes; and the
// session's location moves back afterwards, so a finished child is a record of work
// rather than a page pointing at a deleted directory.
func (m *Manager) spawnIsolated(ctx context.Context, parent core.Session, agentName, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
	it, err := m.isolate(ctx, parent, agentName)
	if err != nil {
		return core.SpawnResult{}, err
	}
	res, err := m.spawn(ctx, parent, agentName, prompt, opts, runAt{location: it.childLoc, root: it.dir})
	if res.SessionID != "" {
		m.releaseScope(res.SessionID)
	}
	// The turn that got here may be the one that was cancelled; cleaning up cannot
	// inherit a dead context.
	cctx, cancel := context.WithTimeout(context.Background(), cleanupDeadline)
	defer cancel()
	patch, notes, ferr := it.finish(cctx)
	if ferr != nil {
		if err != nil {
			err = errors.Join(err, ferr)
		} else {
			err = ferr
		}
	}
	if res.SessionID != "" {
		if a, aerr := m.Get(cctx, res.SessionID); aerr == nil {
			// A child still settling refuses the move; it is a finished record
			// either way, and the alternative is to hide the answer it gave.
			_ = a.MoveTo(parent.Location)
		}
	}
	res.Patch, res.PatchNotes = patch, notes
	return res, err
}

// runAt is where a delegated session works: the directory its tools start in, and
// the widest directory they may reach without being asked. A child sharing the
// caller's tree leaves the root empty, which means the workspace's own; a child with
// a private checkout is bounded to that checkout, so naming the tree it was copied
// from is a refusal rather than a write into somebody else's files.
type runAt struct {
	location string
	root     string
}

func (m *Manager) spawn(ctx context.Context, parent core.Session, agentName, prompt string, opts core.SpawnOptions, at runAt) (core.SpawnResult, error) {
	if err := m.delegatable(parent, agentName, opts.FreshLine); err != nil {
		return core.SpawnResult{}, err
	}
	ag, _ := m.cfg.Agent(agentName)
	// A subagent with no model of its own runs on the model the caller is already on.
	// Falling through to the configuration's default instead means a delegated reviewer,
	// explorer or planner can land on another provider entirely — and the default a
	// machine with no `model` in its config file gets is the offline `fake/echo`, which
	// answers by echoing the brief without a single model call. A gate built on a
	// subagent that never reasons is a gate that quietly stopped gating, and the turn
	// cannot tell: the child's answer still arrives. An agent whose configuration
	// authored a model keeps it; that pin is somebody's decision on purpose.
	model := ag.Model
	if model == "" {
		model = parent.Model
	}
	// A caller that names a model is asking for a capability, not a preference:
	// the one that does has read the catalog and found the model it is talking to
	// cannot receive pictures. That outranks both pin and inheritance, because an
	// inherited model is precisely the one that cannot see.
	if opts.Model != "" {
		model = opts.Model
	}
	mode := parent.Mode
	if opts.Mode != "" {
		mode = opts.Mode
	}
	child, err := m.Create(ctx, CreateInput{
		Agent: agentName,
		Model: model,
		Title: "subagent: " + agentName,
		// The permission mode comes down the chain with the person's decision: an
		// approval the caller already gave is not a new question for the child, and a
		// child left in default mode would ask a question nobody is there to answer —
		// a headless run then waits out the request and the delegated work never lands.
		Mode:        mode,
		ParentID:    parent.ID,
		Location:    at.location,
		SandboxRoot: at.root,
		ProjectID:   parent.ProjectID,
		Depth:       childDepth(parent),
		SkillLine:   opts.SkillLine,
	})
	if err != nil {
		return core.SpawnResult{}, err
	}
	a, err := m.Get(ctx, child.ID)
	if err != nil {
		return core.SpawnResult{}, err
	}

	if opts.OnDelta != nil {
		if sub, _, ok := a.SubscribeInternal(a.BusLast()); ok {
			stop := make(chan struct{})
			go streamProgress(sub, child, opts, stop)
			defer func() { close(stop); a.Unsubscribe(sub) }()
		}
		// A child sends no terminal event of its own through streamProgress: that relay
		// only forwards part/tool deltas and waits. Without this, the parent's live feed
		// never learns the child finished and keeps drawing a spinner for a delegate that
		// already answered — the review path emits the same "state=done" explicitly, and a
		// normal fan-out has to as well. Deferred so it fires on every exit (answer,
		// error, cancel), keyed by the same session id the progress deltas carried.
		defer func() {
			opts.OnDelta(core.SubagentDelta{
				RootCallID: opts.RootCallID, SessionID: child.ID, Agent: child.Agent,
				Kind: "state", Payload: map[string]any{"state": "done"},
			})
		}()
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			a.Interrupt()
		case <-done:
		}
	}()
	defer close(done)

	if err := a.Prompt(ctx, core.Prompt{Text: prompt, Attachments: opts.Attach, ID: id.New("prm")}); err != nil {
		return core.SpawnResult{}, err
	}
	if err := a.WaitIdle(ctx); err != nil {
		return core.SpawnResult{}, err
	}
	res := core.SpawnResult{SessionID: child.ID}
	for _, m := range a.Messages() {
		for _, p := range m.Parts {
			if p == nil || p.Tool == nil {
				continue
			}
			res.Trail = append(res.Trail, trailLine(p.Tool.Name+" "+p.Tool.RawInput))
		}
		if m.Role == core.RoleAssistant && strings.TrimSpace(m.Text()) != "" {
			res.Text = m.Text()
		}
	}
	if strings.TrimSpace(res.Text) == "" {
		if a.Meta().Status == core.StatusError {
			return res, errors.New("subagent failed")
		}
		return res, errors.New("subagent produced no text")
	}
	return res, nil
}

// streamProgress relays a child's ephemeral events until stop closes. Only the
// events that were never persisted are forwarded, which is what keeps the parent's
// log — and its re-rendering cost — untouched.
func streamProgress(sub *event.Sub, child core.Session, opts core.SpawnOptions, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case ev, ok := <-sub.C:
			if !ok {
				return
			}
			var d core.SubagentDelta
			switch ev.Type {
			case core.EvPartDelta:
				d = core.SubagentDelta{Kind: "text"}
			case core.EvToolDelta:
				d = core.SubagentDelta{Kind: "tool"}
			case core.EvSubagentDelta:
				// A grandchild's feed, already tagged with its own session. Passing it
				// through unchanged is what makes nesting visible all the way up.
				if inner, ok := ev.Data.(core.SubagentDelta); ok {
					opts.OnDelta(inner)
				}
				continue
			case core.EvPermissionRequested, core.EvFormCreated:
				// The one state a delegated task can be in that this relay used to
				// swallow: a child parked on an approval looks exactly like a child
				// that is working — a spinner, and silence — except that it will stay
				// that way until somebody answers it, which on a parent that cannot
				// see the question is never. Relay what it is waiting for, and where.
				opts.OnDelta(core.SubagentDelta{
					RootCallID: opts.RootCallID, SessionID: child.ID, Agent: child.Agent,
					Kind: "waiting", Payload: waitNote(ev.Data),
				})
				continue
			case core.EvPermissionReplied, core.EvFormReplied:
				// The wait is over, in whichever direction. Without this the parent
				// would keep reporting a child that is unattended after somebody
				// attended it.
				opts.OnDelta(core.SubagentDelta{
					RootCallID: opts.RootCallID, SessionID: child.ID, Agent: child.Agent,
					Kind: "resumed",
				})
				continue
			default:
				continue
			}
			d.RootCallID = opts.RootCallID
			d.SessionID = child.ID
			d.Agent = child.Agent
			d.Payload = ev.Data
			if tp, ok := ev.Data.(map[string]any); ok {
				d.PartID, _ = tp["partID"].(string)
			}
			opts.OnDelta(d)
		}
	}
}

// waitNote flattens the two shapes a child can park on into one map, so the
// parent's surfaces read a single shape rather than guessing which kind of wait
// came through. The ids are kept: an answer has to be posted back to the session
// that asked, and this note is the only place the parent learns both.
func waitNote(data any) map[string]any {
	switch v := data.(type) {
	case core.PermissionRequest:
		return map[string]any{"kind": "permission", "requestID": v.ID,
			"summary": strings.TrimSpace(v.Title + " " + strings.Join(v.Resources, " "))}
	case *core.PermissionRequest:
		if v == nil {
			return map[string]any{"kind": "permission"}
		}
		return waitNote(*v)
	case *core.Form:
		if v == nil {
			return map[string]any{"kind": "question"}
		}
		return map[string]any{"kind": "question", "requestID": v.ID, "summary": v.Title}
	case core.Form:
		return waitNote(&v)
	}
	return map[string]any{"kind": "wait"}
}

// trailLine squashes a tool call's JSON arguments onto one readable line.
func trailLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return core.ClipBytes(s, 160) + "…"
	}
	return s
}

// SpawnAll runs the tasks at the same time, capped by limit, all sharing opts'
// progress sink. Two siblings writing to one directory is what the shared workdir
// means, and it is fine as long as each task owns the files it touches; a task that
// asks for isolation gets a checkout of its own instead, and hands its changes back
// as a patch for the caller to apply one at a time. `opts.Isolate` asks it for every
// task at once, which is the usual shape of a fan-out that writes.
func (m *Manager) SpawnAll(ctx context.Context, parent core.Session, tasks []core.SubagentTask, opts core.SpawnOptions, limit int) []core.SpawnOutcome {
	if limit <= 0 {
		limit = 8
	}
	out := make([]core.SpawnOutcome, len(tasks))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(limit)
	for i, t := range tasks {
		i, t := i, t
		g.Go(func() error {
			o := opts
			o.Attach = t.Attach
			o.Isolate = opts.Isolate || t.Isolate
			if t.Model != "" {
				o.Model = t.Model
			}
			res, err := m.Spawn(gctx, parent, t.Agent, t.Prompt, o)
			out[i] = core.SpawnOutcome{Task: t, Result: res}
			if err != nil {
				out[i].Err = err.Error()
			}
			return nil
		})
	}
	_ = g.Wait()
	return out
}

// Approvals lists project-scoped allow rules.
func (m *Manager) Approvals(ctx context.Context, projectID string) ([]core.Approval, error) {
	return m.store.ListApprovals(ctx, projectID)
}

// DeleteApproval removes an allow rule.
func (m *Manager) DeleteApproval(ctx context.Context, aid string) error {
	return m.store.DeleteApproval(ctx, aid)
}

// SessionCount returns the number of loaded actors.
func (m *Manager) SessionCount() int { return m.reg.len() }

// SetAskTimeout sets how long a question waits before it is answered as a timeout.
// It must be called before any turn starts, and production never calls it: the
// default is the ten minutes a person needs to come back from lunch. Tests that have
// to prove something about the wait cannot afford it.
//
// The timeout only ever applies to a watched session — see Actor.askClient.
func (m *Manager) SetAskTimeout(d time.Duration) { m.askWait = d }

// Waiting is one session that is parked on a question no one has answered: the
// permission requests and forms a turn is blocked on. Counts only, plus the first
// question's text — the sidebar needs to say "在等你回答", not reproduce the dialog.
type Waiting struct {
	SessionID   string `json:"sessionID"`
	Title       string `json:"title"`
	Permissions int    `json:"permissions"`
	Forms       int    `json:"forms"`
	// Watching says whether a client is pointed at this session right now. It is
	// the difference between "waiting for the person in front of it" and "waiting
	// for nobody", which is what GET /api/pending exists to reveal.
	Watching bool   `json:"watching"`
	Asking   string `json:"asking"`
}

// Waiting lists every loaded session blocked on an unanswered question, across
// sessions. A browser has one event stream, so a turn can sit on its own permission
// request while the user is looking at another conversation — and an answer that
// never comes is an answer the runtime must not invent. See Actor.askClient.
func (m *Manager) Waiting() []Waiting {
	out := []Waiting{}
	for _, a := range m.reg.snapshot() {
		perms := a.PendingPermissions()
		forms := a.PendingForms()
		if len(perms) == 0 && len(forms) == 0 {
			continue
		}
		// pending 是 map，遍历顺序每轮都在变；不先按问出去的时间排一下，侧栏 tooltip
		// 里那句"在问什么"会在两次轮询之间换问题。
		sort.Slice(perms, func(i, j int) bool { return perms[i].CreatedAt.Before(perms[j].CreatedAt) })
		sort.Slice(forms, func(i, j int) bool { return forms[i].CreatedAt.Before(forms[j].CreatedAt) })
		meta := a.Meta()
		w := Waiting{
			SessionID:   meta.ID,
			Title:       meta.Title,
			Permissions: len(perms),
			Forms:       len(forms),
			Watching:    a.waitingForClient(),
		}
		switch {
		case len(perms) > 0 && perms[0].Title != "":
			w.Asking = perms[0].Title
		case len(perms) > 0:
			w.Asking = perms[0].Action
		case len(forms) > 0:
			w.Asking = forms[0].Title
		}
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

// Children lists the sessions one parent delegated, deepest included. A child
// never enters ListSessions — the store keeps the dialog list for the sidebar —
// so the live registry is the only standing answer, and it is exactly the right
// one for a watch report: what is running now is what is loaded now.
func (m *Manager) Children(parentID string) []core.Session {
	var out []core.Session
	for _, a := range m.reg.snapshot() {
		meta := a.Meta()
		if meta.ParentID == parentID {
			out = append(out, meta)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// BusyModels lists the model of every session with a turn in flight. A turn
// re-reads its model for each provider call, so pulling that model out of the
// catalog mid-turn does not fail loudly — it strands a conversation halfway.
func (m *Manager) BusyModels() []string {
	var out []string
	for _, a := range m.reg.snapshot() {
		if a.Idle() {
			continue
		}
		if ref := a.Meta().Model; ref != "" {
			out = append(out, ref)
		}
	}
	return out
}

func (m *Manager) evictLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-m.baseCtx.Done():
			return
		case <-ticker.C:
			ttl := m.cfg.Limits.IdleTTL
			if ttl <= 0 {
				ttl = 15 * time.Minute
			}
			for _, a := range m.reg.snapshot() {
				if a.Evictable(ttl) {
					m.reg.remove(a.id)
					a.Stop()
					m.log.Debug("evicted idle session", "session", a.id)
				}
			}
		}
	}
}

// Close stops all actors.
func (m *Manager) Close() {
	m.cancel()
	actors := m.reg.snapshot()
	for _, a := range actors {
		a.Stop()
	}
	deadline := time.After(15 * time.Second)
	for _, a := range actors {
		select {
		case <-a.Done():
		case <-deadline:
			return
		}
	}
}
