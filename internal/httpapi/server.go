package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"copher/internal/agent"
	"copher/internal/ambient"
	"copher/internal/blob"
	"copher/internal/config"
	"copher/internal/fonts"
	"copher/internal/job"
	"copher/internal/mcp"
	"copher/internal/metrics"
	"copher/internal/mobile"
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
	"copher/internal/vcs"
	"copher/internal/version"
)

// Deps are the services the HTTP layer exposes.
type Deps struct {
	Cfg       *config.Config
	Store     store.Store
	Providers *provider.Registry
	Tools     *tool.Registry
	Skills    *skills.Catalog
	MCP       *mcp.Manager
	Engine    *agent.Engine
	Sessions  *session.Manager
	Jobs      *job.Scheduler
	// Triggers is the event intake for POST /api/triggers. Like Terminals the
	// routes are not registered when it is nil: a server nobody configured an
	// event door for should answer 404, not accept events it cannot judge.
	Triggers TriggerIngestor
	VCS      *vcs.Repo
	// Snapshots holds the copies taken of what a remote write was about to change. The
	// restore route needs it, and says so plainly when it is nil rather than offering a
	// button that can only fail.
	Snapshots *blob.Store
	// Blobs is the picture and truncated-output library under <state>/blobs. /api/fs/raw
	// needs it as a second allowed root: a file part in the transcript holds a path there,
	// by design outside the workspace, and a nil store just leaves that route with the one
	// root it always had.
	Blobs *blob.Store
	// Terminals is only reachable when `server.terminals` is on; see routes().
	Terminals *shell.Terminals
	// Sandbox is the container manager the browser terminals are started in, when
	// the configuration asks for one. It is the same manager the agent's own shell
	// tool uses, so a tab and a tool call share a machine — and a tab that cannot
	// get one fails rather than opening an unconfined shell on the host.
	Sandbox *sandbox.Manager
	// Secrets and StateDir belong to the write path of /api/models: a provider's API
	// key is sealed with this store before it reaches the config file, and the file
	// is unlocked from the same state directory on reload.
	Secrets  *secret.Store
	StateDir string
	Metrics  *metrics.Metrics
	Log      *slog.Logger
	Started  time.Time
	// Push is the FCM manager for device registration and permission push.
	// Nil means push is disabled and the /api/devices routes answer 503.
	Push *push.Manager
	// Mobile is the cross-session SSE bridge the mobile client subscribes to.
	// The phone keeps one long-lived connection to /api/mobile/events; the
	// session layer broadcasts permission requests to it. Nil means the mobile
	// bridge is not installed and the endpoint answers 503.
	Mobile *mobile.Hub
	// Ambient owns the wake mode and its background tasks. Nil means the
	// mode API answers 503 rather than silently doing nothing.
	Ambient *ambient.Manager
	// 哨兵 Bot。为 nil 时不注册它的路由，面板也就看不到一个只能失败的功能。
	Sentry *sentry.Runner
	// ScratchWorkspace is the directory a session gets when it was created without
	// one, reported by /api/config so a new task can name its directory before it
	// exists. Empty leaves the client to say "no workspace" instead of guessing a
	// path that may not exist on this platform.
	ScratchWorkspace string
}

// Server is the HTTP API.
type Server struct {
	d   Deps
	mux *http.ServeMux
	// buckets holds the per-tenant request budgets, and exists only when the
	// configuration names one.
	buckets buckets
	// uiAssets names the static files the web UI sits at the root of the embed
	// directory (favicon, logos, …). They are registered as routes by registerUI and
	// remembered here so the auth middleware can let exactly those through.
	uiAssets map[string]bool
	// csp holds what has been said about the page's policy violations already.
	csp cspState
}

// New builds the router.
func New(d Deps) *Server {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Started.IsZero() {
		d.Started = time.Now()
	}
	s := &Server{d: d, mux: http.NewServeMux(), uiAssets: map[string]bool{}}
	s.routes()
	return s
}

// Handler returns middleware-wrapped routes. hostGuard sits outside cors so that a
// preflight from a rebinding page is refused before it is offered any headers.
func (s *Server) Handler() http.Handler {
	var h http.Handler = s.mux
	h = s.auth(h)
	h = s.cors(h)
	h = s.hostGuard(h)
	// 压缩贴着最外层：它只认 Content-Type 与 Accept-Encoding，链上没有别的中间件
	// 需要看压缩后的字节。
	h = s.compress(h)
	// 只记慢请求与 5xx，常速请求一条不写；长连接路径直接透传（见 diagnostics.go）。
	h = s.slowRequests(h)
	h = s.recoverer(h)
	return h
}

func (s *Server) routes() {
	m := s.mux

	m.HandleFunc("GET /", s.root)
	m.HandleFunc("GET /healthz", s.health)
	m.HandleFunc("GET /metrics", s.metrics)
	m.HandleFunc("GET /api/version", s.versionInfo)
	m.HandleFunc("GET /api/update/check", s.updateCheck)
	m.HandleFunc("POST /api/update/apply", s.updateApply)
	// A browser posts a policy report with no header of its own to put a token in, so
	// The CSP intake is the one /api/ route the auth middleware is told to walk past.
	// See csp.go.
	m.HandleFunc("POST /api/csp-report", s.cspReport)
	// 账号体系：用户名注册/登录，登录后签发一个月有效的会话 token。token 走既有
	// 的 Bearer / X-Copher-Token / ?token= 三处入口，与 master token 并行。
	m.HandleFunc("POST /api/auth/register", s.register)
	m.HandleFunc("POST /api/auth/login", s.login)
	m.HandleFunc("POST /api/auth/logout", s.logout)
	m.HandleFunc("GET /api/auth/me", s.me)
	// 头像：仅用户名登录的会话可改（master token 没有账号可改）。
	m.HandleFunc("POST /api/auth/avatar", s.setAvatar)
	// 昵称：同上，仅用户名登录的会话可改。空串表示回退到用户名显示。
	m.HandleFunc("POST /api/auth/nickname", s.setNickname)
	// 密码：仅用户名登录的会话可改，要带当前密码验证。
	m.HandleFunc("POST /api/auth/password", s.changePassword)
	// 页面自己报的异常现场（例如"这次切会话花了 3.2s"）。需要 token：它是给本机
	// 这一份 UI 用的，不是给外部探针用的。
	m.HandleFunc("POST /api/client-log", s.clientLog)
	m.HandleFunc("GET /api/config", s.configInfo)
	// 手动清理数据库碎片：仅在无运行中任务时执行原地 VACUUM，让文件真正变小。
	m.HandleFunc("POST /api/maintenance/compact", s.compactDatabase)
	m.HandleFunc("GET /api/devices", s.listDevices)
	m.HandleFunc("POST /api/devices", s.registerDevice)
	m.HandleFunc("DELETE /api/devices/{id}", s.unregisterDevice)
	// 跨会话的移动端实时通道。手机保持一条长连接，权限请求一产生就经此推送，
	// 不依赖任何境外推送服务。token 走 query，因为浏览器的 EventSource 加不了 header。
	m.HandleFunc("GET /api/mobile/events", s.mobileEvents)
	m.HandleFunc("GET /api/models", s.models)
	m.HandleFunc("GET /api/models/detail", s.modelDetail)
	m.HandleFunc("POST /api/models", s.addModel)
	m.HandleFunc("PATCH /api/models", s.updateModel)
	m.HandleFunc("DELETE /api/models", s.deleteModel)
	m.HandleFunc("GET /api/agents", s.agents)
	// The desktop settings page edits agent parameters here. Same owner-only guard
	// as the model writers: a scoped key must not be able to rewrite what the
	// engine does on every turn.
	m.HandleFunc("PATCH /api/agents", s.updateAgent)
	m.HandleFunc("GET /api/tools", s.tools)
	// 内置浏览器面板（C 区）：轮询它当前页的状态与截图，看 AI 正在操作的页面。
	// 只读——它从不替 AI 操作，只是复用 AI 已开的浏览器把画面显示出来。
	m.HandleFunc("GET /api/browser/status", s.browserStatus)
	m.HandleFunc("GET /api/browser/screenshot", s.browserScreenshot)
	// 成品预览：任务收尾打开浏览器后，用户点「验证完毕」或关闭会话时关掉它。
	m.HandleFunc("POST /api/browser/close", s.browserClose)
	m.HandleFunc("GET /api/skills", s.skills)
	m.HandleFunc("GET /api/fonts", s.fonts)
	m.HandleFunc("GET /api/mcp", s.mcpInfo)
	s.registerUI(m)

	m.HandleFunc("GET /api/sessions", s.listSessions)
	m.HandleFunc("POST /api/sessions", s.createSession)
	m.HandleFunc("GET /api/sessions/{id}", s.getSession)
	m.HandleFunc("PATCH /api/sessions/{id}", s.updateSession)
	m.HandleFunc("DELETE /api/sessions/{id}", s.deleteSession)
	m.HandleFunc("POST /api/sessions/{id}/prompt", s.prompt)
	m.HandleFunc("POST /api/sessions/{id}/fork", s.forkSession)
	m.HandleFunc("POST /api/sessions/{id}/move", s.moveSession)
	m.HandleFunc("GET /api/sessions/{id}/inbox", s.inbox)
	m.HandleFunc("DELETE /api/sessions/{id}/inbox/{promptID}", s.cancelInbox)
	m.HandleFunc("GET /api/sessions/{id}/background", s.backgroundTasks)
	m.HandleFunc("GET /api/sessions/{id}/compaction", s.compactionSnapshot)
	m.HandleFunc("POST /api/sessions/{id}/interrupt", s.interrupt)
	m.HandleFunc("POST /api/sessions/{id}/steer/force", s.forceSteer)
	m.HandleFunc("POST /api/sessions/{id}/tools/{callID}/interrupt", s.interruptTool)
	m.HandleFunc("POST /api/sessions/{id}/compact", s.compact)
	m.HandleFunc("POST /api/sessions/{id}/title", s.summarizeTitle)
	m.HandleFunc("POST /api/sessions/{id}/undo", s.undo)
	m.HandleFunc("POST /api/sessions/{id}/redo", s.redo)
	m.HandleFunc("GET /api/sessions/{id}/messages", s.messages)
	// 撤回一条消息：从内存、投影和后续模型上下文里一并移除，重启也不会回来。
	m.HandleFunc("DELETE /api/sessions/{id}/messages/{messageID}", s.deleteMessage)
	// 任务清单的权威状态。桌面端打开历史会话时不能靠回放 task.updated 事件重建：
	// 事件接口一次只给一窗，长会话里后面更新的计划根本落在窗口外，画出来的和 CLI
	//（直接读存储）对不上。
	m.HandleFunc("GET /api/sessions/{id}/tasks", s.tasks)
	m.HandleFunc("GET /api/sessions/{id}/sentry", s.sentryForSession)
	m.HandleFunc("GET /api/sessions/{id}/permissions", s.permissions)
	m.HandleFunc("POST /api/sessions/{id}/permissions/{requestID}", s.replyPermission)
	m.HandleFunc("GET /api/sessions/{id}/forms", s.forms)
	m.HandleFunc("POST /api/sessions/{id}/forms/{formID}", s.replyForm)
	// 跨会话的"有人在等你回答"。浏览器只有一条事件流，看得见问题的只有当前这一条会话；
	// 这一句让侧栏看见别处卡住的会话，而不是让它在没人答的沉默里自己断掉。
	m.HandleFunc("GET /api/pending", s.pendingAll)
	m.HandleFunc("GET /api/usage/today", s.usageToday)
	m.HandleFunc("GET /api/sessions/{id}/events", s.events)
	m.HandleFunc("GET /api/sessions/{id}/event", s.stream)
	m.HandleFunc("POST /api/sessions/{id}/wait", s.wait)
	m.HandleFunc("GET /api/sessions/{id}/wait", s.wait)

	// The sidebar's pinned/archived marks, kept beside the sessions rather than
	// inside a session's own json: internal/store/views.go.
	m.HandleFunc("GET /api/session-views", s.listSessionViews)
	m.HandleFunc("PATCH /api/sessions/{id}/view", s.patchSessionView)

	m.HandleFunc("GET /api/approvals", s.approvals)
	m.HandleFunc("DELETE /api/approvals/{id}", s.deleteApproval)

	m.HandleFunc("GET /api/audit", s.listAudit)
	m.HandleFunc("DELETE /api/audit", s.trimAudit)
	s.registerRemote(m)

	m.HandleFunc("GET /api/jobs", s.listJobs)
	m.HandleFunc("POST /api/jobs", s.createJob)
	m.HandleFunc("PATCH /api/jobs/{id}", s.updateJob)
	m.HandleFunc("DELETE /api/jobs/{id}", s.deleteJob)
	m.HandleFunc("POST /api/jobs/{id}/run", s.runJob)

	// 哨兵 Bot：常驻巡逻，把“停下来了但清单没做完”的会话叫回去继续。
	// 它的留痕从存储读，所以重启之后问到的是全部记录，而不是这一次进程做过的事。
	m.HandleFunc("GET /api/sentry", s.sentryState)
	m.HandleFunc("PATCH /api/sentry", s.patchSentry)
	m.HandleFunc("POST /api/sentry/run", s.sentryRun)
	m.HandleFunc("DELETE /api/sentry/events/{id}", s.deleteSentryEvent)

	// 唤醒模式的常驻开关：状态、文本判定、任务创建与进度查询。
	m.HandleFunc("GET /api/ambient", s.ambientState)
	m.HandleFunc("PATCH /api/ambient", s.ambientSetMode)
	m.HandleFunc("POST /api/ambient/judge", s.ambientJudge)
	m.HandleFunc("POST /api/ambient/tasks", s.ambientCreateTask)
	m.HandleFunc("GET /api/ambient/tasks", s.ambientTasks)
	m.HandleFunc("DELETE /api/ambient/tasks/{id}", s.ambientDeleteTask)
	m.HandleFunc("GET /api/ambient/wakewatchdog", s.ambientWakeWatchdog)

	m.HandleFunc("GET /api/vcs/status", s.vcsStatus)
	m.HandleFunc("GET /api/vcs/diff", s.vcsDiff)
	m.HandleFunc("GET /api/vcs/log", s.vcsLog)
	m.HandleFunc("DELETE /api/vcs/log", s.deleteVcsCommit)
	m.HandleFunc("POST /api/vcs/snapshot", s.vcsSnapshot)
	m.HandleFunc("POST /api/vcs/push", s.vcsPush)
	m.HandleFunc("POST /api/vcs/push-only", s.vcsPushOnly)

	m.HandleFunc("GET /api/fs", s.fsList)
	m.HandleFunc("GET /api/fs/file", s.fsFile)
	m.HandleFunc("GET /api/fs/pick-result", s.fsPickResult)
	m.HandleFunc("GET /api/fs/raw", s.fsRaw)
	m.HandleFunc("GET /api/fs/resolve", s.fsResolve)
	m.HandleFunc("POST /api/fs/reveal", s.fsReveal)

	// A route that runs an arbitrary program is the one thing here the permission
	// engine cannot stand in front of, so when the configuration does not ask for it
	// the routes are not registered at all: a 404 tells the truth ("this server cannot
	// do that") where a 403 would only say "not with your token".
	if s.d.Cfg.Server.Terminals {
		s.registerTerminals(m)
	}
	// Same reasoning for the event door: an unconfigured triggers section has no
	// judge model, so the honest answer to an incoming event is that nothing here
	// can take it.
	if s.d.Triggers != nil {
		s.registerTriggers(m)
	}
	// Local reports are always listable; sending stays gated inside feedback.Send.
	s.registerFeedback(m)
}

// ------------------------------------------------------------ middleware

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.d.Log.Error("http panic", "path", r.URL.Path, "panic", rec)
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal server error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) auth(next http.Handler) http.Handler {
	token := strings.TrimSpace(s.d.Cfg.Server.Token)
	// A server with accounts but no master token must still be guarded: the
	// whole point of registering is that a visitor without a session is refused.
	// The old "no credential configured means open" branch stays only for the
	// server that configures neither, which is a loopback test server.
	accounts := s.d.Store != nil
	if token == "" && len(s.d.Cfg.Server.Keys) == 0 && !accounts {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The CSP intake, the health probe and the login endpoints themselves (plus
		// /api/auth/me, which only reports whether a credential is valid) are exempt
		// for the reason given at their registrations: the reporter and the gate
		// have no credential to offer yet.
		if r.URL.Path == "/healthz" || r.URL.Path == "/api/csp-report" ||
			r.URL.Path == "/api/auth/login" || r.URL.Path == "/api/auth/register" ||
			r.URL.Path == "/api/auth/me" ||
			r.Method == http.MethodOptions || s.publicAsset(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		got := ""
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			got = strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		} else if h := r.Header.Get("X-Copher-Token"); h != "" {
			got = strings.TrimSpace(h)
		} else {
			got = r.URL.Query().Get("token")
		}
		// The master token is the owner: every project, every method. A listed key is
		// a tenant with a scope, and the difference is decided right here rather than
		// in each handler, because a handler that forgets to ask is the bug that leaks
		// one project's sessions into another's.
		// A configured master token matches a non-empty credential. An empty server
		// token (accounts-only mode) must not match an empty request: ConstantTime-
		// Compare("", "") is 1, which would turn every anonymous visitor into the owner.
		if token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1 {
			s.next(next, w, r, scope{})
			return
		}
		for _, k := range s.d.Cfg.Server.Keys {
			if subtle.ConstantTimeCompare([]byte(got), []byte(strings.TrimSpace(k.Token))) != 1 {
				continue
			}
			if k.ReadOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error": fmt.Sprintf("the key %q is read-only, so it cannot make a %s request", k.Label, r.Method),
				})
				return
			}
			if !s.allow(w, r, k.Project) {
				return
			}
			s.next(next, w, r, scope{project: strings.TrimSpace(k.Project)})
			return
		}
		// A browser login: the token is a row in user_sessions, good for a month.
		// It reaches everything the master token reaches; a session has no tenant
		// scope because accounts here are single-owner.
		if u, exp, ok := s.userForSession(r.Context(), got); ok {
			next.ServeHTTP(w, withUserAuth(r, u, got, exp))
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
	})
}

// publicAsset is the static shell of the web UI: the page, its bundled assets under
// /_next/, everything under /ui/, and the loose files at the root of the embed
// directory. They are the same bytes for every visitor and hold no session data, so
// they are the only things a token does not have to be shown for. They have to be:
// a browser cannot put a bearer header on a document request, and it cannot put one
// on the css and js the page then loads either, so an authenticated page would be a
// page that never renders. Everything that reads or changes a session still answers
// 401, and the page asks for the token when it first meets one.
func (s *Server) publicAsset(path string) bool {
	switch path {
	case "/", "/index.html":
		return true
	}
	if strings.HasPrefix(path, "/ui/") || strings.HasPrefix(path, "/_next/") || strings.HasPrefix(path, "/bot-icons/") || strings.HasPrefix(path, "/model-icons/") {
		return true
	}
	return s.uiAssets[path]
}

// scope is what an API key said about itself: the tenant it may reach, empty when
// the caller holds the master token and therefore reaches everything.
type scope struct{ project string }

type scopeKey struct{}

// next hands the request to the routes with the scope attached and the tenant's
// request budget spent — in that order, so a request that is not allowed through
// never pays for a token.
func (s *Server) next(next http.Handler, w http.ResponseWriter, r *http.Request, sc scope) {
	if !s.quota(w, r, sc.project) {
		return
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), scopeKey{}, sc)))
}

// scopeOf is the tenant the presented key is limited to. Empty means the request
// carries the master token and is scoped by the query or this server's own project,
// which is how it has always worked.
func scopeOf(r *http.Request) scope {
	sc, _ := r.Context().Value(scopeKey{}).(scope)
	return sc
}

// allow reports whether the request's query agrees with the key's tenant. Asking
// for another project's data with a scoped key is refused rather than silently
// rewritten: a client that believes it listed project A while it got project B is
// wrong in a way no log will explain later.
func (s *Server) allow(w http.ResponseWriter, r *http.Request, project string) bool {
	if project == "" {
		return true
	}
	want := r.URL.Query().Get("projectID")
	if want == "" || want == project {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": fmt.Sprintf("this key only reaches project %q, not %q", project, want),
	})
	return false
}

// tenant is the project a listing is scoped to: the project the presented key names,
// otherwise what the query asks for, otherwise this server's own project. "*" asks
// for every tenant and a scoped key never gets it, because widening a scope by
// editing a query string is not a scope.
func (s *Server) tenant(r *http.Request) string {
	if sc := scopeOf(r); sc.project != "" {
		return sc.project
	}
	project := r.URL.Query().Get("projectID")
	if project == "" {
		project = s.d.Cfg.Project
	}
	if project == "*" {
		return ""
	}
	return project
}

// quota spends one token from the tenant's request budget and reports whether the
// request may proceed. The budget is per project rather than per key because a
// project is the thing that is charged: several keys for one tenant are one tenant.
// A rate of zero, which is the default, buys no limiter at all.
func (s *Server) quota(w http.ResponseWriter, r *http.Request, project string) bool {
	rps := s.d.Cfg.Server.RatePerMinute
	if rps <= 0 {
		return true
	}
	if project == "" {
		project = s.d.Cfg.Project
	}
	if !s.buckets.get(rps, project).Allow() {
		w.Header().Set("Retry-After", "5")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": fmt.Sprintf("project %q is over its budget of %g requests per minute", project, rps),
		})
		return false
	}
	return true
}

// buckets keeps the limiters built so far: creating a bucket when a project first
// asks for one is the difference between "per project" and "since the process
// started".
type buckets struct {
	mu sync.Mutex
	m  map[string]*rate.Limiter
}

func (b *buckets) get(rps float64, key string) *rate.Limiter {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]*rate.Limiter{}
	}
	l, ok := b.m[key]
	if !ok {
		// The burst is a minute of budget: a client that was idle and then fires a
		// page of requests is not over budget, and a client that keeps firing is.
		burst := int(rps)
		if burst < 1 {
			burst = 1
		}
		l = rate.NewLimiter(rate.Limit(rps/60), burst)
		b.m[key] = l
	}
	return l
}

func (s *Server) cors(next http.Handler) http.Handler {
	allowed := s.d.Cfg.Server.CORS
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && len(allowed) > 0 {
			if matchOrigin(allowed, origin) {
				if contains(allowed, "*") {
					w.Header().Set("Access-Control-Allow-Origin", "*")
				} else {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Add("Vary", "Origin")
				}
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, Idempotency-Key, X-Copher-Token, X-Copher-Lang")
				w.Header().Set("Access-Control-Expose-Headers", "Content-Type")
				w.Header().Set("Access-Control-Max-Age", "600")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func matchOrigin(allowed []string, origin string) bool {
	for _, a := range allowed {
		if a == "*" || strings.EqualFold(a, origin) {
			return true
		}
		if strings.HasPrefix(a, "http://*.") || strings.HasPrefix(a, "https://*.") {
			scheme := strings.SplitN(a, "://", 2)[0]
			suffix := strings.TrimPrefix(strings.SplitN(a, "://", 2)[1], "*")
			if strings.HasPrefix(origin, scheme+"://") && strings.HasSuffix(origin, suffix) {
				return true
			}
		}
	}
	return false
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------ helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// The API must never be served from a browser cache. Sharing an origin
	// with another local app (for example an old OpenCode UI on port 4096)
	// would otherwise let stale HTML or JS be replayed against copher.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	case errors.Is(err, shell.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case errors.Is(err, session.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case errors.Is(err, session.ErrClosed):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case errors.Is(err, session.ErrLimit):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusGatewayTimeout, map[string]any{"error": "timed out"})
	case errors.Is(err, context.Canceled):
		// The client went away.
	default:
		s.d.Log.Error("http handler error", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
}

func (s *Server) bad(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
}

func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	limit := s.d.Cfg.Server.BodySize
	if limit <= 0 {
		limit = 16 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			s.bad(w, "request body is empty")
		} else {
			s.bad(w, "invalid JSON: "+err.Error())
		}
		return false
	}
	return true
}

func (s *Server) actor(r *http.Request) (*session.Actor, error) {
	a, err := s.d.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if !s.sameTenant(r, a.Meta().ProjectID) {
		// Not found rather than forbidden: confirming which ids another tenant holds
		// is a leak of its own.
		return nil, store.ErrNotFound
	}
	return a, nil
}

// sameTenant is the tenant check for a resource named by id. A scoped key reaches
// its own project and nothing else; the master token carries no scope and therefore
// reaches every project, which is what "the owner" means here. Listings differ on
// purpose: they take the project from the query, because a list of nothing is a
// legitimate answer while a 404 on a session the caller knows the id of is not.
func (s *Server) sameTenant(r *http.Request, projectID string) bool {
	sc := scopeOf(r)
	return sc.project == "" || sc.project == projectID
}

// ownSession is the same boundary for the handlers that go straight to the store
// instead of through an Actor. A tenant line that only holds for the popular
// endpoints is not a tenant line, so delete, fork, move and the event log ask too.
func (s *Server) ownSession(w http.ResponseWriter, r *http.Request) bool {
	meta, err := s.d.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return false
	}
	if s.sameTenant(r, meta.ProjectID) {
		return true
	}
	s.fail(w, store.ErrNotFound)
	return false
}

func queryInt(r *http.Request, name string, def int) int {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func queryUint(r *http.Request, name string) (uint64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func queryBool(r *http.Request, name string) bool {
	v := r.URL.Query().Get(name)
	return v == "1" || strings.EqualFold(v, "true")
}

// ------------------------------------------------------------ metadata

func (s *Server) registerUI(m *http.ServeMux) {
	sub, err := uiSubFS()
	if err != nil {
		return
	}
	fileServer := http.FileServer(http.FS(sub))
	// uiIndex answers for the page itself. Handing it to http.FileServer would not
	// work: a request whose path ends in index.html gets a redirect to "./", and "./"
	// is this same route, so the browser follows its own redirect until it gives up.
	uiIndex := func(w http.ResponseWriter) {
		data, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		setCSP(w)
		_, _ = w.Write(data)
	}
	serve := func(w http.ResponseWriter, r *http.Request, name string, immutable bool) {
		if f, err := sub.Open(name); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		} else {
			f.Close()
		}
		if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
			w.Header().Set("Content-Type", ct)
			// The export's error page is a document like any other, and comes by here
			// rather than through uiIndex.
			if strings.HasPrefix(ct, "text/html") {
				setCSP(w)
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if immutable {
			// _next/static 的文件名带内容哈希：换了内容就换名字，所以可以放心长缓存。
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + strings.TrimPrefix(name, "/")
		fileServer.ServeHTTP(w, r2)
	}

	m.HandleFunc("GET /ui/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/ui/")
		if path == "" || path == "/" {
			uiIndex(w)
			return
		}
		if strings.Contains(path, "..") {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		}
		name := strings.TrimPrefix(path, "/")
		if _, err := sub.Open(name); err != nil {
			// 没有点号的路径是页面内导航，交给 SPA 的入口页
			if strings.Contains(name, ".") {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
				return
			}
			uiIndex(w)
			return
		}
		serve(w, r, name, strings.HasPrefix(name, "_next/static/"))
	})

	// Next.js 静态导出把 public/ 下的文件放在站点根上；内置 Bot 图标走 /bot-icons/*。
	// 这类文件没有内容哈希，不设 immutable 长缓存，免得换图标后浏览器还显示旧的。
	// 内置的厂商模型 logo 走 /model-icons/*，同样来自 public/。
	m.HandleFunc("GET /model-icons/{path...}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("path")
		if name == "" || strings.Contains(name, "..") {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		}
		serve(w, r, "model-icons/"+name, false)
	})

	m.HandleFunc("GET /bot-icons/{path...}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("path")
		if name == "" || strings.Contains(name, "..") {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		}
		serve(w, r, "bot-icons/"+name, false)
	})

	// 构建产物的资源目录在站点根上（/_next/…），浏览器要按这个前缀取。
	m.HandleFunc("GET /_next/{path...}", func(w http.ResponseWriter, r *http.Request) {
		rest := r.PathValue("path")
		if rest == "" || strings.Contains(rest, "..") {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
			return
		}
		serve(w, r, "_next/"+rest, strings.HasPrefix(rest, "static/"))
	})

	// 静态导出还会把 favicon、图标之类散落在产物根下。逐个登记，而不是硬编码文件名：
	// 前端换资源不需要动 Go 代码。
	if entries, err := fs.ReadDir(sub, "."); err == nil {
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || name == "index.html" || strings.ContainsAny(name, `{}()*?\ "'<>`) {
				continue
			}
			s.uiAssets["/"+name] = true
			m.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
				serve(w, r, name, false)
			})
		}
	}

	m.HandleFunc("GET /index.html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		uiIndex(w)
	})
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if r.URL.Query().Get("json") == "1" || r.URL.Query().Get("api") == "1" {
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "copher", "version": version.Version,
			"events": "/api/sessions/{id}/event", "health": "/healthz",
			"ui": "/",
		})
		return
	}
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "copher", "version": version.Version,
			"events": "/api/sessions/{id}/event", "health": "/healthz",
			"ui": "/",
		})
		return
	}
	sub, err := uiSubFS()
	if err == nil {
		if data, err := fs.ReadFile(sub, "index.html"); err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			setCSP(w)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name": "copher", "version": version.Version,
		"events": "/api/sessions/{id}/event", "health": "/healthz",
		"ui": "/",
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	// The version is how the desktop tells whether an upgrade took effect; a cached
	// answer would keep it reporting the previous build.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"version": version.Version,
		"uptime":  time.Since(s.d.Started).Seconds(),
	})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, "# HELP copher_build_info Build information.\n")
	fmt.Fprintf(w, "# TYPE copher_build_info gauge\n")
	fmt.Fprintf(w, "copher_build_info{version=%q} 1\n", version.Version)
	fmt.Fprintf(w, "# HELP copher_uptime_seconds Process uptime.\n")
	fmt.Fprintf(w, "# TYPE copher_uptime_seconds gauge\n")
	fmt.Fprintf(w, "copher_uptime_seconds %.3f\n", time.Since(s.d.Started).Seconds())
	fmt.Fprintf(w, "# HELP copher_sessions_loaded Sessions currently resident in memory.\n")
	fmt.Fprintf(w, "# TYPE copher_sessions_loaded gauge\n")
	fmt.Fprintf(w, "copher_sessions_loaded %d\n", s.d.Sessions.SessionCount())
	fmt.Fprintf(w, "# HELP copher_goroutines Goroutine count.\n")
	fmt.Fprintf(w, "# TYPE copher_goroutines gauge\n")
	fmt.Fprintf(w, "copher_goroutines %d\n", runtime.NumGoroutine())
	fmt.Fprintf(w, "# HELP copher_mcp_servers Connected MCP servers.\n")
	fmt.Fprintf(w, "# TYPE copher_mcp_servers gauge\n")
	fmt.Fprintf(w, "copher_mcp_servers %d\n", len(s.d.MCP.Servers()))
	// The counters are the work of the rest of the process: a turn, a tool call, a
	// provider attempt and a token total each recorded itself where it happened.
	// A client that hung up mid-scrape is not an error worth logging, because the
	// response is already on its way out and there is nothing left to send.
	_, _ = s.d.Metrics.WriteTo(w)
}

func (s *Server) versionInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"version": version.Version, "name": "copher"})
}

func (s *Server) configInfo(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Cfg
	providers := make([]map[string]any, 0, len(cfg.Providers))
	for id, p := range cfg.Providers {
		providers = append(providers, map[string]any{
			"id": id, "type": p.Type, "baseURL": p.BaseURL, "models": p.Models,
		})
	}
	// A default that resolves to the offline provider is this process's fallback, not
	// a choice: reported as the model of a new conversation it would have the client
	// preselect a fake assistant. Empty says what the person actually has — nothing —
	// and the composer then asks them to configure one.
	model := cfg.Model
	if m, ok := s.d.Providers.Model(model); ok && m.Hidden {
		model = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":         "copher",
		"version":      version.Version,
		"model":        model,
		"smallModel":   cfg.SmallModel,
		"defaultAgent": cfg.DefaultAgent,
		"workdir":      cfg.Workdir,
		// A new task that has not picked a workspace lands here — the same
		// session.ScratchLocation the worker uses, so the path shown before the task
		// exists is the path it gets. os.TempDir answers /tmp on Unix and %TEMP% on
		// Windows; the client never has to guess which.
		"scratchWorkspace": s.d.ScratchWorkspace,
		"root":             cfg.Root,
		"project":          cfg.Project,
		"agents":           cfg.Agents,
		"providers":        providers,
		"limits": map[string]any{
			// A zero ceiling is the answer "not counted", not a missing value, so it is
			// reported as zero and read as such: a client that shows these has to say
			// 不限 rather than invent a default the operator turned off.
			"maxSteps":     cfg.Limits.MaxSteps,
			"maxToolCalls": cfg.Limits.MaxToolCalls,
			"turnAsk":      cfg.Limits.TurnAskWanted(),
			"turnAskCalls": cfg.Limits.TurnAskCalls,
			"turnAskAfter": cfg.Limits.TurnAskAfter.String(),
			// The patience an interjection has before the turn is made to read it:
			// a client that shows a wait has to say what ends it.
			"steerForceAfter": cfg.Limits.SteerForce.String(),
			// How long a turn waits on a silent model stream before calling it a
			// stall; "0s" means the guard is off and the turn waits for turnTimeout.
			"streamIdleTimeout": cfg.Limits.StreamIdleTimeout.String(),
			"maxParallelTools":  cfg.Limits.MaxParallelTools,
			"toolOutputBytes":   cfg.Limits.ToolOutputBytes,
			"maxSessions":       cfg.Limits.MaxSessions,
			"turnTimeout":       cfg.Limits.TurnTimeout.String(),
			"loopBreaks":        cfg.Limits.LoopBreaks,
			"idleTTL":           cfg.Limits.IdleTTL.String(),
		},
		"compaction": cfg.Compaction,
		"vcs":        cfg.VCS,
	})
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	if s.d.Push == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "push is not enabled",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": s.d.Push.List(r.Context())})
}

func (s *Server) registerDevice(w http.ResponseWriter, r *http.Request) {
	if s.d.Push == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "push is not enabled",
		})
		return
	}
	var body struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid body"})
		return
	}
	if err := s.d.Push.Register(r.Context(), body.ID, body.Name, body.Token); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) unregisterDevice(w http.ResponseWriter, r *http.Request) {
	if s.d.Push == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "push is not enabled",
		})
		return
	}
	id := r.PathValue("id")
	if err := s.d.Push.Unregister(r.Context(), id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"models": s.d.Providers.VisibleModels()})
}

func (s *Server) agents(w http.ResponseWriter, r *http.Request) {
	// A file-defined agent cannot be edited through the panel (its md wins every
	// reload), so the response names the file and the panel greys the form out.
	agents := map[string]map[string]any{}
	for name, ag := range s.d.Cfg.Agents {
		entry := map[string]any{}
		raw, _ := json.Marshal(ag)
		_ = json.Unmarshal(raw, &entry)
		if file, ok := config.AgentFileFor(s.d.Cfg.Workdir, name); ok {
			entry["file"] = file
		}
		agents[name] = entry
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents, "default": s.d.Cfg.DefaultAgent})
}

func (s *Server) tools(w http.ResponseWriter, r *http.Request) {
	type view struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Mutating    bool            `json:"mutating"`
		Schema      json.RawMessage `json:"schema"`
	}
	var out []view
	for _, name := range s.d.Tools.Names() {
		t, ok := s.d.Tools.Get(name)
		if !ok {
			continue
		}
		out = append(out, view{Name: t.Name(), Description: t.Description(), Mutating: t.Mutating(), Schema: t.Schema()})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": out})
}

// browserStatus answers the C-zone browser panel: whether a browser is open for
// this session and, if so, what page it is showing. The panel polls this to show
// the address and title before reaching for a screenshot.
func (s *Server) browserStatus(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sid")
	open, url, title, _ := tool.BrowserStatus(r.Context(), sid)
	writeJSON(w, http.StatusOK, map[string]any{
		"open":  open,
		"url":   url,
		"title": title,
	})
}

// browserScreenshot returns the session's browser page as a PNG, for the C-zone
// panel to display a live view of the page the AI is acting on. It reuses the
// same browser the browser tool drives, so the panel and the AI act on one
// window. 404 when the AI has not opened a browser for this session.
func (s *Server) browserScreenshot(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sid")
	png, err := tool.BrowserScreenshot(r.Context(), sid)
	if errors.Is(err, tool.ErrBrowserNotOpen) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no browser open for this session"})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}

// browserClose closes the browser opened for the finished-result preview. The
// "验证完毕" button calls this after answering the preview gate, and the UI can
// also call it when leaving the session so no window lingers behind the work.
func (s *Server) browserClose(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionID"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	sid := body.SessionID
	if sid == "" {
		sid = r.URL.Query().Get("sid")
	}
	tool.StopBrowserForSession(sid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) skills(w http.ResponseWriter, r *http.Request) {
	// Listing skills is how a person checks that the skill they just installed arrived,
	// so it reads disk now rather than the snapshot the process started with.
	if err := s.d.Skills.Rescan(); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": s.d.Skills.List()})
}

func (s *Server) mcpInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"servers": s.d.MCP.Servers()})
}

// fonts lists what the settings panel may offer as UI / code fonts. The list
// is the machine running the sidecar, which is the same machine as the desktop
// shell; names without a local font simply fall back in the browser.
func (s *Server) fonts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"fonts": fonts.Families()})
}
