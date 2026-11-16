# Copher Agent 底层架构与 Agent Loop 设计

> 基于 2026-11-08 代码实读整理，关键结论均标注 `文件:行`。
> 行号会随代码演进漂移，以 `internal/agent/engine.go` 等文件中的实际函数为准
> （`Engine.Run` / `runTools` / `recoverStream` / `compactNow` / `injectSteers`）。
> 取消与插话的深入设计见姊妹篇 [interrupt-and-steer.md](./interrupt-and-steer.md)。

---

## 第一部分：底层架构总览

一句话概括：**一个"会话 Actor + 单引擎回合循环"的分层结构** —— 客户端只发消息和收事件，`session.Actor` 管调度和持久化，`agent.Engine` 管与模型的一次回合，`provider` 把所有上游模型归一成一个流式接口，`tool`/`policy`/`hooks`/`sandbox`/`undo` 构成工具治理层。

### 1. 数据模型（`internal/core`）

一切围绕三个结构：

- **`Session`**：一个对话，绑定 workdir、agent、model、mode。`ProjectID = "prj_" + sha256(root)[:8]`，租户隔离靠它。
- **`Message`**：`Role` 分 `user` / `assistant` / `synthetic`（引擎自己注入的"[系统] …"纠偏、续写、验证指令都是 synthetic，模型和客户端都能看到，但用户没法冒充）。
- **`Part`**：一条消息由多个 Part 组成——文本、思考、工具调用（`Tool` 含 `RawInput`/输出/`State`）。工具调用的状态机（pending→streaming→done/error）就是 UI 上那些芯片的数据源。

事件二分：**durable 事件**写进 `store` 的 `events` 表、带全局 `seq`，断线可续传；**transient 事件**（token 级 delta、心跳）只走内存总线广播，丢了不补。

### 2. 会话层（`internal/session` + `internal/event`）

- **Actor 模型**：每个会话一个 actor，带 mailbox。回合运行中用户再发消息 = **steer**，进 mailbox，由引擎在步与步之间 `injectSteers` 读走——这就是"运行中插话能属于同一回合"的机制。
- 并发控制：单飞重建/驱逐（同一会话不会被两个进程同时恢复），pending 的权限请求（ask）挂起时**不占并发槽**——等待人回答不算"在干活"。
- `Manager` 提供 Create/Fork/Spawn/SpawnAll（子智能体就是派生新会话）。
- **事件总线**：ring buffer + `resync`——SSE 客户端断开后带 `Last-Event-ID` 重连，能从 ring 里补上错过的 durable 事件；TUI、Web、MCP server 全是同一事件流的订阅者，没有哪端有特权。

### 3. 引擎层（`internal/agent/engine.go`，核心中的核心）

`Engine.Run(ctx, host, prompt)` = **一个回合的步循环**。`host` 是引擎对会话层的最小接口（AppendMessage/Emit/Messages/…），所以引擎不知道 TUI/HTTP 的存在。

回合开始时的准备（约 179–358 行）：

1. `UserPromptSubmit` hook 可以拒绝或追加上下文；
2. 循环前先 `compactNow`（压缩历史，注入 `latestSummary`）；
3. `systemPrompt` 组装：基础指令 + agent 定义 + 工作区说明文件 + skills/memory + 环境信息；
4. `toolsFor`/`toolSpecs` 按模式和策略算出本轮可宣告的工具集；
5. 装护栏计数器：步数上限、工具调用上限、context 窗口上限、时长预算（`turnBudget`，超时会把各家报错重标成"是你的 limits.turnTimeout 砍的"）。

每步的循环体（491 行起）：

```
compactNow → injectSteers → buildRequest → providers.Stream
  → consume(归一化 delta → Parts, 落库+发事件)
  → 有调用? ──是── runTools ──→ 下一步
      │否
      ▼
 收尾判定链: 截断续写 → 空回复重问 → steer → 计划审批 → 验证门 → 复核智能体 → break
```

值得单独说的几个机制：

- **`recoverStream`**：上下文满了就折叠（`sizeFolds`）、限流就退避（`rateWaits`），修完自动重发同一请求，用户无感。
- **`conclude` / `wrap` 三档收尾**：任何护栏触发（步数耗尽、同一调用连错 6 次…）不是直接报错砍掉，而是**撤掉检索类工具、只留写入类**，注入一条"[系统] 请立即交付" synthetic 消息，逼模型用已有信息产出结果。最后一档连写入工具也撤掉。
- **失败纠偏**：同一签名错误连 3 次 → 注入纠偏提示（"换方法，不要原样重发"）；连 6 次 → 进入收尾。
- **验证门**（verification）：回合改了文件却没跑过任何可能失败的检查 → 注入一条要求"构建/测试/格式化并如实报告"的 synthetic 消息，只追一轮。
- **复核智能体**（review）：`touched` 非空时 spawn 一个子会话"用新鲜的眼光"审这一回合的产出，不通过就把 findings 退回主回合修，最多 N 轮；通过则把鉴定写回会话历史（不只 flash 一个 toast）。
- **内容审核**（moderate）：网关拦下的一段不抛红字，保留已流出的部分 + 补一句人话 + 把没执行的调用逐个标记，按"本回合答完"收尾。
- **计划模式**：`approvePlan` 挂起等客户端批准，批准后 `rebind`（换 agent/工具集）——同一回合直接 carry on 进执行，不是一个新回合。

### 4. 工具执行层（`internal/agent/tools.go`）

- **`gate`**：每次调用先过权限（policy 判定 allow/ask/deny），ask 挂起等用户，denied 的调用不进"证据"统计。
- **`planWaves`**：一步里的多个调用编排成**波次**并行执行——只读工具随便并发；`edit` 类按规范化路径（`canonicalPaths`，与 undo journal 同一套 resolve，`~`、相对路径都展开）分组，**碰同一路径的写必须分波串行**。这是"读并行、写不踩"的调度器。
- 输出治理：`clampOutput`/`spill` 把超长工具输出截断或溢存到文件（防止一把撑爆窗口）。
- pre/post tool hooks 围绕每次调用跑，LSP 诊断在编辑后自动 annotate 进结果。
- 工具来源统一进 registry：内置（read/edit/shell/…）、MCP（stdio+HTTP）、插件、codemode、子智能体 spawn 工具，对引擎来说没有区别。

### 5. Provider 层（`internal/provider`）

- 接口极小：`Provider.Stream(ctx, Request) (Stream, error)`，整个引擎只依赖这一个方法。`Stream` 是拉取式游标（`Next/Delta/Err`）。
- **7 种归一化 Delta**：`Text / Reasoning / ToolStart / ToolArgs / ToolEnd / Usage / Done`。anthropic/openai/ollama 等的 wire 差异全部在适配层抹平。
- `Registry` 管并发闸和重试，`Error{Status, Retryable}` 统一错误分类；`Usage.Occupancy()` 是 ctx 水位的数据来源。
- 可选 `Finisher` 接口：客户端提前关流时显式告诉上游"是我先关的"，防止 mid-stream 错误被误判为自然结束。
- `thinkstream.go` 是个有趣的补丁：有些模型把思考内联在答案里写标记，这里在 provider 之上再包一层，把它重新归回 reasoning 通道。

### 6. 治理层

- **policy**：三层规则匹配（精确/前缀/通配），四种模式 preset（default / acceptEdits / plan / bypassPermissions），路径三形态归一，shell 命令拆段逐段判定。
- **hooks**：UserPromptSubmit / PreToolUse / PostToolUse 等切点，外部进程可以改写或否决。
- **sandbox**：shell 执行被包进 OS 沙箱（darwin 的 `sandbox-exec`、linux 的 Landlock+seccomp+网络闸门），越界写直接失败。
- **undo**：一个回合 = 一个 `undo.Batch`，journal 记每个文件的"第一次读到"和"最后一次写"，`/undo` 回滚整回合；取消时也用 `WithoutCancel` 提交，保证已写盘的记录不丢。

### 7. 客户端只是观察者

TUI / Web / `copher run` / MCP server / HTTP+SSE 全走同一入口：向 actor 的 mailbox 投 prompt、订阅事件流。引擎通过 `core.Host` 反向要能力（弹权限框、发通知），不需要任何一端的代码在循环里。

**总结设计哲学**：回合循环不信任模型也不信任上游——每一步都假设可能被截断、被审核、限流、撑爆窗口、或者原地打转，然后用 synthetic 消息 + 撤工具 + 强制验证这些**运行时手段**把回合推向"交付点什么"，而不是抛一行英文错误。护栏是分层递进的：提示 → 纠偏 → 收尾 → 终止，每一层都只比上一层多剥夺一点自由度。

---

## 第二部分：Agent Loop 设计详解

### 骨架：一步 = 一次模型往返 + 它的工具执行

```go
for ; maxSteps <= 0 || steps < maxSteps; steps++ {   // engine.go:491
```

`maxSteps` 默认是 **0 = 不计数**（"模型不再要工具时回合自然结束"），per-agent 可以在 `agents/*.md` 里用 `steps:` 收紧（stepLimit，1169 行）。这个选择本身是设计立场：**长 ≠ 错**，所以默认不设数值天花板，改用"检查点问人"兜底（见第 6 节）。

### 循环前的一次性装配（207–358 行，顺序有意为之）

1. `UserPromptSubmit` hook —— 在**任何持久化之前**跑，被拦下的 prompt 不留痕迹；
2. **先压缩、后追加用户消息**（217 行注释写明理由）：摘要绝不能盖住触发本轮的 prompt；`compactedAt` 记住"在几条消息时试过"，防止一步一折；
3. `systemPrompt(h, agentCfg, latestSummary)` —— 滚动摘要作为参数注入；
4. 追加 user 消息 + `appendSkillMentions`（`@id` 是决定不是提示，正文当场展开成 synthetic 消息）；
5. `rebind` 闭包（259 行）：把 agent/model/system/tools/maxSteps 全部收进一个函数——**计划批准会中途换 persona**，循环里任何一刻都能整体重绑。

### 每步的相位序

```
① ctx 检查（时钟到了就重标错误，而不是让厂商报文冒充"没上下文了"）
② 步数告警：倒数第2步 → conclude()；最后一步 → wrap=2
③ compactNow —— 工具结果落在步与步之间，窗口可以在回合中途被撑满
④ injectSteers —— 这是请求"还能听见插话"的最后一个时刻
⑤ steerForceWatch —— 造一个本步专用的 askCtx
⑥ buildRequest → providers.Stream（外层重试环，见下）
⑦ consume：流 → Parts，边落库边发事件
⑧ 有 calls？ ──是──> runTools（波次并行）→ 证据/失败计数 → 检查点 → 下一步
       │否
       ▼
⑨ 收尾判定链（顺序即优先级）：截断续写 → 空回复重问 → steer → 计划审批
   → 验证门 → 复核 → 再读一次 steer → break
```

### 1. 流获取是个内层重试环（526–577 行）

`recoverStream`（967 行）把上游拒绝分成两类，**修法完全不同**：

- **429 是时钟问题** → 等：尊重 `Retry-After`，没有就 10s→20s→40s→80s→90s 递增，最多 5 次/回合。压缩是没用的——问题不在内容；
- **size 是内容问题** → 折：调 `compact` 后**重新 buildRequest**（摘要替换了旧前缀，重试必须重新装配）。各网关对"放不下"的说法五花八门，`looksOversized` 按关键词家族匹配，漏一种就是一次死回合。

关键细节：**预算按"连续被拒的那一段"计，不按回合计**。请求一旦被接受，`rateWaits` 和 `sizeFolds` 双双清零（543 行）——后一次拒绝是新的一堵墙。这修掉了一个真实症状："只有重新提问时才压缩"（长回合在刚折过的窗口后又填满，若折是一次性预算，它只能死在这里）。

### 2. 两个 context：回合的 vs 本步的

请求跑在 `askCtx` 下，工具跑在回合 `ctx` 下（516–520 行注释）。区别出现在**强制采纳 steer**（用户插话等太久，550/651 行）：撤掉的是"没人想要的那半个回答"，**不牵连已经在跑的工具体**——它们正在执行上一个回答自己要求的工作。`steerWasForced` 时半截消息不落账、calls 标错、`continue turn` 重问。

### 3. conclude 阶梯：护栏不砍回合，而是收窄逃生口（369–449 行）

任何护栏（步数、连错 6 次、调用上限）触发的都不是 error，而是 `conclude(reason)`：

- `wrap=1`：`sendTools()` 只回 `deliverTool` 集合——**撤掉检索/读取，保留写入**，同时注入一条 synthetic 命令"用已有信息立刻交付，信息不足也先给最完整成果"；
- `wrap=2`（最后一步）：工具清零，回答是唯一出路。

324 行的注释说明为什么不撤干净："叫它写文件却不给它写工具，回合会死成一段散文，工件还是没有"。而且 `conclude` 幂等（`if wrap > 0 { return }`），多次触发只留第一个原因。

### 4. 无调用时的收尾判定链：每条出口都是"再给它一步"的机会

模型这步没发工具调用 ≠ 回合该结束。按优先级依次问：

| 出口 | 触发 | 动作 | 预算 |
|---|---|---|---|
| 截断续写 | 被 max_tokens 切了 | 注入"从断点原样续写" | 4 次，**任何真实工具执行后清零** |
| 空回复重问 | 无字无思考无调用 | 注入"别再输出空" | 2 次（小模型工具失败后的常见抽搐） |
| steer | mailbox 有货 | 插话属于本回合 | — |
| 计划审批 | plan 模式 | `approvePlan` → 批准后 `rebind`，**同一回合直接进执行** | — |
| 验证门 | `sawMutation && !acceptanceRan` | 注入"跑构建/测试并如实报告，然后把原答案重给一遍" | `verifyLimit` 轮 |
| 复核 | `len(touched) > 0` | spawn 子会话审改动，不过就带 findings 退回 | `reviewLimit` 轮 |
| 最后读 steer | — | 复核被插话打断时，用户的话别变成排队消息 | — |

三条纪律贯穿其中：

- **`room(n)`（464 行）是统一的"还剩步数吗"**：每个想追加一轮的门（续写、审批、验证、复核弹回）必须先问它——"一个付不起下一轮的回合，不该被要求去跑检查"。`wrap` 非 0 时验证/复核直接闭嘴：从被剥了工具的回合要证据，是它物理上做不到的要求。
- **证据只读自已执行的调用**（350 行、845–855 行）：`sawMutation`/`acceptanceRan`/`touched` 来自 `runTools` 返回的实际执行结果，被 gate 拒绝的调用不算。**模型没法靠"描述一个没跑过的测试"过验证门。**
- **复核的门槛是 `touched` 而不是 `mutated`**（764 行注释）：只读了仓库的回合没有可审的东西，而一个拿到 "(no files)" 的评审会被逼着编造发现。

### 5. 失败按签名计数，纠偏写进 transcript（304–311、856–889 行）

`(工具名 + 错误首行)` 成签名：连错 **3 次**注入一条指名道姓的纠偏（"重复一次已被拒绝的调用不会得到不同的结果，换路径/换命令/换工具，下一条消息里不得出现一模一样的调用"）；**6 次** = conclude。**被用户 steer 打断的失败不计数**——那是人的决定，不该让模型挨训（861 行）。

### 6. 无上限 ≠ 无人看守：检查点问人（896–916 行）

没配 step/call 上限的长回合，越过 `TurnAskCalls` 或 `TurnAskAfter` 阈值时，`turnGate.ContinueTurn` 向**人**发问："已经跑了 N 步 M 次调用 X 时长，要继续吗？" 继续 = 重置一段新的计时（`callsAsked` 清零，从上次回答起算）；always = 本会话不再问；没人答/超时/拒绝 = conclude。子智能体、headless 一次性调用没有 `TurnGate`，问题无处可问，回合只保留硬上限。

### 7. 一个回合 = 一个 undo 组、一个度量事件（450–457、187 行）

`undo.Begin` 包住整个循环，`defer` 用 `context.WithoutCancel` 提交——**取消不能丢掉已写盘的记录**。`defer e.met.Turn(...)` 在函数入口装好：回合从十几处 return，只统计成功路径的指标"报告的是没人信的成功率"。`turnReason`（clean / concluded / filtered）作为 durable 字段发进 `EvTurnFinished`——外部驱动者（quest）要靠它区分"模型说完了"和"模型被逼着收尾"，来决定下一轮把任务缩小。

### 设计哲学一句话

这个循环把所有异常都当成**可以再次询问模型的中间状态**，而不是要往上抛的错误——限流就等、撑爆就折、截断就续、抽搐就重问、跑偏就纠偏、越界就剥工具逼交付；只有"没人应答的看护问题"和"上游彻底不行"两种情况才允许回合以失败告终。而所有控制手段都只走一条通道：**往 transcript 里追加 synthetic 消息**，于是每个干预都持久、可回放、用户看得见。
