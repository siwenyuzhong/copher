# 四个 Agent Harness 工程对比：copher / opencode / pi / codex

> 基于 2026-11-15 对四个仓库源码的实读整理。结论尽量落到 `文件:行`。
> 外部仓库为当次浅抓取：opencode 取自 `anomalyco/opencode` dev 分支（tarball 超时后按 git tree 精确下载 `packages/ai/src`、`packages/core/src` 等 harness 源码），pi 取自 `earendil-works/pi` main，codex 取自 `openai/codex` main（`codex-rs`）。
> **口径说明**：opencode 只下载了部分测试文件，其"测试占比"数字不可与其余三家直接比较；下文凡涉及规模处会标注采样范围。

---

## 0. 一句话定位

| 项目 | 语言/形态 | 一句话 |
|---|---|---|
| **copher** | Go 单二进制 | 把"治理"焊进引擎的一体化 harness：一个回合一个 `Engine.Run` 步循环，权限、压缩、护栏、验证、复核全在循环内闭环 |
| **opencode** | TypeScript/Bun 超大 monorepo | 把 agent loop 做成纯函数 + Effect 事件流的**可嵌入引擎**，会话/权限/插件在 `core` 层，多前端共享 |
| **pi** | TypeScript 轻量 monorepo | "minimal, extensible harness"：只给骨架，压缩/权限/上下文/甚至 LLM 流都是**调用方注入的回调** |
| **codex** | Rust 巨型 workspace | 协议驱动 + OS 级沙箱 + 深度绑定 OpenAI Responses API 的工业级 agent 运行时 |

四者其实处在两条轴的不同位置：**治理内建程度**（pi → opencode → copher → codex）与**引擎可嵌入程度**（opencode/pi 高，copher/codex 低）。

---

## 1. 主循环（agent loop）：四种范式

### copher —— 命令式巨型回合循环
`internal/agent/engine.go:179` `Engine.Run` 是一个约 800 行的单回合步循环，`internal/agent/engine.go:498` `turn:` 标签的 `for` 是主体。每步：`compactNow → injectSteers → buildRequest → providers.Stream → consume → runTools`（`engine.go:517-535`）。
护栏不是抛错而是 `conclude(reason)` 阶梯（`docs/agent-architecture.md:143-150`，`engine.go:508-515`）：`wrap=1` 只留写入工具并注入"立刻交付"，`wrap=2` 工具清零逼出回答；`room(n)` 统一裁决"还剩步数吗"。无工具调用时还有一整条收尾判定链：截断续写/空回复重问/steer/计划审批/验证门/复核子会话。
**特点**：所有"让回合别死、别空转、别撒谎"的策略集中在一处，可读性代价是 `engine.go` 1857 行、`tools.go` 1205 行。

### opencode —— 纯函数 + Effect Stream 事件流
`packages/ai/src/loop.ts` 只有 214 行，且全是纯函数：`pendingCalls`（`loop.ts:25`，判定本步待执行调用）、`stepMessages`（`:46`，工具结果组装成下一步消息）、`nextRequest`（`:70`，推进）、`addUsage`（`:86`，累加 usage）。
真正的驱动是 `collect`（`loop.ts:134`）用 `Stream.runForEach` 折叠 `step-start/step-finish/tool-result/finish` 事件（`:163-187`），`ResponseFold` 累积每步。工具执行在 `packages/ai/src/tool-runtime.ts:23` `dispatch`，注释明确 `without owning provider IO or continuation`；`runTools`（`:51`）用 `{ concurrency: "unbounded" }` 无界并发。
**特点**：loop 可被当成"事件流折叠器"独立测试；声明式、可组合，但要求读者懂 Effect，`loop.ts` 只是拼图之一（驱散在 `generation.ts`/`ai-client.ts`/`session/execution/`）。

### pi —— 双层 while + 全注入回调
`packages/agent/src/agent-loop.ts:188` 外层 `while(true)`（follow-up 队列）套 `:192` 内层 while（工具调用 + steering）。事件靠裸 `emit({type:"turn_start"})`（`:216`）抛出。
`packages/agent/src/agent.ts:114-139` 的 `AgentOptions` 把 `convertToLlm / transformContext / streamFn / beforeToolCall / afterToolCall / prepareRequest / prepareNextTurn / steeringMode / followUpMode` 全部做成可注入回调——core 只跑骨架。
`beforeToolCall`（`agent.ts:124`）就是"没有内建权限系统"但留出的拦截点。
**特点**：952 行一个文件装下整个 loop，最易读、最易改造；所有策略（压缩、权限、护栏）默认都没有。

### codex —— 任务/事件驱动，协议优先
`codex-rs/core/src/tasks/regular.rs:137` `RegularTask::run_turns` 是外层循环（`:151`），内部 `:153` 调 `run_turn` 完成"一次模型请求 + 工具批处理"，循环续跑由 `sess.input_queue.has_pending_input(...)`（`:167`）与 `work_budget` 决定，取消用 `CancellationToken`（`:143,:159`）。
会话是 `Submission`/`Event` 队列模型（`codex_thread.rs:692` `Submission`），审批与沙箱模式定义在 **protocol 层**（`codex-rs/protocol/src/protocol.rs:1191` `AskForApproval`、`config_types.rs:104` `SandboxMode`），供 app-server/TUI 等多前端共享。
**特点**：运行时与前端彻底解耦（app-server 是独立协议层），适合多客户端；代价是概念多、链路长。

---

## 2. 上下文 / 压缩：工程量光谱（pi → copher → opencode → codex）

| 项目 | 做法 | 证据 |
|---|---|---|
| **pi** | **不做**，只留 `transformContext` 钩子；注释里才示范 `estimateTokens→pruneOldMessages` | `agent.ts:118`、`types.ts:228-244`、`agent-loop.ts:399` |
| **copher** | 自研全套：`compactNow/compact`、`trimOldToolOutputs`、`fitProviderMessages`、`windowTokens`、`splitIndex/buildTranscript`、`taskAnchors`；`recoverStream` 把 429（等）与 oversize（折+重装配）分开处理，预算按"连续被拒段"清零 | `context.go` 全表、`engine.go:1021/1259/1611`、`docs/agent-architecture.md:132-137` |
| **opencode** | `session/compaction.ts`、`session/context.ts`、`session/history.ts` 提供压缩边界与摘要持久化，另有 provider 侧 native compaction、cache-policy、tool 输出裁剪 | `packages/core/src/session/` 目录、`session/history.ts` |
| **codex** | **最重**：`compact.rs`(988 行) + `compact_remote_v2*`、`compact_retained_tool_outputs`、`compact_token_budget`、`compact_pending_input`，远端压缩、保留工具输出、media 预算、pending mail 保留 | `core/src/compact*.rs` 十余个文件 |

压缩是四家差异最大的一块：pi 把它当成"用户的事"，copher 自己实现且和 429/oversize 恢复、护栏预算耦合，codex 把它做成一个子系统（甚至有远端压缩 v2）。

---

## 3. 权限 / 沙箱 / 安全：三种治理哲学

- **copher = 命令语义分类 + 强制 gate 链**。`internal/policy/classify.go:8-51` 把命令判定为 `readonly/mutating/opaque`：凡含解释器、`$(...)`、反引号、heredoc 一律 `opaque`，"不允许白名单静默"。`internal/agent/tools.go:246` `gate()` 把 `Authorize → 远程主机识别 → 凭证打码 → preToolHook（只能收紧）→ h.Ask 裁决` 串成执行前不可绕过的链（`:307-323`）；`h.Ask` 落在 `internal/session/actor.go:1331`。沙箱是 Docker 级的（`internal/sandbox/sandbox.go:1-13` 明确"故意不做通用容器 SDK"、"创建失败必须报错，绝不静默回落宿主机"）。
- **opencode = 声明式规则引擎**。`packages/core/src/permission.ts:20` `Ruleset = [{action, resource, effect}]` + 通配符（`util/wildcard.ts`）+ saved 规则持久化（`permission/saved.ts:25-49`，SQL 存储）+ 插件钩子（`plugin/hooks.ts`）。按工具/agent/路径匹配，而非解析命令语义。权限检查在 core 工具定义里，**不在** `packages/ai` 的纯执行引擎里——治理与引擎解耦。
- **pi = 不做，留给调用方**。README 明确无内建权限、无 plan mode、无 sub-agent；扩展点即 `beforeToolCall`（`agent.ts:124`）。
- **codex = 内核级强制隔离**（四家唯一）。`protocol.rs:1191` 审批策略 `UnlessTrusted/OnRequest/Granular/Never`，`config_types.rs:104` 沙箱模式 `ReadOnly/WorkspaceWrite/DangerFullAccess`；`codex-rs/sandboxing/src/` 有 `landlock.rs`、`seatbelt.rs` + 多个 `.sbpl`、`windows.rs`、`manager.rs`，`linux-sandbox/src/` 有 `seccomp.rs`、`bwrap.rs`、`managed_tcp_*`（网络隔离/DNS 代理）；`execpolicy/src/` 是独立的规则语言（parser/rule/decision/policy）。`core/src/safety.rs:19` `SafetyCheck` 做命令安全评估。

---

## 4. LLM 接入

| 项目 | 抽象 | 生态广度（实测文件数） | 取舍 |
|---|---|---|---|
| copher | `internal/provider/provider.go:43` `Request`/`Stream`/`Message`/`ToolSpec` 归一化，含 reasoning/vision 能力位、限流、内容审核、离线 fake | 3 家正式（openai/anthropic/gemini）+ fake + moderation = 6 个 `.go` | 最窄但完全可控，模型能力位由 registry 统一裁剪 |
| opencode | `packages/ai/src/provider/*` + `packages/core/src/plugin/provider/*`（69 个 `.ts`），另有 `aisdk.ts`/`aisdk-native.ts` 两套接入 | 69 | 最广，社区驱动；两套 SDK 抽象并存是历史负担 |
| pi | `packages/ai/src/providers/*` 98 个非测试 `.ts`，含大量 recorded 回放测试 | 98 | 广且以"录制回放"保证适配稳定；统一 API 是其核心卖点 |
| codex | 深度绑定 OpenAI Responses API：`client.rs:11,54-67` `ResponsesApiRequest`/WebSocket Responses、按 `WireApi` 兼容 chat/completions | 6 个相关 crate（model-provider/ollama/lmstudio 等） | 为自家协议深度优化（含 `create_tools_json_for_responses_api`），通用性最弱 |

---

## 5. 会话 / 并发 / 插话（steer）

- **copher**：每会话一个 Actor + mailbox（`internal/session/actor.go`）；`TakeSteers`（`:285`）注释明确"在步边界读走，使插话成为中断而非排队"；`SteerWake`（`:269`）让每个工具都能挂 channel 响应插话；`Ask` 挂起不占并发槽；durable/transient 事件 + ring buffer + SSE `Last-Event-ID` resync。**运行中插话处理最细**（还区分 askCtx/turn ctx，强制采纳不牵连已在跑的工具，`engine.go:524-528`）。
- **opencode**：`session.ts:183-185` `cancelInbox/steerInbox/queueInbox` + `:245` `interrupt`；会话治理拆成 40+ 文件（`session/inbox.ts`、`run-coordinator.ts`、`execution/`、`subagent-job.ts`）。
- **pi**：`steeringMode/followUpMode`（`agent.ts:135-136`）+ `getSteeringMessages` 回调 + 双层 while 的 `pendingMessages`（`agent-loop.ts:185-192`）。够用且透明。
- **codex**：`input_queue` + `CancellationToken` + `Submission` 事件队列，多前端经 app-server 共享；`message-board`/`agent/` 支持多 agent 协作。

---

## 6. 扩展机制与工程规模

- **扩展点**：四家都有 skills/MCP/subagent/codemode，但定位不同——
  - copher：`internal/{skills,mcp,workflow,job,plugin,codemode}` + 定时 job、undo 撤销组、hooks。
  - opencode：`plugin/sdk.ts` + `plugin/hooks.ts` 是**一等 SDK**，插件可加工具/权限/provider；`tool/plugin/subagent.ts` 子代理内建。
  - pi：`packages/durable/`（含 `harness/`）、`packages/codemode/` 做成**独立可选包**，core 不强依赖。
  - codex：`tools/handlers/multi_agents/{spawn,wait,send_input,close_agent,resume_agent}.rs` 把多 agent 做成内建工具；`core-plugins`/`hooks`/`connectors`/`cloud-tasks`。
- **规模（源码行数，采样范围见口径说明）**：

  | 项目 | 采样范围 | 源文件数 | 源码行 | 测试行占比 |
  |---|---|---|---|---|
  | copher | `internal/` 全量 | 453 | 110,257 | 47.7% |
  | opencode | 仅下载的 `packages/{ai,core}/src` | 789 | 121,528 | 2.5%（**采样偏差，非真实值**） |
  | pi | `packages/` 全量 | 2,685 | 606,648 | 56.2% |
  | codex-rs | `codex-rs/` 全量 | 6,050 | 2,373,639 | 50.9% |

  单文件体量：`engine.go` 1857 / `tools.go` 1205；`loop.ts` 214 / `session.ts` 577 / `permission.ts` 388；`agent-loop.ts` 952 / `agent.ts` 623；`regular.rs` 178 / `compact.rs` 988 / `client.rs` 3504。
  **copher 把复杂度压在少数大文件；opencode/pi 拆得碎且清晰；codex 摊到上百个 crate。**

---

## 7. 优劣势清单

### copher
**优势**
1. 治理闭环最完整：权限 gate/`conclude` 护栏/验证门/复核/撤销/凭证打码全在一个回合内，模型难以"靠描述没跑过的测试"蒙混（`tools.go:246`、`engine.go:508`）。
2. 抗故障细节扎实：429 与 oversize 分开恢复、压缩预算按连续被拒段清零、截断续写、空回复重问（`engine.go:1021`、`docs/agent-architecture.md:132`）。
3. 运行中插话最细：Actor mailbox + `SteerWake` 到每个工具 + askCtx/turn ctx 分离（`actor.go:269,285`、`engine.go:524`）。
4. 命令语义分类（`readonly/mutating/opaque`）比纯规则匹配更难被绕过（`classify.go:8-51`）。
5. Go 单二进制、零外部 DB（modernc sqlite）、离线 fake provider 可跑全链路，部署/测试成本最低（`go.mod`、`provider/fake.go`）。
6. 测试占比 47.7%，大量 `*_e2e_test.go` 覆盖真实回合行为（`internal/agent/`）。

**劣势/代价**
1. `engine.go` 约 800 行的单函数 + 1857 行文件，认知负荷与改动风险高，逻辑高度耦合。
2. provider 生态最窄（3 家），新模型接入要自己写适配。
3. 沙箱是 Docker 级，无 codex 那种内核级强制隔离；多前端/多租户靠自研事件总线与 app/HTTP，无独立协议层。
4. 一体化设计使引擎难以被第三方单独嵌入复用（对比 opencode/pi）。
5. 项目私有，生态/社区/贡献者规模与三个开源项目不在一个量级。

### opencode
**优势**
1. loop 是纯函数 + Effect 事件流（`loop.ts:25/46/70/134`），可组合、可折叠、极易单测，是"可嵌入引擎"的最佳范式。
2. `packages/ai`（纯执行，不知道权限/会话）与 `packages/core`（治理）**彻底解耦**（`tool-runtime.ts:23` 注释）——关注点分离最干净。
3. 声明式权限规则引擎 + saved 持久化 + 通配符 + 插件钩子，策略表达力强（`permission.ts:20`、`permission/saved.ts`）。
4. provider 生态广（69 个适配）、多前端（app/desktop/tui/cli/server/sdk）共享一套 core。
5. 插件 SDK 是一等公民（`plugin/sdk.ts`），扩展不需改 core。

**劣势/代价**
1. 超大 monorepo（12557 文件）+ Effect 函数式范式，认知门槛与上手曲线最陡。
2. 逻辑高度分散（一个 loop 概念散在 loop/generation/ai-client/session/execution 多处），追踪一条完整链路要跨很多文件。
3. `aisdk.ts` 与 `aisdk-native.ts` 两套 LLM 接入并存，存在历史双轨负担。
4. `runTools` 默认无界并发（`tool-runtime.ts:58`），缺少 copher 那样的路径冲突/波次调度治理。
5. 无内核级沙箱；权限是"匹配规则"而非"理解命令语义"，复杂 shell 行可能绕过。

### pi
**优势**
1. 极简、最透明：双层 while 一个文件 952 行讲清整个 loop（`agent-loop.ts:188-192`）。
2. 全注入回调（`AgentOptions` 11+ 钩子，`agent.ts:114-139`）——压缩/权限/上下文/LLM 流皆可定制，是做二次开发/研究的最佳底座。
3. 统一 LLM API + 98 个 provider 适配 + recorded 回放测试，跨模型稳定性有保障。
4. 包边界清晰（agent / ai / durable / codemode / tui / coding-agent 分离），durable 与 codemode 可选。
5. 刻意不内建权限/sub-agent/plan mode，避免把策略强加给调用方——定位诚实。

**劣势/代价**
1. 核心 harness **不提供**压缩、护栏、权限、沙箱、验证门——生产化要自己补一大圈，开箱即用的"agent 产品"能力最弱。
2. `transformContext` 只是钩子，注释里的 `pruneOldMessages` 需用户实现，长会话会直接撞窗口。
3. 无 `conclude` 类护栏，空回复、超步数、截断没有统一兜底。
4. 安全模型完全外包，误用 `beforeToolCall` 或缺省即等于无防护。
5. 仓库虽"轻量定位"，实际 60 万行（含大量 recorded 测试），并不真的"小"。

### codex
**优势**
1. **唯一把 OS 级强制隔离做进 harness**：Landlock/seccomp/bubblewrap（Linux）、Seatbelt `.sbpl`（macOS）、Windows 独立 crate，外加网络/DNS/PID 隔离（`sandboxing/src/`）。
2. 审批与沙箱模式是 protocol 层一等类型（`protocol.rs:1191`、`config_types.rs:104`），多前端共享同一套治理语义。
3. 协议驱动（app-server）+ 事件/任务循环（`regular.rs:137`），运行时与 UI 彻底解耦。
4. 压缩子系统最完整（远端 compact v2、retained tool outputs、token/media 预算），长会话工程化最成熟。
5. Rust 强类型 + 6000 文件、50.9% 测试行 + 多 crate 边界，工程严谨度最高；`execpolicy` 有独立规则语言。

**劣势/代价**
1. 深度绑定 OpenAI Responses API（`client.rs:54-67`），接第三方/本地模型最不灵活。
2. 巨型 workspace（237 万行、上百 crate、Bazel + Cargo 双构建），贡献门槛与编译成本极高。
3. 概念最多（Submission/Event、TurnContext、SessionTask、WireApi…），完整链路最长，排障困难。
4. 工具与协议为自家 API 特化（`create_tools_json_for_responses_api`），可移植性弱。
5. `client.rs` 3504 行等超大文件仍存在，且新旧体系（codex-cli TS 版 / codex-rs）并存有迁移痕迹。

---

## 8. 选型建议（按目标）

- **要"开箱即用、治理内建、抗故障、易部署"的私有/企业 coding agent** → copher（一体化闭环 + 单二进制 + 细粒度插话）。
- **要把 agent loop 嵌进自己的产品 / 做平台、多前端、插件生态** → opencode（纯函数 Effect 引擎 + core 解耦）。
- **要做研究、二次开发、自定义 harness、教学** → pi（最小骨架 + 全注入回调）。
- **要最高安全隔离、长会话工程化、多客户端协议** → codex（OS 沙箱 + protocol 驱动 + 完整压缩）。

一个直观结论：**pi 卖的是"自由"，opencode 卖的是"可组合"，copher 卖的是"闭环治理"，codex 卖的是"工业级安全与协议"**；它们各自的优势恰好就是另三家的劣势来源。

---

## 9. 未验证 / 限制

1. opencode 用 git tree 精确下载了 `packages/ai/src`、`packages/core/src`、`packages/plugin/src` 等 harness 核心，**未下载完整仓库**（app/desktop 前端、全部 recorded 测试未取），故其测试占比与总体规模数字偏低、不可直接比较；其余三家为完整浅克隆。
2. 四个后台深度归档子代理在报告成文时未返回，本报告**全部结论来自主会话对源码的逐一手读**（上文每个 `文件:行` 均已实际打开核对），未采纳任何未经核实的转述。
3. copher 的 `docs/agent-architecture.md` 等设计文档仅作线索，关键机制（`conclude`、`compactNow`、steer 双 context、`gate`、`freshResults`）均已回读代码确认。
4. 各仓库为 2026-11-15 抓取的快照，行号随版本演进会漂移；对比以机制而非行号为准。
