// Package app wires configuration, storage, providers, tools and HTTP together.
package app

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"copher/internal/agent"
	"copher/internal/agentruntime"
	"copher/internal/ambient"
	"copher/internal/blob"
	"copher/internal/commands"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/hooks"
	"copher/internal/httpapi"
	"copher/internal/job"
	"copher/internal/lsp"
	"copher/internal/mcp"
	"copher/internal/metrics"
	"copher/internal/mobile"
	"copher/internal/plugin"
	"copher/internal/provider"
	"copher/internal/push"
	"copher/internal/sandbox"
	"copher/internal/secret"
	"copher/internal/sentry"
	"copher/internal/session"
	"copher/internal/shell"
	"copher/internal/skills"
	"copher/internal/store"
	"copher/internal/tool"
	"copher/internal/trigger"
	"copher/internal/undo"
	"copher/internal/vcs"
)

// mcpResourcesAdapter adapts *mcp.Manager to the tool.MCPResources interface.
// ReadResource matches exactly, but AllResources returns mcp.ResourceInfo
// rather than tool.MCPResourceInfo, so the mapping happens here.
type mcpResourcesAdapter struct{ m *mcp.Manager }

func (a mcpResourcesAdapter) AllResources(ctx context.Context) map[string][]tool.MCPResourceInfo {
	src := a.m.AllResources(ctx)
	out := make(map[string][]tool.MCPResourceInfo, len(src))
	for name, list := range src {
		items := make([]tool.MCPResourceInfo, len(list))
		for i, r := range list {
			items[i] = tool.MCPResourceInfo{URI: r.URI, Name: r.Name, Description: r.Description, MIMEType: r.MIMEType}
		}
		out[name] = items
	}
	return out
}

func (a mcpResourcesAdapter) ReadResource(ctx context.Context, server, uri string) (string, []byte, string, error) {
	return a.m.ReadResource(ctx, server, uri)
}

// App is a fully wired copher instance.
type App struct {
	Cfg       *config.Config
	Store     *store.SQLite
	Secrets   *secret.Store
	Providers *provider.Registry
	Tools     *tool.Registry
	Skills    *skills.Catalog
	Commands  *commands.Catalog
	Hooks     *hooks.Runner
	MCP       *mcp.Manager
	Plugins   *plugin.Manager
	LSP       *lsp.Manager
	Undo      *undo.Journal
	Engine    *agent.Engine
	Sessions  *session.Manager
	// Runtimes are the external agent programs a session may run in instead of
	// the engine, keyed by the name an agent config uses. They are registered
	// whether or not the program is installed; the routing asks per turn.
	// The map holds both protocol kinds — ACP agents and the Codex app-server
	// — behind one interface, so a row in the registry is all it takes to add
	// another program.
	Runtimes map[string]agentruntime.Runner
	Jobs     *job.Scheduler
	// Triggers is the event intake, built only when the configuration enables it;
	// nil means the HTTP layer never registers /api/triggers.
	Triggers *trigger.Router
	// Blobs is the spill store the engine writes tool output to; retention needs it
	// to age out files nobody will ask for again.
	Blobs *blob.Store
	// RemoteSnaps holds the copies taken of what a remote write was about to change. It
	// is a store of its own rather than a share of Blobs because Blobs is a spill: the
	// retention schedule ages out output nobody will ask for again, and an undo copy is
	// something somebody asked to be kept until they said otherwise.
	RemoteSnaps *blob.Store
	Log         *slog.Logger
	// Metrics is the process counter set, rendered at /metrics.
	Metrics   *metrics.Metrics
	Shells    *shell.Sessions
	Terminals *shell.Terminals
	// Background holds the detached commands a turn started and walked away from.
	Background *shell.Backgrounds
	// BackgroundFollow turns a detached task's end into the next turn, the one
	// that reads the output and reports a conclusion. It is nil only when the
	// app has no session manager to hand a prompt to, which never happens for a
	// built App.
	BackgroundFollow *backgroundFollow
	// Sandbox holds the containers model-written commands run in. It is not nil when
	// the configuration turns them off: the tools ask it, and a manager that says no
	// is the same answer as no manager at all.
	Sandbox *sandbox.Manager
	VCS     *vcs.Repo
	HTTP    *httpapi.Server
	// Push is the FCM manager. Nil when push is disabled; the actor checks for it
	// before sending, so a server without FCM pays nothing for the field.
	Push *push.Manager
	// Mobile is the cross-session SSE bridge the mobile client subscribes to.
	// It is always non-nil when the server is built: the phone keeps a long
	// connection here and the session layer broadcasts permission requests to it.
	Mobile *mobile.Hub
	// Ambient owns the always-on wake mode and the background tasks it spawns.
	// tasks they create. Nil only when construction failed, which is logged.
	Ambient *ambient.Manager
	// Sentry is the bot that keeps an unfinished task list from being abandoned
	// when a turn simply stops talking. Nil when it could not be built.
	Sentry *sentry.Runner

	closeOnce sync.Once
	// retentionCancel is how Close reaches the pruning goroutine, and retentionWG is
	// the promise that it has arrived. The TUI starts retention with
	// context.Background(), so the caller's context is not a channel that anyone
	// could use, and a pass still reading the store has to be waited for rather than
	// closed past.
	retentionMu     sync.Mutex
	retentionCancel context.CancelFunc
	retentionWG     sync.WaitGroup
}

// DBPath resolves the SQLite path. COPHER_DB overrides the default.
func DBPath() string {
	if p := strings.TrimSpace(os.Getenv("COPHER_DB")); p != "" {
		return p
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "copher", "copher.db")
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "copher", "copher.db")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".copher", "copher.db")
	}
	return "copher.db"
}

// StateDir is the directory beside the database, where blobs and other spilled
// state live.
func StateDir() string { return filepath.Dir(DBPath()) }

// repairDefaults drops model references this project's providers cannot serve.
//
// The session database is shared across projects, so changing workspace inherits the
// previous project's model names, and a configured default that is not in this
// catalog turns 新建会话 into a 400 and the first turn into a provider error. An
// unusable default is not a default, so it is cleared where the catalog is known and
// replaced by a model this project actually has.
func repairDefaults(cfg *config.Config, providers *provider.Registry, log *slog.Logger) {
	if cfg.Model != "" {
		if _, ok := providers.Model(cfg.Model); !ok {
			log.Warn("配置的默认模型在本项目没有可用的 provider，已忽略", "model", cfg.Model)
			cfg.Model = ""
		}
	}
	if cfg.Model == "" {
		if ref, ok := fallbackModel(cfg, providers); ok {
			cfg.Model = ref
			log.Info("默认模型回退到本项目可用的模型", "model", ref)
		}
	}
	for name, a := range cfg.Agents {
		if a.Model == "" || a.Model == cfg.Model {
			continue
		}
		if _, ok := providers.Model(a.Model); ok {
			continue
		}
		log.Warn("agent 的模型在本项目没有可用的 provider，已回落到默认模型",
			"agent", name, "model", a.Model, "fallback", cfg.Model)
		a.Model = cfg.Model
		cfg.Agents[name] = a
	}
}

// fallbackModel picks a catalog entry to stand in as the default. Catalog order is map
// iteration order, so the choice is made by sorting, and the offline echo provider
// loses to a real one: it answers nothing, so it is a last resort rather than a pick.
func fallbackModel(cfg *config.Config, providers *provider.Registry) (string, bool) {
	var real, offline []string
	for _, m := range providers.Models() {
		if pid, _ := cfg.ModelRef(m.Ref); pid == config.OfflineProviderID {
			offline = append(offline, m.Ref)
		} else {
			real = append(real, m.Ref)
		}
	}
	for _, refs := range [][]string{real, offline} {
		if len(refs) > 0 {
			slices.Sort(refs)
			return refs[0], true
		}
	}
	return "", false
}

// New constructs an application. The caller owns cfg and must call Close.
func New(cfg *config.Config, log *slog.Logger) (*App, error) {
	if log == nil {
		log = slog.Default()
	}
	st, err := store.OpenSQLite(DBPath())
	if err != nil {
		return nil, err
	}
	a := &App{Cfg: cfg, Store: st, Log: log}

	// A key the configuration file keeps sealed has to be unlocked before anything
	// reads it as a key, and the only place that knows both the state directory and
	// the config is here. One that will not unlock is a warning rather than a failed
	// start: a configuration copied without its state directory is a normal thing to
	// have, and the person needs to know which key to re-enter, not to be left with a
	// program that exits. The value was already emptied where it was read, so nothing
	// sealed reaches a provider.
	a.Secrets = secret.New(StateDir(), log)
	cfg.OpenSecrets(a.Secrets)
	for _, problem := range cfg.SecretProblems {
		log.Warn("a sealed secret cannot be unlocked with this machine's key; it is treated as not configured",
			"problem", problem)
	}
	// The merge that dropped a hand-authored value happened in Load and decided
	// something the person cannot see from the effective config, so it is said here:
	// every interface that runs an App passes this point, and the TUI's log is the
	// file beside the database rather than the screen it owns.
	for _, warning := range cfg.Warnings {
		log.Warn("a configuration value is defined twice and one of the two is ignored",
			"warning", warning)
	}

	providers, err := provider.NewRegistry(cfg)
	if err != nil {
		st.Close()
		return nil, err
	}
	a.Providers = providers
	repairDefaults(cfg, providers, log)
	// The counters are built once and handed to everything that can move a number:
	// the provider registry, the turn loop, and the endpoint that renders them.
	a.Metrics = metrics.New()
	providers.SetMetrics(a.Metrics)

	tools := tool.Catalog(cfg)
	a.Tools = tools

	sk, err := skills.Load(cfg)
	if err != nil {
		log.Warn("skill scan failed", "err", err)
	}
	a.Skills = sk

	cd, err := commands.Load(cfg)
	if err != nil {
		log.Warn("command scan failed", "err", err)
	}
	a.Commands = cd
	a.Hooks = hooks.New(cfg, log)

	mcpCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	a.MCP = mcp.Start(mcpCtx, cfg, log, StateDir())
	cancel()
	a.MCP.Register(tools)

	// Language servers start lazily; this only builds the routing table.
	a.LSP = lsp.New(cfg)
	a.Undo = undo.New(st, cfg)
	// An interpreter nobody can drive is a configuration mistake, and the place to
	// say so is before anything is served rather than on the first tool call.
	if _, err := shell.LauncherFor(cfg.Shell.Interpreter); err != nil {
		st.Close()
		return nil, err
	}
	a.Shells = shell.NewSessions()
	a.Terminals = shell.NewTerminals()
	a.Background = shell.NewBackgrounds()
	// The container is built before the engine, because a configuration that asks
	// for one and a machine that cannot provide it is a startup failure rather than
	// a first tool call that quietly runs on the host. Nothing is created here: the
	// image is only checked for reachability, and a session's container appears when
	// its first command does.
	box, err := sandbox.New(sandbox.OptionsOf(cfg.Container), log)
	if err != nil {
		st.Close()
		return nil, err
	}
	a.Sandbox = box
	if box.Enabled() {
		log.Info("model commands will run in a container", "image", box.Image())
	}
	engine := agent.New(cfg, providers, tools, sk, log)
	engine.SetLSP(a.LSP)
	engine.SetMetrics(a.Metrics)
	engine.SetUndo(a.Undo)
	engine.SetHooks(a.Hooks)
	a.Blobs = blob.New(filepath.Join(StateDir(), "blobs"))
	engine.SetBlob(a.Blobs)
	// The undo copies live in a store of their own, because the schedule that ages
	// out spilled output has no business deciding how long somebody can still take
	// back a change they approved on another machine.
	a.RemoteSnaps = blob.New(filepath.Join(StateDir(), "remote-snapshots"))
	engine.SetSnapshots(a.RemoteSnaps)
	engine.SetTasks(st)
	engine.SetMemory(st)
	engine.SetWorkflows(st)
	engine.SetShells(a.Shells)
	engine.SetTerminals(a.Terminals)
	engine.SetBackgrounds(a.Background)
	engine.SetSandbox(box)
	engine.SetMCP(mcpResourcesAdapter{a.MCP})
	a.Engine = engine

	// The push manager is built from the FCM config section. A disabled or
	// unconfigured server gets a nil Push, and the actor treats nil as "no
	// push" without error — a server that never runs a mobile client pays
	// nothing for having the capability present.
	if cfg.FCM.Enabled {
		pm, err := push.New(StateDir(), cfg.FCM)
		if err != nil {
			log.Warn("FCM push is disabled for this run", "reason", err)
		} else {
			a.Push = pm
			if pm.Enabled() {
				log.Info("FCM push is enabled for mobile permission notifications")
			}
		}
	}

	mgr := session.NewManager(st, cfg, log)
	mgr.SetUndo(a.Undo)
	mgr.SetHooks(a.Hooks)
	mgr.SetProcessReaper(func(scope string) {
		a.Shells.RemoveScope(scope)
		a.Terminals.RemoveScope(scope)
		a.Background.RemoveScope(scope)
		a.Sandbox.CloseSession(scope)
	})
	a.Sessions = mgr
	// A detached command outlives the turn that started it and ends while the
	// conversation is quiet. The notice says so, but only this follow-up makes the
	// agent read the output and answer — otherwise the person waits forever for a
	// conclusion nobody was going to write.
	a.BackgroundFollow = newBackgroundFollow(mgr, log)
	engine.SetBackgroundDone(a.BackgroundFollow.note)
	// The push manager rides on the session manager so the actor can notify mobile
	// devices at the moment a permission request is raised. Nil is fine: the actor
	// checks for it and skips.
	mgr.SetPush(a.Push)
	// The mobile bridge is the self-built alternative to FCM: the phone keeps a
	// long SSE connection and the session layer broadcasts permission requests to
	// it directly. It rides on the session manager for the same reason push does —
	// the actor raises the event, so the actor needs the handle.
	a.Mobile = mobile.New()
	mgr.SetMobile(a.Mobile)
	engine.SetSpawner(func(ctx context.Context, parent core.Session, agentName, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
		return mgr.Spawn(ctx, parent, agentName, prompt, opts)
	})
	engine.SetFanOut(func(ctx context.Context, parent core.Session, tasks []core.SubagentTask, opts core.SpawnOptions, limit int) ([]core.SpawnOutcome, error) {
		return mgr.SpawnAll(ctx, parent, tasks, opts, limit), nil
	})
	// 后台技能（@watch-task 这类 run:"background" 的技能）跑完只发一条会话内的
	// notice，人常常已经不在那个对话页上，什么也看不到。把它也交到 ambient 的
	// 通知队列，桌面那边的 watchdog 就会像 wake 任务一样弹出结果小窗。
	// 取 a.Ambient 走闭包：管理器在本函数后面才建，闭包里读才是建好之后那个。
	engine.SetNoticeSink(func(title, input, result string, failed bool) {
		if a.Ambient == nil {
			return
		}
		a.Ambient.RecordNotice(title, input, result, failed)
	})
	mgr.SetRunner(engine)
	// The external agent runtimes. An agent that names one runs its turns in
	// that program; everything else keeps the built-in engine. Registration is
	// unconditional and availability is asked per turn, so installing the
	// program later needs no restart to make the agent usable.
	a.registerRuntimes(mgr)
	// 桌面端没有 TUI 那层本地拦截：@watch-task 这类后台技能若当普通 prompt 进
	// inbox，会等到当前回合结束才执行，失去「边跑边问进度」的意义。让引擎在
	// prompt 入队前把纯 @mention 的后台技能直接派生掉。
	mgr.SetInstantSkill(engine.InstantSkill)

	// The schedule is built here but only started by a caller that intends to live
	// long enough to keep it: a one-shot prompt or an MCP front door that fired jobs
	// in the background would leave half a run behind when it exited.
	a.Jobs = job.New(st, mgr, log)
	a.Jobs.SetInterval(cfg.Jobs.Tick)
	a.Jobs.SetLease(cfg.Jobs.Lease)
	a.Jobs.SetLimit(cfg.Jobs.MaxConcurrent)
	a.Jobs.SetCatchUpPolicy(cfg.Jobs.CatchUpDefault)
	a.Jobs.SetMaxMissed(cfg.Jobs.MaxMissedDefault)
	// Jobs created in this process are stamped with its workspace, so a firing runs
	// the work it was asked for instead of the work of whoever was awake at the cron
	// minute — and so a schedule listing can say which directory a row belongs to.
	// The workdir, not the project root: a job made two levels inside a repository
	// belongs to the repository but runs where it was asked for, the same place an
	// unstamped job's session lands today.
	a.Jobs.SetWorkdir(cfg.Workdir)
	// The schedule goes back into the engine: "每天九点做 X" said in a conversation is
	// only real once it lands here, and a job is the difference between a promise and
	// a firing. The engine holds the pointer, not a started scheduler — a one-shot
	// process can still record the job it was asked for.
	engine.SetJobs(a.Jobs)

	// 哨兵 Bot 与调度表相邻但职责不同：调度表按 cron 开一次新回合，哨兵只在
	// 回合之间读任务清单，发现停下来的会话就把它叫回去。它的每一次动手都写进
	// sentry_events，因为它的全部意义就是“没人看着的时候发生了什么”。
	a.Sentry = sentry.New(sentry.Deps{
		Sessions: func(ctx context.Context, projectID string) ([]core.Session, error) {
			page, _, err := st.ListSessions(ctx, projectID, 200, "")
			return page, err
		},
		Tasks: func(ctx context.Context, sessionID string) ([]core.Task, error) {
			return st.ListTasks(ctx, sessionID)
		},
		LastAssistantText: func(ctx context.Context, sessionID string) (string, error) {
			return st.LastAssistantText(ctx, sessionID)
		},
		Busy: func(ctx context.Context, sessionID string) bool {
			// 载入失败就是不值得碰：一个连会话都读不出来的 bot 谈不上帮上忙。
			// 没用 Manager 的实时句柄，是因为巡逻会走过很久没打开过的会话：把它们
			// 全部载入内存只为问一句“空闲吗”，代价比省下的判断大得多。持久化的
			// 状态是转回合的开始与结束写的，足够回答这个问题。
			meta, err := st.GetSession(ctx, sessionID)
			if err != nil {
				return true
			}
			return meta.Status == core.StatusRunning || meta.Status == core.StatusWaiting
		},
		Nudge: func(ctx context.Context, sessionID, text string) error {
			return mgr.Prompt(ctx, sessionID, core.Prompt{Text: text, Delivery: "queue"})
		},
		Save:  st.SaveSentryEvent,
		List: func(ctx context.Context, projectID string, limit int) ([]core.SentryEvent, error) {
			// 哨兵面板不做用户隔离过滤（bot 巡的是全部会话），这里传空让存储层
			// 返回该租户的全部记录；事件行本身带 user_id，写入口径见 Runner。
			return st.ListSentryEvents(ctx, projectID, "", limit)
		},
		Round: st.SentrySessionRound,
		Interrupt: func(ctx context.Context, sessionID string) error {
			act, err := mgr.Get(ctx, sessionID)
			if err != nil {
				return err
			}
			// Interrupt reports false when nothing was in flight, which is the
			// ordinary case: a nudge is queued, so there is normally no turn to end.
			act.Interrupt()
			return nil
		},
	}, sentry.Config{
		Enabled:     cfg.Sentry.Enabled,
		Tick:        cfg.Sentry.Tick,
		Cooldown:    cfg.Sentry.Cooldown,
		MaxNudges:   cfg.Sentry.MaxNudges,
		MaxSessions: cfg.Sentry.MaxSessions,
	}, log)

	// The event door is assembled beside the schedule because it shares the worry:
	// both open conversations with nobody typing. It exists only when the config
	// turns it on — there is no safe default judge model to pick here.
	if cfg.Triggers.Enabled {
		a.Triggers = trigger.NewRouter(st, mgr, trigger.NewModelDecider(providers, cfg), cfg)
	}
	// Deps.Triggers is an interface, so a nil *Router assigned to it would not be a
	// nil interface — the routes would register and answer through nothing. The
	// conversion happens only when a router actually exists.
	var triggers httpapi.TriggerIngestor
	if a.Triggers != nil {
		triggers = a.Triggers
	}

	// Plugins are started after the engine exists so what they contribute lands in
	// the same registries the agent reads, and a helper that cannot start costs one
	// capability rather than the application.
	if len(cfg.Plugins) > 0 {
		pctx, pcancel := context.WithTimeout(context.Background(), 20*time.Second)
		a.Plugins = plugin.StartAll(pctx, cfg, log, plugin.Target{
			Registry: tools,
			Runner:   a.Hooks,
			Catalog:  a.Commands,
		})
		pcancel()
		for _, peer := range a.Plugins.Peers() {
			log.Info("plugin ready", "plugin", peer.Name(), "provides", strings.Join(peer.Provides(), ","))
		}
	}

	a.VCS = vcs.Open(cfg.Root, cfg.VCS)

	amb, err := ambient.New(ambient.Deps{
		Sessions:   mgr,
		Providers:  providers,
		Model:      cfg.Model,
		SmallModel: cfg.SmallModel,
		Workdir:    cfg.Workdir,
		StateDir:   StateDir(),
		Mobile:     a.Mobile,
		Log:        log,
	})
	if err != nil {
		log.Warn("ambient modes unavailable", "err", err)
	} else {
		a.Ambient = amb
	}

	a.HTTP = httpapi.New(httpapi.Deps{
		Cfg:       cfg,
		Store:     st,
		Providers: providers,
		Tools:     tools,
		Skills:    sk,
		MCP:       a.MCP,
		Engine:    engine,
		Sessions:  mgr,
		Jobs:      a.Jobs,
		Triggers:  triggers,
		VCS:       a.VCS,
		Snapshots: a.RemoteSnaps,
		Blobs:     a.Blobs,
		Terminals: a.Terminals,
		Sandbox:   a.Sandbox,
		Secrets:   a.Secrets,
		StateDir:  StateDir(),
		Metrics:   a.Metrics,
		Log:       log,
		Started:   time.Now(),
		Push:      a.Push,
		Mobile:    a.Mobile,
		Ambient:   a.Ambient,
		Sentry:    a.Sentry,

		ScratchWorkspace: session.ScratchLocation(),
	})
	return a, nil
}

// Handler returns the HTTP handler.
func (a *App) Handler() http.Handler { return a.HTTP.Handler() }

// ScratchWorkspace is the directory a task gets when nobody picked a workspace for it:
// a folder of its own under the system temp directory, which is /tmp on Unix and %TEMP%
// on Windows. The session layer creates its tasks here and the composer shows this same
// path before the task exists, so one call answers for both.
func (a *App) ScratchWorkspace() string { return session.ScratchLocation() }

// StartJobs begins firing the stored schedule. It is a separate call rather than
// part of New because only a long-lived process should keep a schedule: the jobs
// themselves survive regardless, since their next firing time is in the database.
func (a *App) StartJobs(ctx context.Context) {
	if !a.Cfg.Jobs.Enabled {
		slog.Info("jobs: the scheduler is switched off in config, nothing will fire", "tick", a.Cfg.Jobs.Tick)
	} else {
		a.Jobs.Start(ctx)
	}
	// 哨兵和调度表一起起：两者都是“进程活着才成立”的常驻工作。它只在配置关掉
	// 时不跑，而面板上的开关随时可以把它停掉或重新叫起来。
	if a.Sentry != nil {
		a.Sentry.Start(ctx)
	}
}

// StartSentry begins the patrol alone. A door that keeps a schedule but no bot —
// the CLI's interactive mode, for instance — can say so.
func (a *App) StartSentry(ctx context.Context) {
	if a.Sentry != nil {
		a.Sentry.Start(ctx)
	}
}

// SweepWorktrees forgets the private working trees a delegated session was holding
// when this workspace's previous process ended. It is a call a long-lived door makes
// rather than something New does: a one-shot prompt started in a workspace where a
// server is already running would otherwise delete the trees that server's children
// are editing.
func (a *App) SweepWorktrees() {
	session.SweepWorktrees(a.Cfg, a.Log)
}

// Close shuts everything down.
func (a *App) Close() {
	a.closeOnce.Do(func() {
		// The schedule stops first and waits for the firings it started: a prompt
		// that is halfway through belongs to a session that is about to be closed,
		// and closing the sessions underneath it would leave the outcome unwritten.
		if a.Jobs != nil {
			a.Jobs.Stop()
		}
		if a.Sentry != nil {
			a.Sentry.Stop()
		}
		if a.Ambient != nil {
			_ = a.Ambient.Close()
		}
		// Retention is the other loop that outlives the call that started it, and it
		// goes the same way: stop, then wait for the pass that was already deleting.
		a.stopRetention()
		// A follow-up timer that fires while the sessions are closing would try to
		// queue a prompt on a session that no longer accepts one.
		if a.BackgroundFollow != nil {
			a.BackgroundFollow.close()
		}
		if a.Sessions != nil {
			a.Sessions.Close()
		}
		// An external agent is a process like any other one started here: it
		// must not outlive the server that is its only client, because nothing
		// would then answer the permission questions it asks.
		a.closeRuntimes()
		// The shells outlive the turn that started them, so they are only stopped
		// when the program itself is.
		if a.Terminals != nil {
			a.Terminals.RemoveAll()
		}
		if a.Shells != nil {
			a.Shells.RemoveAll()
		}
		// Same for a browser: a headless Chrome left behind by a CLI that has already
		// exited is a process nobody can see and nobody asked for.
		tool.CloseAllBrowsers()
		// A detached command would otherwise keep running after the process that
		// started it has gone and no handle to it exists any more.
		if a.Background != nil {
			a.Background.RemoveAll()
		}
		// The containers go last among the processes: a shell or a terminal killed
		// above has already let go of its side of the boundary, and what is left is
		// the machine itself, which no longer has a reason to exist.
		if a.Sandbox != nil {
			a.Sandbox.Close()
		}
		if a.MCP != nil {
			a.MCP.Close()
		}
		if a.Plugins != nil {
			if err := a.Plugins.Close(); err != nil {
				slog.Warn("plugin shutdown", "err", err)
			}
		}
		if a.LSP != nil {
			a.LSP.Close()
		}
		if a.Store != nil {
			a.Store.Close()
		}
	})
}
