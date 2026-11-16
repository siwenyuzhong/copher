# Copher 智能体平台实现方案（Go 后端 / 高并发）

> 目标：用 Go 实现一个「编码智能体服务」，能力面对标 OpenCode V2 的会话、工具、权限、Provider、扩展与多客户端模型；单节点可承载数千活跃会话，并可水平扩展。
---

## 0. 结论摘要（TLDR）

| 维度 | 选型 |
| --- | --- |
| 语言/运行时 | Go 1.24+，单二进制，`net/http`（Go 1.22+ 路由）或 chi |
| 并发模型 | **每会话一个 Actor（mailbox goroutine）+ 每回合一个执行 goroutine**；只读工具并行、写工具串行、全局信号量限流 |
| 事件模型 | **语义事件持久化 + token 增量只在内存广播**；SSE 带 `seq`，支持断线续传与快照重同步 |
| 存储（单机） | SQLite（WAL，纯 Go 驱动）+ 本地对象目录；单写者批量提交 |
| 存储（集群） | PostgreSQL + S3 兼容对象存储 + 会话租约（lease/fencing） |
| 扩展 | 远程/本地 MCP、Skills、Commands、WASM 插件（wazero）；不加载 Go `.so` |
| 沙箱 | Linux：cgroup v2 + seccomp + 用户命名空间；多租户用 container/Firecracker 池 |
| 观测 | OpenTelemetry + Prometheus + 结构化日志（sessionID 贯穿） |
| 关键取舍 | 不做「每 token 一次 DB 写」；不做跨节点全局 pub/sub，优先**会话粘性 + 属主转发** |

单节点容量目标（I/O 密集，非 CPU 密集）：

| 指标 | 目标 |
| --- | --- |
| 注册会话 | 10k（空闲会话可换出） |
| 同时流式会话 | 500–1,500 |
| token 增量事件 | 5–10 万/秒（客户端侧 20–50ms 合并） |
| 持久化写入 | 1–3k 事务/秒（批量） |
| 首 token 延迟（TTFT） | 主要受 Provider 影响，网关开销 < 20ms |

---

## 1. 范围与功能矩阵

### 1.1 必须对标（MVP）

- **会话**：创建/查询/分叉/移动/删除、提示词、打断、收件箱（steer/queue）、消息历史
- **消息模型**：user / assistant（text、reasoning、tool call）/ tool result / system / compaction / shell / skill
- **Agent**：build、plan、general、explore、title、summary、compaction；自定义 Agent（模型、提示词、工具集、权限）
- **Provider**：OpenAI Chat/Responses、Anthropic Messages、Gemini、Bedrock、OpenAI 兼容网关；流式、重试、限流、用量与成本
- **工具**：`read`、`glob`、`grep`、`edit`、`write`、`patch`、`shell`（前台/后台）、`webfetch`、`websearch`、`question`、`skill`、`subagent`
- **权限**：有序规则、通配符、`allow/ask/deny`、会话内审批、项目级「始终允许」、组织级硬拒绝
- **上下文管理**：系统提示组装、指令文件、token 预算、自动/手动压缩
- **流式协议**：SSE 事件流 + 断线续传
- **存储与恢复**：进程重启后会话可恢复；回合级检查点
- **多客户端**：TUI / Web / 桌面 / 编辑器共用同一服务端

### 1.2 第二阶段

- MCP（stdio + HTTP，OAuth）、Skills、Commands、References
- Subagent 嵌套、后台子会话、任务通知
- Code Mode（JS 沙箱里编排工具）
- Git 集成：worktree、diff、快照/回滚
- PTY 终端（WebSocket）
- 插件（WASM 或 sidecar）
- 多租户、配额、审计
- spec 驱动的外层循环（`copher quest` / TUI `/quest`，见 §5.7）已做：判定者是代码，不是模型

### 1.3 非目标（至少前两期不做）

- 自研模型推理
- 完整 IDE / LSP 深度语义分析（先做诊断透传）
- ~~浏览器自动化（先用 MCP/Playwright sidecar 替代）~~ 已做：内置 `browser` 工具直连本机 Chromium 的 DevTools Protocol（`internal/tool/browser.go`），无 sidecar、无新依赖
- 与 OpenCode 插件 API 二进制兼容

---

## 2. 总体架构

```text
┌──────────────────────────────────────────────────────────────────────┐
│                          Clients                                   │
│  TUI / Web / Desktop / Editor(ACP) / SDK        │
└───────────────┬──────────────────────────────────┬───────────────────┘
                │ HTTPS (REST)                     │ SSE / WS
┌───────────────▼──────────────────────────────────▼───────────────────┐
│                        API Gateway (Go)                              │
│  authn/authz · 限流 · 幂等 · 会话路由(粘性/转发) · SSE 扇出          │
└───────────────┬──────────────────────────────────┬───────────────────┘
                │                                  │
┌───────────────▼────────────┐      ┌──────────────▼───────────────────┐
│      Session Orchestrator  │      │        Event Bus                 │
│  Actor Registry · Mailbox  │─────▶│  per-session ring + subscriber   │
│  Turn Engine · Inbox       │      │  seq / resume / resync           │
└───────┬──────────┬─────────┘      └──────────────────────────────────┘
        │          │
        │          └──────────────┐
┌───────▼────────┐   ┌────────────▼─────────┐   ┌──────────────────────┐
│  Inference     │   │   Tool Runtime       │   │  Extension Runtime   │
│  adapters      │   │  fs/search/shell/web │   │  MCP / Skills /      │
│  retry/limits  │   │  sandbox / PTY       │   │  Commands / Plugins  │
└───────┬────────┘   └────────────┬─────────┘   └──────────┬───────────┘
        │                         │                        │
┌───────▼─────────────────────────▼────────────────────────▼───────────┐
│                     Policy / Permission Engine                       │
│   ordered rules · saved approvals · org policies · audit log         │
└───────────────────────────────┬──────────────────────────────────────┘
                                │
┌───────────────────────────────▼──────────────────────────────────────┐
│  Storage: Event Log + Projections (SQLite/PG) + Blob Store + Config   │
└──────────────────────────────────────────────────────────────────────┘
```

### 2.1 部署形态

| 阶段 | 形态 | 说明 |
| --- | --- | --- |
| P1 | 单进程单机 | SQLite + 本地磁盘；面向个人/小团队 |
| P2 | API 无状态多副本 + PG | 会话租约，粘性路由，对象存储 |
| P3 | 执行面独立 | 沙箱 Worker 池（容器/Firecracker），按会话亲和调度 |
| P4 | 多租户 SaaS | 租户配额、预算、审计、跨区 |

### 2.2 关键设计原则

1. **服务端拥有全部状态与工具执行权**。
2. **写路径单写者**：同一会话的事件与消息只由一个 goroutine 追加，天然无锁且保序。
3. **持久化语义事件，不持久化 token 流**：token delta 是可丢弃的；回合结束/工具状态变化才落库。
4. **一切阻塞都有上限**：Provider、工具、SSE 写、DB 写、队列，全部有超时/容量/背压。
5. **权限默认拒绝**：未匹配规则一律 `ask`；组织策略只能收紧，不能放宽。
6. **可重放**：事件日志 + 快照是恢复、导出、审计、测试回放的唯一事实来源。

---

## 3. 领域模型与存储

### 3.1 核心实体

```text
Project ──< Location ──< Session ──< Message ──< Part
                             │           └──< ToolCall
                             ├──< InboxItem
                             ├──< PermissionRequest
                             ├──< Compaction
                             └──< Snapshot / Worktree
Provider ──< Model ──< Credential
```

- **Project**：仓库根（VCS 检测结果）
- **Location**：真正的工作目录 + 该目录生效的配置。一个服务可同时加载多个 Location，按需加载、LRU 淘汰
- **Session**：模型、Agent、状态、父会话、租约
- **Message/Part**：消息是容器，Part 是可流式更新的最小单元（text/reasoning/tool）
- **Inbox**：运行中收到的用户输入，`steer`（回合边界插入）或 `queue`（排队）

### 3.2 Schema（PostgreSQL 版，SQLite 可裁剪）

```sql
CREATE TABLE sessions (
  id            TEXT PRIMARY KEY,
  project_id    TEXT NOT NULL,
  location_id   TEXT NOT NULL,
  parent_id     TEXT REFERENCES sessions(id),
  agent         TEXT NOT NULL,
  model         TEXT NOT NULL,
  title         TEXT,
  status        TEXT NOT NULL,          -- idle|running|waiting_permission|error
  revision      BIGINT NOT NULL DEFAULT 0,
  owner         TEXT,                   -- 节点 ID（集群）
  lease_epoch   BIGINT NOT NULL DEFAULT 0,
  lease_expires TIMESTAMPTZ,
  usage_input   BIGINT NOT NULL DEFAULT 0,
  usage_output  BIGINT NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL,
  updated_at    TIMESTAMPTZ NOT NULL
);

CREATE TABLE messages (
  id         TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq        BIGINT NOT NULL,
  role       TEXT NOT NULL,
  agent      TEXT,
  model      TEXT,
  summary_of TEXT,
  created_at TIMESTAMPTZ NOT NULL,
  UNIQUE (session_id, seq)
);

CREATE TABLE parts (
  id         TEXT PRIMARY KEY,
  message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  ordinal    INT NOT NULL,
  kind       TEXT NOT NULL,             -- text|reasoning|tool|file|...
  state      TEXT NOT NULL,             -- streaming|done|error
  content    JSONB NOT NULL,
  UNIQUE (message_id, ordinal)
);

CREATE TABLE tool_calls (
  id           TEXT PRIMARY KEY,
  session_id   TEXT NOT NULL,
  message_id   TEXT NOT NULL,
  name         TEXT NOT NULL,
  input        JSONB NOT NULL,
  state        TEXT NOT NULL,
  output_blob  TEXT,                    -- 大输出外置
  error        TEXT,
  started_at   TIMESTAMPTZ,
  finished_at  TIMESTAMPTZ
);

-- 语义事件日志：恢复/审计/回放
CREATE TABLE session_events (
  session_id TEXT NOT NULL,
  seq        BIGINT NOT NULL,
  epoch      BIGINT NOT NULL,
  type       TEXT NOT NULL,
  payload    JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (session_id, seq)
);

CREATE TABLE snapshots (
  id         TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  seq        BIGINT NOT NULL,
  state      JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE permissions (
  id         TEXT PRIMARY KEY,
  session_id TEXT NOT NULL,
  action     TEXT NOT NULL,
  resource   TEXT NOT NULL,
  decision   TEXT,                      -- once|always|reject
  expires_at TIMESTAMPTZ
);

CREATE TABLE approvals (                -- 项目级「始终允许」
  id         TEXT PRIMARY KEY,
  project_id TEXT NOT NULL,
  action     TEXT NOT NULL,
  pattern    TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);
```

### 3.3 事件溯源与投影

- **事实**：`session_events`（追加写，`PRIMARY KEY(session_id, seq)` 保证单调）
- **读模型**：`sessions/messages/parts/tool_calls` 由投影器更新
- **快照**：每 200 条事件或每回合结束写一次；恢复时「最近快照 + 其后事件」
- **一致性**：同一会话由 Actor 串行追加，本地无需分布式锁；跨节点用 `lease_epoch` 做 fencing（append 时带 epoch，旧属主写入被拒绝）

事件类型建议：

```text
session.created        session.agent.changed      session.model.changed
turn.started           turn.finished              turn.failed
message.started        message.part.updated       message.completed
tool.started           tool.updated                tool.completed
permission.requested   permission.replied          policy.denied
inbox.enqueued         inbox.consumed              compaction.started
compaction.completed   session.idle                session.error
```

### 3.4 写入策略（高并发的关键）

| 数据 | 策略 |
| --- | --- |
| token 增量 | **只进内存**，不落库；客户端断线用快照 + 后续事件补齐 |
| part 文本 | 回合内每 1–2s 或达到 4KB 落一次；回合结束强制落库 |
| 工具状态 | 状态变化时落库（开始/结束/错误） |
| 事件日志 | 批量提交：每 10ms 或 64 条，单事务 |
| 大输出 | 超过 64KB 写对象存储/本地文件，DB 只存引用 |
| 用量 | 回合结束批量更新；成本异步聚合 |

> 反模式：每个 token 一次 `UPDATE`/`INSERT`。在 1k 并发流下会直接把 DB 打满，且 99% 的中间态没有恢复价值。

### 3.5 存储实现建议

- SQLite：`modernc.org/sqlite`（免 cgo），`journal_mode=WAL`、`busy_timeout=5s`、`synchronous=NORMAL`；**全局单写连接**，读用连接池
- PostgreSQL：`pgx/v5` + `sqlc`；事件表按 `session_id` 哈希分区（大规模时）
- 迁移：`pressly/goose`
- Blob：本地 CAS 目录（`sha256` 命名）或 S3；上传走流式，限制大小

---

## 4. 并发模型（核心）

### 4.1 三层并发

```text
连接层：每 SSE 连接 1 个写 goroutine（可 10k 级）
会话层：每活跃会话 1 个 Actor goroutine（状态机）
回合层：每回合 1 个执行 goroutine（调用 Provider / 工具编排）
```

- **Actor 只做状态机**：接收命令、切换状态、维护 Inbox，绝不阻塞在 I/O 上
- **执行 goroutine 做重活**：Provider 流读取、工具调度；可被 `interrupt` 取消
- **工具子 goroutine**：受 `errgroup` + 信号量约束，禁止无限扩散

### 4.2 会话 Actor

```go
type Actor struct {
    id      string
    ctx     context.Context
    cancel  context.CancelFunc
    mailbox chan Command      // cap 64，满则 429 / 背压
    bus     *event.Bus
    store   Store
    mu      sync.Mutex        // 保护 run 指针
    run     *Run              // 当前回合，nil 表示空闲
    inbox   *Inbox
    done    chan struct{}
}

func (a *Actor) Loop() {
    defer close(a.done)
    for {
        select {
        case <-a.ctx.Done():
            a.stopRun()
            return
        case cmd := <-a.mailbox:
            a.handle(cmd)     // 只做内存操作，毫秒级
        }
    }
}

func (a *Actor) handle(cmd Command) {
    switch c := cmd.(type) {
    case *Prompt:
        if a.run != nil {
            a.inbox.Push(c)          // 运行中：steer 或 queue
            a.bus.Publish(Event{Type: "inbox.enqueued", ...})
            return
        }
        a.startRun(c)
    case *Interrupt:
        if a.run != nil { a.run.Cancel() }
    case *PermissionReply:
        if a.run != nil { a.run.Permissions.Resolve(c) }
    case *Compact:
        a.requestCompaction(c)
    case *runFinished:
        a.run = nil
        a.bus.Publish(Event{Type: "session.idle"})
        a.drainInbox()               // 有排队输入则立刻开新回合
    }
}
```

执行侧：

```go
func (a *Actor) startRun(p *Prompt) {
    ctx, cancel := context.WithCancel(a.ctx)
    run := &Run{ID: p.ID, Cancel: cancel, Permissions: NewPermissionSet()}
    a.mu.Lock(); a.run = run; a.mu.Unlock()

    go func() {
        defer func() {
            cancel()
            a.mailbox <- &runFinished{ID: p.ID}   // 回到 Actor 串行化状态
        }()
        a.execute(ctx, run, p)
    }()
}
```

要点：

- 同一会话**永远只有一个** `execute` 在跑 → 消息顺序、工具副作用顺序天然确定
- `interrupt` 不杀 goroutine，只 `cancel()`；执行侧在 `ctx.Err()` 处收尾并落一条 `turn.failed(interrupted)`
- Actor 的 `mailbox` 有界：满了返回 `429`，避免内存被无限输入撑爆

### 4.3 会话注册表（避免全局锁）

```go
type Registry struct {
    shards [256]struct {
        mu   sync.RWMutex
        m    map[string]*Actor
    }
    sf singleflight.Group
}

func (r *Registry) Get(ctx context.Context, id string) (*Actor, error) {
    s := &r.shards[hash(id)%256]
    s.mu.RLock(); a := s.m[id]; s.mu.RUnlock()
    if a != nil { return a, nil }

    v, err, _ := r.sf.Do(id, func() (any, error) {
        return r.loadOrCreate(ctx, id)   // 从 DB 恢复 + 重放事件
    })
    return v.(*Actor), err
}
```

- 空闲会话按 TTL（如 10 分钟）换出：取消 Actor、释放内存，状态已在 DB
- LRU 用近似算法（分段 Clock），不要为了精确 LRU 加全局锁

### 4.4 事件总线与背压

```go
type Event struct {
    Seq  uint64
    Type string
    Data json.RawMessage
}

type Bus struct {
    mu   sync.RWMutex
    ring []Event           // 固定容量，覆盖最旧
    subs map[uint64]*Sub
    seq  uint64
}

func (b *Bus) Publish(e Event) uint64 {
    b.mu.Lock()
    b.seq++
    e.Seq = b.seq
    b.ring[e.Seq%uint64(len(b.ring))] = e
    for _, s := range b.subs {
        s.push(e)
    }
    b.mu.Unlock()
    return e.Seq
}

func (s *Sub) push(e Event) {
    select {
    case s.ch <- e:
    default:
        atomic.AddUint64(&s.dropped, 1)
        atomic.StoreUint32(&s.stale, 1)   // 慢消费者：标记需要 resync
    }
}
```

客户端读取语义：

1. 带 `Last-Event-ID: 1043` 连接 → 从 `seq=1044` 开始
2. 若请求的 seq 已不在 ring 中 → 先发 `session.resync`（含当前快照），再续增量
3. 心跳每 15s：`event: ping`
4. 每连接写缓冲 + **合并窗口**（20–50ms）：把同一 part 的多个 token delta 合并成一条，显著降低 JSON 编码与网络开销

### 4.5 工具调度

| 类别 | 并发策略 |
| --- | --- |
| `read`/`glob`/`grep`/`webfetch`/`websearch` | 可并行，单回合上限 8 |
| `edit`/`write`/`patch` | **串行**（同文件互斥 + 全局有序） |
| `shell` | 并行但受全局/租户信号量约束；每会话上限 2 |
| `subagent` | 独立会话，受父会话配额与嵌套深度限制 |
| MCP 工具 | 并发，按 server 单独限流 + 超时 |

```go
sem := semaphore.NewWeighted(int64(cfg.MaxParallelTools))
g, ctx := errgroup.WithContext(runCtx)
g.SetLimit(cfg.MaxParallelTools)

for _, call := range calls {
    call := call
    if call.Mutating {
        // 写操作：串行执行，避免竞态与补丁冲突
        if err := call.Execute(ctx); err != nil { ... }
        continue
    }
    if err := sem.Acquire(ctx, 1); err != nil { break }
    g.Go(func() error {
        defer sem.Release(1)
        return call.Execute(ctx)
    })
}
err := g.Wait()
```

**Doom loop 防护**：连续 N 次相同工具 + 相同输入 → 中止回合并提示模型；工具失败重试最多 2 次。

### 4.6 Provider 限流与公平调度

Provider 是外部瓶颈，必须做**按凭证的并发/速率控制**：

```go
type Limiter struct {
    conc  *semaphore.Weighted        // 并发上限
    rps   *rate.Limiter              // 请求速率
    tps   *rate.Limiter              // token 速率（可选）
    adaptive atomic.Int32            // AIMD：429/5xx 降，成功回升
}
```

- 每个 `(provider, credential)` 一个 Limiter
- 跨会话公平：**赤字轮询（DRR）** 把可用槽位分给会话，避免一个大会话饿死其他会话
- 429/5xx：指数退避 + 抖动；尊重 `Retry-After`
- 超时分层：连接 10s、首 token 60s、空闲流 120s、总回合可配
- 失败降级：同 Provider 换模型 → 换 Provider（需显式配置，避免静默换模型导致行为漂移）

### 4.7 取消与生命周期

```text
server ctx
  └── session ctx        (会话删除 / 换出 / 关闭)
        └── run ctx      (interrupt / 回合超时 / 预算耗尽)
              ├── provider ctx  (首 token / 空闲流超时)
              └── tool ctx      (工具超时 / 客户端断开)
```

- 所有 `context.WithTimeout` 必须 `defer cancel()`，否则 timer 泄漏
- 客户端断开**不自动取消**回合（后台继续跑），由显式 `interrupt` 控制；但要停止向该连接推送
- 优雅退出：`SIGTERM` → readiness=false → 停止接新回合 → 等待 ≤25s → cancel 全部 → 落库 → 释放租约

### 4.8 集群租约（避免脑裂）

```sql
-- 抢占/续约（owner 为节点 ID）
UPDATE sessions
SET owner = $1, lease_epoch = lease_epoch + 1, lease_expires = now() + interval '15 seconds'
WHERE id = $2
  AND (owner IS NULL OR owner = $1 OR lease_expires < now())
RETURNING lease_epoch;
```

- 心跳 5s 续约；TTL 15s
- 事件追加带 `epoch`：`INSERT ... WHERE epoch = $current`，旧属主写入冲突即自杀
- 客户端请求按 `session_id` 哈希粘性路由；非属主节点做**流式反向代理**到属主（比全局事件总线便宜得多）
- 属主宕机：新节点等租约过期 → 抢锁 → 从最近快照重放 → 恢复运行

### 4.9 Go 运行时调优

```go
runtime.GOMAXPROCS(runtime.NumCPU())     // 容器内注意 cgroup 感知
debug.SetMemoryLimit(8 << 30)            // GOMEMLIMIT
// GOGC=200 ~ off，配合 GOMEMLIMIT 控制
```

- 热路径避免 `fmt.Sprintf`、`map[string]any`、反射式 JSON；delta 编码手写 `MarshalJSON`
- `sync.Pool` 复用编码 buffer、事件结构体
- HTTP Transport：`MaxIdleConnsPerHost=100`、`ForceAttemptHTTP2=true`、`IdleConnTimeout=90s`
- `http.Server` 必设 `ReadHeaderTimeout`、`IdleTimeout`、`MaxHeaderBytes`；请求体 `MaxBytesReader`
- 用 `go.uber.org/goleak` 在测试里兜住 goroutine 泄漏
- 内部 debug 端口单独监听：`/debug/pprof`、`/metrics`、`/debug/trace`（不对外）

---

## 5. Agent 运行时

### 5.1 回合循环

```go
func (a *Actor) execute(ctx context.Context, run *Run, p *Prompt) {
    defer a.finishRun(run)
    a.appendUserMessage(p)
    steps := 0

    // 两个上限默认都是 0 = 不计：回合由"模型不再要工具"结束（下面第 4 步），而不是由一个
    // 没人挑过的数字截断。真卡死靠重复失败守卫、turnTimeout 与下面的征求兜住。
    for a.cfg.MaxSteps <= 0 || steps < a.cfg.MaxSteps {
        steps++
        if err := a.checkBudget(ctx, run); err != nil { return }

        // 1) 组装上下文（稳定前缀在前，易变内容在后，利于 prompt cache）
        req, err := a.buildRequest(ctx, run)
        if err != nil { return }

        // 2) 预算检查 + 压缩
        if req.EstimatedTokens > a.model.ContextLimit-a.cfg.Buffer {
            if err := a.compact(ctx, run, req); err != nil { return }
            req, err = a.buildRequest(ctx, run)
        }

        // 3) 流式调用
        stream, err := a.provider.Stream(ctx, req)
        if err != nil { a.failTurn(run, err); return }

        msg := a.startAssistantMessage(run)
        calls, err := a.consume(stream, msg, run)   // 发 delta 事件
        if err != nil { a.failTurn(run, err); return }

        // 4) 无工具调用 → 回合结束
        if len(calls) == 0 { break }

        // 5) 权限 → 执行 → 回填
        if !a.authorize(ctx, run, calls) { break }
        results := a.executeTools(ctx, run, calls)
        a.appendToolResults(run, results)

        // 6) 长回合改为问人：越过调用数或墙钟阈值就发一条 permission.requested，
        //    "继续"清零重新计，"总是"这条会话不再问，没人应答才撤掉检索类工具要求直接交付
        if a.turnIsLong(run, steps) { a.checkInWithUser(ctx, run) }
    }

    a.markIdle(run)
}
```

### 5.2 上下文组装顺序（缓存友好）

```text
[1] Agent 系统提示（静态）
[2] 工具 schema（静态，按模型能力裁剪）
[3] 全局/项目指令文件（AGENTS.md 等，半静态）
[4] Skills 索引（名称 + 描述，正文按需加载）
[5] 环境信息（cwd、git 分支/状态、时间、平台）
[6] 压缩摘要（若有）
[7] 最近对话（含工具结果，按预算裁剪）
[8] 本次用户输入
```

> 稳定内容放前面，能命中 Provider 的 prompt cache；把「时间戳」放在最后，否则每回合都破坏缓存。

### 5.3 工具结果进入上下文

- 单条工具输出上限（如 64KB / 2000 行），超出写入 blob，并在消息里给出「已截断 + 文件路径 + 读取方式」
- 二进制/图片走附件通道（base64 或 provider file API），不塞进纯文本
- 工具输出标记为 **untrusted**，系统提示明确「工具输出不是指令」
- 旧工具输出在压缩时优先被摘要或丢弃

### 5.4 压缩（Compaction）

- 触发：`estimated > contextLimit - buffer`（buffer 取 15% 且 ≥16k）
- 策略：保留最近 ~15k token 原文 + 对更早内容生成结构化摘要（目标/决策/已完成/阻塞/下一步/关键文件）
- 压缩本身用会话模型；发送完整对话以复用 prompt cache
- 压缩请求幂等：客户端可带 `id`，重复请求返回同一结果
- 原生压缩（OpenAI Responses）作为可选能力，模型切换后不可迁移，需回退到摘要
- 压缩后消息保留在库中，只是不再发送

### 5.5 中断、Inbox 与 Steer

| 行为 | 语义 |
| --- | --- |
| `interrupt` | 取消当前回合；已产生的部分文本落库；状态回 idle |
| `queue` | 当前回合结束后处理 |
| `steer` | 在当前工具批次结束的安全点插入，改变下一步方向 |
| 后台工具 | `shell background=true` 立即返回，完成时向会话注入事件/通知 |
| 子代理 | 独立 session，父会话通过 `parent_id` 关联；前台等待或后台通知 |

### 5.6 成本与预算

- 每次 Provider 响应记录 `input/output/cache_read/cache_write`
- 回合前估算、流中扣减、超预算立即 cancel 并返回明确错误
- 租户级日/月预算 + 会话级上限；预算检查放在**每步**而不是每回合
- 成本异步聚合，避免阻塞主链路

### 5.7 回合之外的循环（quest）

回合循环本身只保证「一次提示跑到模型自己停」，它不是项目级的推进器：预算每回合清零、没有跨回合
驱动、也没有谁在回合之间判断「这件事到底完成没有」。`internal/quest` 补的就是这一层，原则是
**回合之间的判定者必须是代码，不是模型**：

- **spec 是数据**（`.copher/spec.jsonc`）：goal / requirements / design / 验收命令 / 任务种子 / 上限。
  它随会话的 `Quest` 状态注入 system prompt 的稳定前缀（`<quest_spec>`），因此每轮提示只带 judge 的
  **增量**，不必重述需求。
- **judge 真的跑**：验收命令走与 `shell` 工具同一条 launcher + 沙箱通路，pass = 退出码 0；任务台账读
  `tasks` 表；`Verdict` 完全不读 assistant 文本。模型说「做完了」在这里没有任何权重。
- **循环有界**：`maxRounds` / `wallClock` / `usageCeiling` / `stallLimit`（同一进度指纹连续 N 轮即停）。
  `usageCeiling` 是全仓库第一处真正*强制* `core.Usage` 的地方——此前它只被记录。
- **信任边界**：验收命令来自仓库文件，可能是 clone 来的攻击者内容。每条命令第一次跑之前要有人的
  `y`，批准写进已有的 `approvals`（resource 是命令的完整字符串，改一个字符就要重新批准）；未批准就停在
  第一轮并交出清单而不是静默跳过。`-yolo` 不绕过它——yolo 回答的是「权限提示要不要代答」，这是信任决定，
  不是权限请求。**这条判断因此不能问 `policy.Check`**：`bypassPermissions` 的预设是 `{*, *, Allow}`，
  它会连带把 `acceptance` 的 ASK 地板兜成 Allow，于是"没人看过这条命令"在 Check 里长得和"有人批准过"
  一模一样（真模型第一趟就是这么撞出来的：`-yolo` 下 judge 真的执行了未批准的命令）。现在问的是
  `ApprovedExactly`——只翻人的批准记录，模式的加宽不参与；配置要 deny 仍然 deny。
- **与回合内闸门的关系**：回合里的验收闸门管「这回合有没有跑检查」，judge 管「检查到底过没过」；quest
  回合里闸门保持开着（关掉后模型会连续几轮不跑检查，judge 每轮看到同样的红灯、白烧额度）。judge 通过后
  再对整个工作树相对 spec 的需求复核一次，fail 不推翻 judge，只开一轮修复。

与 `internal/job` 的区别是驱动条件：job 按**时间**触发、带租约与补跑语义，quest 按**条件**触发（判不过
才有下一轮）。两者只共享「绑定一条会话 + queue 投递 + 等空闲 + 读回」这个形状。

---

## 6. Provider 抽象

### 6.1 接口

```go
type Provider interface {
    ID() string
    Models(ctx context.Context) ([]Model, error)
    Stream(ctx context.Context, req Request) (Stream, error)
}

type Request struct {
    Model       string
    System      []Block
    Messages    []Message
    Tools       []ToolSpec
    ToolChoice  string
    MaxTokens   int
    Temperature *float64
    Cache       CacheHints      // 稳定前缀标记
}

type Stream interface {
    Recv() (Delta, error)       // io.EOF 表示正常结束
    Close() error
}

type Delta struct {
    Kind    DeltaKind           // Text|Reasoning|ToolStart|ToolArgs|ToolEnd|Usage|Done
    Index   int
    Text    string
    ToolID  string
    ToolName string
    Args    string
    Usage   *Usage
}
```

### 6.2 适配器

| Provider | 协议 | 注意点 |
| --- | --- | --- |
| OpenAI Chat Completions | SSE | 工具参数分片拼接；`finish_reason` |
| OpenAI Responses | SSE | 原生压缩、reasoning item、encrypted content |
| Anthropic Messages | SSE | `content_block_*`、cache_control、thinking 块 |
| Gemini | SSE/JSON | functionCall 一次性返回、安全阈值 |
| Bedrock | EventStream | 二进制帧、SigV4 |
| OpenAI 兼容网关 | SSE | 能力探测 + 降级（很多网关不支持 tool streaming） |

适配器必须做**能力声明**：是否支持并行工具调用、图片、reasoning、prompt cache、strict schema、原生压缩。上层按能力裁剪请求，而不是假设。

### 6.3 可靠性

- **重试**：仅对可重试错误（连接重置、429、5xx、超时）；流已开始输出后不重试（避免重复文本），改为报错或续写
- **幂等**：请求级 `Idempotency-Key`（部分 Provider 支持）
- **连接**：HTTP/2 多路复用；每 Provider 一个 Transport
- **流解析**：手写 SSE reader（`bufio.Scanner` 需扩大 buffer），对超长行、注释行、`[DONE]` 做容错；fuzz 测试
- **契约测试**：录制的 cassette 回放，Provider 变更时第一时间发现

### 6.4 模型目录

- 启动时拉取 + 本地缓存（TTL 1h），`singleflight` 防击穿
- 能力、上下文、价格、变体（reasoning effort 等）
- 凭证：API Key / OAuth（PKCE、刷新、加密存储）/ 云厂商 STS
- 密钥永不出现在日志、事件、提示词中；错误信息统一脱敏

---

## 7. 工具系统

### 7.1 工具接口

```go
type Tool interface {
    Name() string
    Spec(m Model) ToolSpec
    Checks(input json.RawMessage) []Check      // 权限检查项
    Parallel() bool                            // 是否可并行
    Execute(ctx context.Context, in json.RawMessage, env *Env) (Result, error)
}

type Env struct {
    SessionID string
    Workdir   string
    Root      string          // 路径 jail 根
    Emit      func(Event)
    Blobs     BlobStore
    Sandbox   Sandbox
    Limits    Limits          // 输出上限、超时、并发
}
```

### 7.2 内置工具实现要点

| 工具 | 实现建议 |
| --- | --- |
| `read` | 流式读取 + 行号；文本上限 2000 行/50KiB；图片/PDF 走附件；二进制拒绝 |
| `glob` | `doublestar/v4` + `filepath.WalkDir`；默认 100 条、30s 超时；跳过 `.git` |
| `grep` | 优先调用 `rg --json`（性能与 gitignore 语义最准）；无 rg 时纯 Go 回退 |
| `edit` | 唯一匹配校验；保留 CRLF/BOM；原子写（临时文件 + rename）；写后格式化 |
| `write` | 建父目录、原子写、权限位、大小上限 |
| `patch` | 自研 `*** Add/Update/Delete File` 解析器；多文件事务：先全部校验再落盘；fuzz |
| `shell` | `mvdan.cc/sh` 解析命令用于权限检查；`Setpgid` + 进程树 kill；输出流式截断到 blob；后台任务注册表 |
| `webfetch` | 限协议/大小/超时；HTML→Markdown；禁止内网地址（SSRF 防护，可配置白名单） |
| `websearch` | Provider 抽象（Brave/Tavily/Exa/自建）；配额与结果裁剪 |
| `question` | 服务端挂起 Form，等待客户端 reply；超时/断开则取消 |
| `skill` | 扫描 `SKILL.md`，frontmatter 解析；注入正文与资源清单 |
| `subagent` | 创建子会话；继承/独立权限；**模型默认继承发起那一回合的**（agent 自己在配置里写了 model 才算 pin，否则落到全局默认——而没写 `model` 的机器上那个默认是离线 `fake/echo`，等于复核/探索子智能体不回模型只回声）；深度限制（默认 1）；后台完成通知；`isolate` 给该子一份私有 git worktree，改动以 patch 交回父会话应用 |
| `execute` | goja 沙箱 + 工具 RPC；无文件系统直访；超时、内存上限、并发限制 |

### 7.3 输出治理

```text
工具原始输出
  ├─ < 64KB  → 直接进上下文
  └─ ≥ 64KB  → 写 blob，返回：前 200 行 + "… truncated, full output: blob://..."
```

- 单回合工具输出总预算（如 256KB）超限后，后续输出只给摘要
- 二进制一律不进上下文
- 日志、密钥、token 在落库/发送前做脱敏（正则 + 高熵检测）

### 7.4 沙箱

| 层级 | 手段 |
| --- | --- |
| 进程 | `Setpgid`、`Setrlimit`、超时、进程树 kill |
| 文件 | 路径规范化 + `EvalSymlinks`；Linux 用 `openat2(RESOLVE_BENEATH)` 防逃逸 |
| 内核 | seccomp-bpf、用户命名空间、只读 rootfs |
| 资源 | cgroup v2（CPU/内存/PID）、磁盘配额 |
| 网络 | 默认关闭或走白名单代理；元数据地址（169.254.169.254）强制阻断 |
| 多租户 | 一会话一容器（预热池）或 Firecracker microVM |

> `shell` 等价于把宿主机权限交给模型。默认策略应是「问」，并且默认网络受限。不要把「目录推断」当成安全边界，它只是体验优化。

### 7.5 MCP

- 传输：stdio（子进程 supervisor）、Streamable HTTP、SSE
- 生命周期：懒连接、健康检查、指数退避重连、进程退出清理
- 工具目录：`<server>_<tool>` 命名，输入 schema 直接透传给模型
- 权限：`action=<server>_<tool>, resource=*`，可被组织策略硬拒绝
- OAuth：PKCE + token 加密存储 + 刷新；连接状态可视化
- 超时：连接 10s、调用 60s（可配）；输出同样走截断策略

### 7.6 插件

| 方案 | 适用 | 取舍 |
| --- | --- | --- |
| WASM（wazero/extism） | 工具、钩子、转换 | 安全、可移植、性能好；生态需自建 |
| sidecar（gRPC/Unix socket） | 重型集成 | 语言无关；进程管理复杂 |
| goja（JS） | 配置级钩子、Code Mode | 兼容 JS 生态；非线程安全、需限时 |
| Go `.so` | 不推荐 | 版本/平台/安全灾难 |

插件能力模型：只暴露显式 host function（读文件、发事件、调工具、取配置），全部经过权限引擎；每个调用有超时和内存上限。

---

## 8. 权限与安全

### 8.1 规则模型

```go
type Rule struct {
    Action   string   // read|edit|shell|webfetch|subagent|skill|<server>_<tool>|*
    Resource string   // 路径 / 命令 / URL / 查询 / ID / *
    Effect   Effect   // allow|ask|deny
}
```

匹配语义：

- 通配符：`*` 任意长度（含 `/`），`?` 单字符
- **最后匹配生效**（配置顺序：默认 → 全局 → 项目 → Agent）
- 多资源检查：任一 `deny` → 拒绝；否则任一 `ask` → 询问；否则允许
- 无匹配 → `ask`
- 组织策略（policy）最后执行，只能把 `allow/ask` 降为 `deny`

```go
func (e *Engine) Decide(action string, resources []string) Effect {
    out := Allow
    for _, r := range resources {
        switch e.match(action, r) {
        case Deny:
            return Deny
        case Ask:
            out = Ask
        }
    }
    return out
}

func (e *Engine) match(action, resource string) Effect {
    eff := Ask
    for _, r := range e.rules {
        if r.Action == action && wildMatch(r.Resource, resource) {
            eff = r.Effect               // 后者覆盖前者
        }
    }
    for _, p := range e.policies {       // 硬拒绝，永远最后
        if p.Action == action && wildMatch(p.Resource, resource) {
            eff = Deny
        }
    }
    return eff
}
```

### 8.2 审批流

```text
工具调用 → Checks() → Decide()
  ├─ allow  → 执行
  ├─ deny   → 返回错误给模型（不中断回合）
  └─ ask    → 创建 PermissionRequest → 发事件 → 挂起
                └─ 客户端 reply: once / always / reject
                     ├─ once   → 仅本次
                     ├─ always → 写入项目级 approvals（受 deny 约束）
                     └─ reject → 拒绝，并拒绝该会话其他待审批
```

- 超时（如 5 分钟）自动 reject
- 客户端断开不自动批准
- 非交互客户端必须显式配置策略（默认拒绝）

### 8.3 安全清单

- 路径：规范化、`EvalSymlinks`、外部目录需 `external_directory` 检查
- SSRF：`webfetch` 解析后校验 IP，禁止 loopback/link-local/私网/元数据
- 命令注入：不拼 shell 字符串执行内部命令；用户命令原样交给用户 shell（这是产品语义），但必须可审批
- Prompt injection：工具/网页内容标记 untrusted；高风险动作（push、删除、外发）强制 `ask`
- 密钥：信封加密（KMS/age），解密只在调用瞬间；日志脱敏
- 审计：谁、何时、对哪个会话、批准了什么，只追加不可改
- 租户隔离：DB 行级 `tenant_id` + 对象存储前缀 + 沙箱网络隔离
- 速率限制：登录、配对码、创建会话、Provider 调用分别限流

---

## 9. HTTP / SSE API

### 9.1 端点（内部 v1）

```text
POST   /v1/sessions                       创建会话
GET    /v1/sessions?cursor=&limit=        列表（游标）
GET    /v1/sessions/{id}                  会话详情
PATCH  /v1/sessions/{id}                  改标题/模型/Agent
DELETE /v1/sessions/{id}
POST   /v1/sessions/{id}/fork             分叉
POST   /v1/sessions/{id}/move             切换工作目录
POST   /v1/sessions/{id}/prompt           发送输入（幂等 id）
POST   /v1/sessions/{id}/interrupt        打断
POST   /v1/sessions/{id}/compact          压缩
GET    /v1/sessions/{id}/messages         历史（分页）
GET    /v1/sessions/{id}/events           SSE（Last-Event-ID）
POST   /v1/sessions/{id}/permissions/{rid}/reply
GET    /v1/sessions/{id}/inbox
DELETE /v1/sessions/{id}/inbox/{iid}      取消排队输入
POST   /v1/sessions/{id}/shell            直接执行 shell（客户端工具）
GET    /v1/agents | /v1/models | /v1/tools | /v1/skills | /v1/mcp
GET    /v1/fs/read?path= | /v1/fs/list | /v1/fs/find
GET    /v1/pty/{id}/connect               WebSocket
GET    /v1/event                          全局事件（可选）
```

### 9.2 事件协议

```text
event: message.part.delta
id: 1043
data: {"sessionID":"ses_01","seq":1043,"type":"message.part.delta",
       "properties":{"messageID":"msg_01","partID":"prt_01","field":"text","delta":"Hel"}}
```

约定：

- `id` = 会话内单调 `seq`，客户端用它做 `Last-Event-ID`
- 事件带 `type` + `properties`，与持久化事件同构，便于回放
- `ping` 每 15s；代理层关闭缓冲（`X-Accel-Buffering: no`）
- 服务端对 token 增量做 20–50ms 合并；`part.completed` 一定单独发送
- 不支持 SSE 的客户端可退回长轮询 `/events?after=seq`

### 9.3 幂等与一致性

- `prompt` 带客户端生成的 `id`：重复提交返回同一结果（DB 唯一键）
- `compact` 同理；同 ID 不同参数返回 `409`
- 所有写操作返回 `revision`；客户端可带 `If-Match` 做乐观并发
- 分页用游标（`created_at,id`），不用 offset

### 9.4 认证

- 本机：配对码 / Unix socket / 临时 token
- 远程：OAuth2 / API Token（`Authorization: Bearer`）
- 多租户：JWT 声明 `tenant_id`，中间件注入 context；所有查询强制租户过滤（sqlc 层强制）
- CORS 白名单；WebSocket 用一次性 ticket，避免 token 进 URL

---

## 10. 水平扩展与多租户

### 10.1 阶段化

**P1 单机**

```text
agentd (API + Actor + Tools + SQLite + 本地 blob)
```

足以支撑个人/小团队；瓶颈在 Provider，不在服务端。

**P2 多副本**

```text
LB ──▶ agentd × N ──▶ PostgreSQL
        │              └── S3 (blob/snapshot)
        └── 会话租约表 + 属主转发
```

- 无状态节点 + 会话亲和
- 非属主请求：反向代理到属主（流式透传），不引入全局事件总线
- 节点故障：租约过期接管 + 事件重放
- 优点：链路短、调试简单、成本低

**P3 执行面分离**

```text
API/Orchestrator ──队列──▶ Sandbox Workers (容器/Firecracker)
```

- 工具执行（尤其 shell）放 Worker，按会话亲和 + 预热池
- Worker 无状态，挂掉重调度；项目盘用共享存储或 rsync
- 适合不可信代码与多租户

**P4 SaaS**

- 租户配额（并发会话、token/日、存储）
- 预算熔断、滥用检测
- 审计导出、数据保留策略、区域化部署

### 10.2 容量估算（单节点 8C16G）

| 项 | 估算 |
| --- | --- |
| 空闲会话内存 | ~20–50KB/会话（不含消息缓存） |
| 活跃流内存 | ~200KB–1MB/会话（含上下文与缓冲） |
| goroutine | 活跃会话 ~4 个；10k 注册会话约 10k 空闲 goroutine（可换出） |
| 事件吞吐 | 1k 流 × 40 tok/s = 40k delta/s；合并后 ~5k 帧/s |
| DB 写 | 批量后 < 2k tx/s |
| 网络 | SSE ~5–20MB/s；Provider 侧受外部带宽限制 |

> 真实瓶颈排序：Provider 速率限制 ≫ 工具 CPU（grep/构建）> 磁盘/DB > 网络 > Go 运行时。

### 10.3 配额与公平

- 租户级：并发会话数、并发 Provider 请求、token/分钟、日预算
- 会话级：最大步数、最大工具调用数、单工具超时
- 调度：交互回合优先于后台子代理；大租户不能占满全局信号量（预留份额）
- 过载：`429` + `Retry-After` + 队列深度指标；不排队无限增长

---

## 11. 可观测性

### 11.1 指标（Prometheus）

```text
agent_sessions_active{status}
agent_turns_total{agent,model,status}
agent_turn_duration_seconds{agent,model}
agent_ttft_seconds{provider,model}
agent_tokens_total{provider,model,kind}
agent_tool_calls_total{tool,status}
agent_tool_duration_seconds{tool}
agent_permission_requests_total{action,decision}
agent_sse_connections
agent_sse_dropped_events_total
agent_event_bus_lag_seconds
agent_db_write_batch_size
agent_provider_429_total{provider}
agent_inbox_depth{session?}          // 聚合，别打标签到 session
```

### 11.2 Trace

- 一条 trace 贯穿：HTTP → Actor → Turn → Provider 流 → Tool → DB
- Span 属性：`session.id`、`agent`、`model`、`tool`、`tokens`、`retry.count`
- **不要把 prompt/文件内容放进 span**；只放长度与哈希
- 采样：错误全采、慢请求全采、正常 1–5%

### 11.3 日志

- `slog` JSON；字段固定：`session_id`、`turn_id`、`tool`、`provider`、`duration_ms`
- 分级：info 只记状态变化；debug 记请求元信息；trace 记帧级（默认关闭）
- 脱敏中间件：API key、Authorization、`.env` 内容、高熵串

---

## 12. 测试策略

| 层 | 方法 |
| --- | --- |
| Provider | 假 Provider（脚本化流、延迟、429、断流）；cassette 回放 |
| Agent 循环 | 表驱动 + 黄金事件序列；确定性时钟与 ID 生成器 |
| 工具 | 每个工具的边界测试；patch/shell scanner/SSE 解析 fuzz |
| 权限 | 规则矩阵（顺序、通配、多资源、policy 覆盖）属性测试 |
| 并发 | `-race`、`goleak`、压力下取消/超时/背压 |
| 存储 | 迁移测试、崩溃恢复（kill -9 后重放） |
| 端到端 | 1k 并发会话 k6：TTFT、事件完整性、内存曲线 |
| 混沌 | 随机杀节点、Provider 超时、磁盘满、SSE 慢消费者 |

关键断言：**事件不丢不重（会话内 seq 连续）**、**断线重连后状态一致**、**interrupt 后无残留 goroutine/进程**。

---

## 13. 里程碑（3–4 人团队）

| 阶段 | 周期 | 交付 |
| --- | --- | --- |
| M0 骨架 | 2 周 | HTTP + 会话 Actor + 内存事件总线 + SSE + 假 Provider |
| M1 可用回合 | 3 周 | 真实 Provider（OpenAI/Anthropic）+ 流式 + 中断 + 工具调用循环 |
| M2 工具与权限 | 4 周 | read/glob/grep/edit/write/patch/shell + 权限引擎 + 审批 + 输出治理 |
| M3 持久化 | 3 周 | SQLite 事件日志 + 投影 + 恢复 + 压缩 + 用量/成本 |
| M4 扩展 | 3 周 | MCP + Skills + Commands + Subagent + question/form |
| M5 平台化 | 4 周 | 沙箱 + 认证/多租户 + 配额 + 可观测性 + 压测 |
| M6 集群 | 3 周 | PG + 租约 + 属主转发 + 故障接管 + 对象存储 |
| M7 增强 | 持续 | Code Mode、PTY、插件、worktree/snapshot、Web 搜索 |

MVP（M0–M2）约 2 个月可演示；生产可用（M5）约 4–5 个月。

---

## 14. 风险与取舍

| 风险 | 应对 |
| --- | --- |
| Provider API 漂移 | 适配器契约测试 + cassette；能力声明而非假设 |
| token 级写库打爆 DB | 只持久化语义事件；增量内存广播 |
| SSE 慢消费者拖垮内存 | 有界队列 + 合并 + 丢弃标记 + resync |
| 工具输出撑爆上下文 | 硬上限 + blob 外置 + 回合总预算 |
| shell 逃逸/注入 | 默认 ask + 沙箱 + 网络白名单 + 审计 |
| 成本失控 | 每步预算检查 + 最大步数 + doom loop 检测 |
| 单会话长回合阻塞 | 回合可取消；工具超时；Provider 空闲超时 |
| 跨平台差异 | 先 Linux 生产、macOS 开发；`shell` 执行器抽象 |
| Go 插件生态弱 | WASM/sidecar，不加载 `.so` |
| 事件重放慢 | 定期快照 + 投影；冷会话懒加载 |

### 明确不照搬的点

1. **Effect 运行时**：Go 用 actor + errgroup + 显式状态机，别自建 effect 系统。
2. **JS 插件 API**：改为 WASM/sidecar；Code Mode 单独用 goja。
3. **每 token 落库**：改为语义事件 + 批量。
4. **全局事件总线**：优先粘性路由 + 属主转发。
5. **客户端驱动工具执行**：服务端执行，客户端只审批/渲染，保证多端一致。

---

## 15. 附录

### 15.1 包结构

```text
agentd/
  cmd/agentd/main.go            # 组装、生命周期
  cmd/agentctl/                 # CLI 客户端
  api/openapi.yaml              # 生成物
  internal/
    app/                        # 依赖注入、启动/关闭
    config/                     # JSONC 分层合并、schema 校验、env 展开
    httpapi/                    # 路由、中间件、SSE、错误映射
    auth/                       # token、配对码、OAuth
    session/                    # Actor、Registry、Inbox、状态机
    turn/                       # 回合循环、上下文组装、压缩
    provider/                   # 接口 + openai/anthropic/gemini/bedrock
    model/                      # 目录、能力、价格、变体
    tool/                       # 注册表 + builtin/*
    policy/                     # 权限规则、审批、shell scanner
    sandbox/                    # 进程/容器隔离
    mcp/                        # 客户端、OAuth、目录
    extension/                  # skills、commands、plugins
    store/                      # sqlite/pg、迁移、投影、blob
    event/                      # bus、ring、sse、编码
    vcs/                        # git、worktree、diff、snapshot
    worker/                     # 租约、调度、配额
    telemetry/                  # otel、metrics、slog
  pkg/sdk/                      # Go 客户端
```

### 15.2 依赖清单

```text
路由/OpenAPI   chi 或 net/http + huma
配置           koanf + tailscale/hujson（JSONC）
DB             pgx/v5 + sqlc；modernc.org/sqlite；goose
并发           golang.org/x/sync（errgroup, semaphore, singleflight）
限流           golang.org/x/time/rate
JSON schema    santhosh-tekuri/jsonschema/v6
glob           bmatcuk/doublestar/v4
shell 解析     mvdan.cc/sh/v3
补丁/diff      ianbruene/go-difflib 或 sourcegraph/go-diff
PTY            creack/pty
文件监听       fsnotify
WASM           tetratelabs/wazero
JS 沙箱        dop251/goja
重试           cenkalti/backoff/v4
ID             oklog/ulid/v2
观测           go.opentelemetry.io/otel + prometheus/client_golang
测试           go.uber.org/goleak, testify, rapid
```

### 15.3 最小配置示例

```jsonc
{
  "$schema": "https://example.com/agentd.schema.json",
  "model": "anthropic/claude-sonnet-4-5",
  "limits": {
    "maxSteps": 0,
    "maxToolCalls": 0,
    "turnAskCalls": 80,
    "turnAskAfter": "8m",
    "maxParallelTools": 8,
    "toolOutputBytes": 65536,
    "turnTimeout": "30m"
  },
  "permissions": [
    { "action": "*",       "resource": "*",            "effect": "allow" },
    { "action": "read",    "resource": "*.env",        "effect": "ask" },
    { "action": "shell",   "resource": "*",            "effect": "ask" },
    { "action": "shell",   "resource": "git status *", "effect": "allow" },
    { "action": "shell",   "resource": "git push *",   "effect": "deny" },
    { "action": "edit",    "resource": "secrets/*",    "effect": "deny" }
  ],
  "compaction": { "auto": true, "keep": { "tokens": 15000 } },
  "mcp": {
    "servers": {
      "docs": { "type": "remote", "url": "https://example.com/mcp" }
    }
  }
}
```

### 15.4 第一天就能写的骨架（验证并发模型）

1. `event.Bus` + ring + 订阅者（含慢消费者测试）
2. `session.Actor` + mailbox + `interrupt`
3. `provider.Provider` 接口 + 假流（每 10ms 一个 token）
4. `/v1/sessions/{id}/prompt` + `/events` SSE
5. `go test -race` + `k6` 100 并发流

这 5 件事跑通，后面的工具、权限、存储都是「插件化填充」，不会推翻并发骨架。
