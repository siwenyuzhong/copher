# copher 代码优化评估（2026-12-17）

## 范围与方法

- 规模：`internal/` 非测试 Go 代码约 73.5k 行，`cmd/copher` 约 16.8k 行，测试代码约 72k 行；web 为 Next.js 静态导出（嵌入二进制约 3.9 MB）。
- 抽样通读热点路径：agent 主循环（`internal/agent/engine.go`、`engine_turn.go`、`tools.go`、`context.go`、`steer_force.go`）、会话 Actor（`internal/session/actor.go`）、SQLite 层（`internal/store/sqlite.go`）、HTTP API（`internal/httpapi/handlers.go`、`sse.go`）、provider 层（`internal/provider/provider.go`）。
- 结论来自代码阅读与构建/静态检查，未做 pprof 采样；每条给出了建议的验证方式。

## 基线

| 检查 | 结果 |
|---|---|
| `go build ./...` | 通过 |
| `go vet ./...` | 通过（无输出） |
| `go test ./internal/agent -count=1` | 通过（26.5s） |
| `go test ./internal/agent -run TestWatchdogGoroutinesDoNotAccumulatePerStep` | 通过（实测推翻第 1 条） |
| benchmark: windowTokens / convertMessages / EstimateTokens | 已采样，见"实测验证"章节 |
| benchmark: Actor.MessagesClone | 已采样，见"实测验证"章节 |
| `go test ./internal/session ./internal/store ./internal/provider -count=1` | 通过（18.0s / 2.3s / 1.3s） |
| `go test ./...` | 发起后 12+ 分钟仍未结束（e2e 用例多），已中止；改为分包验证 |
| `next build` | 未运行 |

## 结论速览

| 优先级 | 位置 | 问题 | 预期收益 |
|---|---|---|---|
| ~~P1~~ 已推翻 | `internal/agent/engine.go:689` | ~~每步 watchdog 堆积~~ —— 实测每步恒为 1，无堆积（见实测验证章节） | 无需修改 |
| P1 | `internal/session/actor.go:397` + `engine.go` 多处 | 每步 5+ 次全量消息深拷贝（O(整段 transcript)） | 长会话每步 CPU/GC 下降 |
| P1 | `internal/agent/context.go:420`、`internal/provider/provider.go:594` | 每步重复 `convertMessages` + 逐 rune token 估算 | 同上，CPU 热点 |
| P1 | `internal/httpapi/handlers.go:560` | 分页请求也整段深拷贝后再切片 | 首屏打开长会话变快 |
| P2 | `internal/session/actor.go:1659` | flushPersist 对每个 dirty id 线性扫描全部消息 | 写入路径小优化 |
| P2 | `internal/provider/provider.go:542` | 重试等待用 `time.After`，计时器无法提前回收 | 小 |
| P2 | `cmd/copher/tui_full.go` | 单文件 10.5k 行 | 可维护性（纯重构） |

## 详细发现

### 1. ~~P1~~ 已推翻 — 循环内 defer 拖住每步的 watchdog（engine.go:689）

```go
askCtx, stopForce := e.steerForceWatch(ctx, h)
defer stopForce()
```

- **静态推断**：`steerForceWatch` 在 `limits.steerForceAfter > 0` 时启动一个 goroutine（`steer_force.go:38`），停在 `select { <-done, <-wake, <-fn }`，`done` 是 `askCtx.Done()`，只有 `stopForce()` 触发。defer 在循环体内，看似直到 `Run` 返回才执行，于是推断每步挂一个、整轮累积 N 个。
- **实测结论：该推断错误，不存在堆积。** 关键在 `engine.go:770`：`e.consume()` 一返回就**无条件** `stopForce()`，defer 只是异常路径兜底。实测每步入口存活 watchdog 恒为 1（`[1 1 1 1 1]`），turn 结束后归 0。
- 无需任何修改。这条被保留为"静态热度判断可能出错"的例子，实测才是依据（详见文末"实测验证"章节）。

### 2. P1 — 每步 5+ 次全量消息深拷贝

`Actor.Messages()`（`session/actor.go:397`）对每条消息做 `Clone()`，是 O(整段 transcript 字节) 的拷贝和分配。主循环里每一步至少调用：

- `engine.go:690`（构造请求）
- `engine.go:360`（`refreshSystem` 的锚点检查）
- `engine.go:1988`（`compactNow` 的 `msgs := h.Messages()`）
- `engine.go:1975`、`engine.go:1979`（`overWindow` 里两次）

另有 `engine.go:310/314/358/362/397/756` 等。长会话（大文件工具输出累积）下，这是每步最主要的重复分配来源。

- 建议 A（引擎侧，改动最小）：循环顶部取一次 `msgs`，把 `compactNow`/`overWindow`/`refreshSystem` 改成接收该切片，不再各自 `h.Messages()`；`len` 守卫改用廉价的计数接口（新增 `Host.MessageCount()`），别为了 `len==X` 判断克隆整段。
- 建议 B（Host 侧）：Actor 维护按 append/update/delete 递增的 generation，`Messages()` 返回带 generation 的不可变快照，调用方做不到只读就升级为拷贝。这能一次性覆盖所有调用点。
- 验证：给 `Run` 的 mock host 加 benchmark（对比优化前后 allocs/op），或用已有 `tui_perf_bench_test.go` 类似方式。

### 3. P1 — 每步重复重算窗口占用（CPU + 分配热点）

- `windowTokens`（`context.go:420`）对整段 transcript 跑 `convertMessages` + 逐条 token 估算；`compactNow` 每步调用一次（经 `overWindow`），与 `buildRequest` 的转换重复。
- `EstimateTokens`（`provider.go:594`）对全文逐 rune 扫描（CJK 判断），每次都是完整 O(bytes) 遍历。
- 建议：在消息更新时按消息缓存 token 估算（`map[messageID]int`，UpdateMessage 只失效被更新的那条），`windowTokens` 变成对缓存求和；`compactNow` 的判据用增量结果，避免每步全文扫描。
- 验证：benchmark 对比 `windowTokens` 在 1k 条消息/10MB transcript 下的耗时。

### 4. P1 — `/messages` 带 limit 仍整段拷贝（handlers.go:560）

```go
all := a.Messages()          // 深拷贝整段
...
"messages": all[start:end],  // 只取尾部 limit 条
```

web 首屏使用 `/messages?limit=N`（`web/src/store/useStore.ts:1218`），但服务端仍先克隆全部消息再丢弃。打开长会话时这一步能明显感觉到。

- 建议：新增 `Actor.MessagesRange(from, to int)`（锁内只克隆窗口）或 `MessagesTail(limit int, beforeID string)`；handler 直接使用，保留无 limit 的全量路径兼容旧客户端。

### 5. P2 — flushPersist 线性扫描（actor.go:1659）

每个 dirty id 都要 `for _, existing := range a.messages` 线性查找并在循环内反复加锁，最坏 O(dirty × n)。Actor 已经维护 `msgHashes`，再维护一个 `map[string]*core.Message` 索引即可 O(1)，并在 Append/Update/Delete 同步维护。

### 6. P2 — provider 重试等待（provider.go:542）

`case <-time.After(delay)` 在每次重试都新建计时器；`ctx.Done()` 提前返回时计时器要等满 delay 才被 GC。改成 `time.NewTimer` + 显式 `Stop()` 即可。同时 `Registry.Stream` 里 `sem <- struct{}{}` 的获取发生在 rate limiter 之后（`provider.go:512-522`），注释已说明是有意为之（排队不占并发槽），现状正确。

### 7. P2 — 可维护性

- `cmd/copher/tui_full.go` 10.5k 行，`tui_tabs.go` 977 行：建议按职责拆（转录渲染 / 输入区 / 面板 / palette / pager / 空闲 watcher），纯移动，不改逻辑。
- `internal/config/config.go` 3.1k 行：可拆「加载/默认值/校验/迁移/remote 视图」几个文件。

## 已经做得好的（避免误报）

- SQLite：WAL + `busy_timeout` + `synchronous=NORMAL` + `_txlock=immediate` + 合理的索引（`store/sqlite.go:34-47, 71-159`）。
- SSE：快照合流（`snapshotHold`）、ephemeral 事件不重放、`Last-Event-ID` 重连语义（`httpapi/sse.go`）。
- `UpdateMessage` 内容哈希去重 + 持久化节流窗口（`session/actor.go:1563-1620`），避免了此前"每个 delta 落一行事件"的问题。
- 工具并行执行已用 `errgroup`（`agent/tools.go:730, 794`），不需要改。
- 测试覆盖扎实（~72k 行测试）。

## 实测验证（2026-12-17 补充）

原结论由静态代码阅读得出，未采样。为验证第 1 条，新增集成测试
`internal/agent/watchdog_leak_e2e_test.go`：用真实 `Engine.Run` + 门闸 provider
跑一个多步回合，在第 5 步阻塞时用 `runtime.Stack(true)` 抓取
`copher/internal/agent.steerForce.func1` 栈帧计数。

命令与结果：

```
go test ./internal/agent -run TestWatchdogGoroutinesDoNotAccumulatePerStep -count=1 -v
watchdogs per step entry: [1 1 1 1 1]; while blocked=1; after turn=0
PASS
```

**结论：第 1 条是误报，不存在 goroutine 堆积。** 每步入口、阻塞瞬间存活
watchdog 恒为 1，回合结束归 0。根因是 `engine.go:770` 在 `e.consume()` 返回后
无条件 `stopForce()`，循环内的 `defer` 只是异常路径的兜底——静态阅读时漏看了
这一行。测试已反过来固化"不堆积"的正确行为。

这一验证说明：热度判断基于代码结构时必须通读完整控制流，循环内 defer 不等于
延迟到函数返回；异常路径与正常路径要分开看。

### 第 2/3/4 条 benchmark 实测（Apple M2，Go 1.24）

新增 `internal/agent/hotpath_bench_test.go` 与 `internal/session/hotpath_bench_test.go`，
用合成的编码会话 transcript（每条工具输出约 2KB、中英混排）跑真实代码路径：

```
BenchmarkWindowTokens/msgs=20         31044 ns/op   10597 B/op    47 allocs/op
BenchmarkWindowTokens/msgs=200       217752 ns/op   94475 B/op   410 allocs/op
BenchmarkWindowTokens/msgs=1000      874697 ns/op  813244 B/op  2014 allocs/op
BenchmarkConvertMessages/msgs=20       2481 ns/op   10356 B/op    46 allocs/op
BenchmarkConvertMessages/msgs=200     25248 ns/op   91788 B/op   409 allocs/op
BenchmarkConvertMessages/msgs=1000   161138 ns/op  800952 B/op  2013 allocs/op
BenchmarkEstimateTokens/2KB-mixed      1071 ns/op       0 B/op     0 allocs/op
BenchmarkActorMessagesClone/msgs=20    5022 ns/op    9680 B/op    81 allocs/op
BenchmarkActorMessagesClone/msgs=200  56380 ns/op   96996 B/op   801 allocs/op
BenchmarkActorMessagesClone/msgs=1000 196029 ns/op  484207 B/op 4001 allocs/op
```

**结论：**
- 第 2 条（`Actor.Messages()` 深拷贝）**确认**：1000 条消息时 ~196µs、484KB、
  4001 次分配/次。主循环每步多次调用，长会话下确实是分配热点。
- 第 3 条（`windowTokens` 重复估算）**确认**：1000 条时 ~875µs、813KB/次，
  其中 `convertMessages` 占 ~161µs/801KB，其余是逐条 token 估算。
  `EstimateTokens` 本身零分配但逐 rune 扫描，2KB 文本 ~1µs。
- 第 4 条（`/messages?limit=N` 全量拷贝）**确认，且与第 2 条同源**：`Messages()`
  全量克隆后 handler 才切片；`MessagesRange` 可直接复用第 2 条的优化。
- 第 5 条（flushPersist 线性扫描）：机制存在，但 `persistDirty` 通常只有当前
  流式的一条消息，n 是 transcript 长度，单次 O(n) 扫描；属于微优化，未单独 benchmark。
- 第 6 条（`time.After`）：只在 provider 重试的冷路径，影响可忽略，不建议为此改动。

benchmark 命令：
```
go test ./internal/agent -run '^$' -bench 'BenchmarkWindowTokens|BenchmarkConvertMessages|BenchmarkEstimateTokens' -benchtime=200x -count=1
go test ./internal/session -run '^$' -bench BenchmarkActorMessagesClone -benchtime=200x -count=1
```

## 已实施的优化（2026-12-17）

在实测确认后做了两处低风险改动，均有测试与 benchmark 佐证：

1. **`/messages` 分页只克隆窗口**（第 4 条 / 兼第 2 条）：
   - `internal/session/actor.go` 新增 `MessagesPage(limit, before)`，锁内只克隆返回的
     N 条，`/messages?limit=N` 不再先深拷贝整段 transcript。
   - `internal/httpapi/handlers.go` 的 `messages` handler 改用该方法（无 limit 的旧路径
     保持不变，仍返回全量）。
   - benchmark 对比（1000 条消息 / limit=50）：
     `Actor.Messages()` 484222 B/4001 allocs/158µs → `MessagesPage()` 24217 B/201 allocs/6.8µs，
     **分配数 -95%，耗时 -96%**。20/200/1000 三档均验证。
2. **主循环减少重复全量克隆**（第 2 条的一部分）：
   - `internal/agent/engine.go` 的 `overWindow` 改为接收已取好的 `msgs`，`compactNow`
     传入自己那一份，省掉一次 `compactNow` 内原本额外的 2 次 `h.Messages()` 全量克隆。

**决定不做的**：跨调用的 token 按消息缓存（第 3 条的完整方案）。原因：`h.Messages()`
每次返回全新的 `Clone()`，以消息指针/ID 为键的持久缓存必然每次失效；要正确实现需把
Actor 改成 generation + 不可变快照协议，牵涉 `core.Host` 接口与所有消息读写路径，
风险与改动面远超这份报告的范围。保留"计算前复用已取 msgs"这一段收益即可。
第 5/6 条收益微小，不做。

### 验证

- `go build ./...`、`go vet ./...` 通过。
- `go test ./internal/agent ./internal/session ./internal/httpapi -count=1` 全绿。
- benchmark 见上。

## 后续建议顺序（剩余）

1. ~~第 1 条~~ —— 已实测证伪，无需改动。
2. ~~第 2/4 条~~ —— 已实施（分页窗口克隆 + 主循环复用 msgs）。
3. 第 3 条完整方案（generation 快照 + 按消息 token 缓存）—— 改动面大，需单独排期。
4. 第 5 条（消息索引 map）、第 7 条（大文件拆分）—— 可选，纯优化/重构。
5. 第 6 条 —— 不建议动。
