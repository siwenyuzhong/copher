# 能力对比：Copher vs OpenCode / Codex / Qoder

> 版本基线：Copher `1.0.0`（2026-11）；OpenCode `2.2.0`（见
> [`../reverse-engineering/targets/opencode/reconstruction-report.md`](../reverse-engineering/targets/opencode/reconstruction-report.md)）；
> Qoder `0.4.11`（见 [`../reverse-engineering/targets/qoder/reconstruction-report.md`](../reverse-engineering/targets/qoder/reconstruction-report.md)）；
> Codex CLI 依据公开资料与既有认知（离线整理，未联网核实，细节可能滞后）。
>
> 结论先行：**Copher 的能力面以 OpenCode V2 为参照系**（见
> [`agent-platform-design.md`](agent-platform-design.md) §1 功能矩阵），核心回路已对齐并有反超项；
> 与 Codex 的差距集中在**云端托管任务与 seccomp 级沙箱**；与 Qoder 不是同一物种——它不做 IDE，换来的是
> 自托管、多租户与供应商中立。

---

## 1. 定位：先分清物种

| | Copher | OpenCode | Codex | Qoder |
|---|---|---|---|---|
| 本质 | 自研**编码智能体服务端平台**，单二进制内嵌全部能力 | 开源终端智能体（CLI/TUI + server） | OpenAI 终端智能体 + 云端任务 | VS Code 底座的 AI IDE |
| 技术栈 | Go 1.24，标准库 `net/http`，纯 Go SQLite（无 CGO） | TypeScript/Bun + Effect，SEA 单二进制 | Rust 单二进制 | Electron + app.asar |
| 架构范式 | **服务端拥有全部状态与工具执行权**，HTTP/SSE 暴露给任意客户端 | 同左（copher 的设计即对标此模型） | 本地 CLI 为主，云端为托管黑盒 | IDE 内嵌 agent，状态在本地工作区 |
| 开源情况 | 私有项目，无外部生态 | 开源，社区大 | CLI 开源（Apache），生态强 | 闭源，产品化最好 |
| 分发 | 单二进制 + Web UI（`go:embed`）+ Tauri 桌面壳 + systemd/launchd 单元 | npm 全局包、多平台二进制 | npm/Homebrew、GitHub Action | `.app` 安装包 |

---

## 2. 能力矩阵

| 维度 | copher 1.0.0 | OpenCode 2.x | Codex | Qoder 0.4.x |
|---|---|---|---|---|
| **界面形态** | TUI（全屏 bubbletea）、嵌入式 Web UI（三栏、中英双语、深浅色）、Tauri 桌面壳（托盘/自启/通知/内嵌 xterm.js 终端）、CLI（`run`/`serve`）、Go 客户端（`pkg/client`） | TUI、Web、桌面（beta）、IDE 扩展、share 链接 | CLI、VS Code 扩展、Web/手机云端任务 | 完整 IDE：编辑器、diff 视图、预览、扩展市场 |
| **Provider** | OpenAI Chat/Responses、Anthropic、Gemini 原生、OpenAI 兼容网关、**离线 `fake/echo`**（零配置跑通工具回合）；每 provider 令牌桶 + `maxConcurrent`；429 自动退避；输出截断自动续写 | 75+ 模型目录（models.dev）、Zen 网关、订阅登录 | OpenAI 为主（GPT-5.x-codex 深度调优），社区经 Ollama/LM Studio 接开源模型 | 多模型（Claude/Qwen 等），额度制计费 |
| **Bedrock / Vertex** | ❌ 未做 | ✅ | —（自家模型不需要） | — |
| **工具集** | ~30 个：`read`/`read_many`/`glob`/`grep`(rg 后端)/`list_dir`/`write`/`edit`/`multi_edit`/`patch`/`delete_file`/`move_file`/`get_file_outline`/`inspect_file`/`get_diagnostics`/`shell`/`shell_session`/`terminal`(PTY)/`background`/`git`/`todo`/`webfetch`/`websearch`/`question`/`skill`/`subagent`/`lsp`/`lsp_rename`/`execute`(Code Mode)/`browser`(本机 Chromium+CDP，截图进模型) | 同类基础集 + LSP + formatter + share/organize | shell + `apply_patch` + web search；面窄但打磨精 | IDE 原生（补全/内联编辑）+ agent 工具 + 设备操控工具 |
| **权限系统** | 4 种持久模式（`default`/`acceptEdits`/`bypassPermissions`/`plan`）存于会话；有序规则 + 通配符；`policies` 硬 deny；**可审批的 plan**（`plan.proposed` → y/a/n → 同回合继续）；项目级「始终允许」；危险命令显式确认 | allow/ask/deny 规则 + agent 级权限 | suggest/auto-edit/full-auto 三档 + 细粒度沙箱策略 | IDE 弹窗审批 |
| **沙箱** | macOS `sandbox-exec`；Linux Landlock + rlimit + seccomp denylist + 网络闸门（ABI ≥ 4 走 Landlock 的 TCP 规则、**连回环一起拒**；ABI 1..3 走父进程 `clone(2)` 建出的 user+net namespace、回环必须可用；**两条腿都可用 `--net-gate`/`sandboxNetGate` 点名**，点名的闸门给不了就拒绝、不静默换腿）；`copher sandbox --probe` 报内核能力；**已在两台真内核上跑过验收矩阵**（Ubuntu 24.04 / 6.8.0-142：PASS=23 FAIL=0 SKIP=2；Ubuntu 22.04 / 5.15.0-194、ABI 1：PASS=26 FAIL=0 SKIP=0，namespace 腿端到端，见 verification-plan §3）；**Docker 容器路径已实机验证**（CapDrop=ALL、no-new-privileges、net=none）；「要求了却施加不了 = 硬拒绝」，绝不裸跑 | 依赖 OS 权限规则，强度较低 | **最强**：macOS Seatbelt、Linux Landlock+**seccomp**，默认断网，审批与沙箱策略正交 | 依赖 IDE 边界 + OpenAI 侧云端容器 |
| | 缺 cgroup 配额与 mount-ns/pivot_root 的文件系统视图；seccomp 是 denylist 不是容器式 allowlist | | | |
| **记忆** | ✅ 持久记忆：project/global 两作用域、fact/decision/preference/gotcha、词法检索、按 token 预算注入 `<project_memory>`；与会话共用 SQLite，无新依赖、无需联网 | 无内建长期记忆 | AGENTS.md + 会话摘要，无跨会话 note | **Repo Wiki + 全库索引 + 记忆**（最成熟） |
| **工作流** | ✅ JSONC 配方：`agent`/`shell`/`verify` 步骤、retries/timeout/continueOnError、定义与运行落库、CLI + 工具两个入口共用一套 `Runner` | 自定义命令/agent，无步骤编排 | 无本地编排（云任务排期） | IDE 内预设流程 |
| **MCP 客户端** | stdio + Streamable HTTP；OAuth（authorization code + PKCE S256、0600 落盘、refresh 轮换、401 自动重试）；工具列表**热更新**；`resources`/`prompts` 读取 | ✅（stdio/http） | ✅（`[mcp_servers]`） | ✅ + 内置 QMind MCP server |
| **MCP 服务端** | ✅ `copher mcp` 把自身暴露为 server（stdio/HTTP），`tools/call` 走同一道 gate（hook→policy→undo） | ❌ | ✅ `codex mcp` | ❌（QMind 是自有知识服务） |
| | MCP server→client sampling | ❌ 未做 | ❌ | — |
| **Skills** | 内置 8 个（audit/author/skill-doctor/design-direction/humanize-zh/self-improve/ui-polish/find-skills）+ 用户目录 + 热重载 | ✅（开放格式趋同） | ❌（仅 AGENTS.md/prompts） | ✅ 协作 skills |
| **自定义 Agent** | `agents/*.md` 文件式（frontmatter：mode/model/tools/permissions/temperature/steps），内置 build/plan/general/explore/title/summary/compaction | ✅ agent 配置 | `agents` 配置（实验性） | IDE 内预设 |
| **子智能体** | 深度可配（`subagentDepth`）；`tasks` 一批并发；前台实时进度流式回传；`background` 跑完以 `⚑` 通知块回报；**可选 worktree 隔离**（`isolate`，私有工作树 + `CaptureTree` 快照） | primary + subagent、后台任务 | `codex` 委托云任务并行 | 多 agent，含 **browser-use / computer-use / phone-use**（Appium+scrcpy）设备操控 |
| **上下文管理** | AGENTS.md + 指令文件 + token 预算；自动/手动压缩（`keepTokens`≈15k 逐字保留，切点落回合边界，TUI 实时进度条）；**请求内只有最近 4 次工具结果全文**，更早的带裁剪说明（点名工具/缺失字节/取回方式）；同参数只读调用去重；超长输出 blob 落盘 | token 预算 + 自动压缩 | AGENTS.md + 自动摘要；上下文策略不透明 | **Repo Wiki（自动仓库文档）+ 全库索引 + 记忆** |
| **撤销/快照** | 文件改动 journal，`/undo` `/redo` 按回合整组回滚/重放（含外部修改防护）；git status/diff/log + `git stash create` 快照 | git snapshot undo | `/diff` + git | IDE checkpoint |
| **排期/常驻** | **`internal/job` cron 队列**：租约认领防重复、补跑策略（collapse/last/all/none）、跨重启存活；`copher daemon` + `daemon install` 生成 systemd/launchd 单元 | `opencode serve` 常驻，无 cron | 云任务可排期（平台侧） | 无 |
| **多租户/审计/配额** | ✅ `server.keys` 作用域 key、`readOnly`、project 隔离、按 project `ratePerMinute` + 429；`audit` 表 + `/api/audit`；`/metrics` Prometheus（**已用装配后的真进程 live e2e 验过：本机真 `copher serve` + 真 curl，30/30 全绿**；未经生产拓扑验证——TLS 反代、多进程共享 db、断线重连仍缺） | ❌（单用户为中心） | ❌（账号制在 OpenAI 侧） | ❌ |
| **事件流** | SSE + 环形缓冲重放 + 断线重连 + 持久事件分页 | SSE 事件流 | JSONL 会话文件 | 私有协议 |
| **插话/队列** | steer 插话落进步骤边界、提示词队列、收件箱重启回放 | 收件箱/队列 | steer（审批中追加指令） | IDE 内排队 |
| **Code Mode** | ✅ `execute` 工具：模型写 JS，node ESM 沙箱批量代理工具，走同一道审批/undo 门 | ❌（有 TS 插件近似） | ❌ | `node-repl`（含 browser-use/computer-use SDK） |
| **插件宿主** | sidecar 子进程 NDJSON JSON-RPC，贡献钩子/工具/命令；safety 声明缺省按最严；插件钩子只能收紧权限 | **进程内 TS 插件**（生态更成熟） | ❌ | VS Code 扩展市场 |
| **事件钩子** | `PreToolUse`/`PostToolUse`/`UserPromptSubmit`/`SessionStart`（退出码 2 阻断、env 白名单） | plugin hooks | ❌（配置式） | — |
| **附件/多模态** | 图片（png/jpeg/gif/webp）按模型 vision 标记发出；PDF 解析（未压缩+Flate）；ipynb；docx/PDF/音视频 Web 预览 | 图片输入 | 图片输入 | IDE 全场景 |
| **机密存储** | AES-256-GCM 密封 + macOS 密钥串优先、0600 `master.key` 兜底（SQLite 内容未加密，自认） | OS keychain | OS keychain | 云端托管 |
| **离线可跑** | ✅ `fake/echo` provider 无 Key 全链路演示 | ❌ | ❌ | ❌ |
| **行为回归评测** | ✅ `internal/evals`（-tags evals）：8 场景走真实 transport→引擎→并行波→gate→undo→压缩链路，只断言结构化事实 | 部分（社区） | 内部基准不公开 | — |
| **GitHub 集成** | ❌（仅 `git` 工具与快照） | GitHub bot / share | **GitHub Action + PR 评审** | — |
| **自动更新** | ❌（桌面壳未做 updater） | npm 分发天然更新 | npm/brew | 内置 |

---

## 3. Copher 的反超项（三家都没有或明显更弱）

1. **服务端平台形态**：单二进制即含 HTTP/SSE API + 多租户 key/配额 + 审计 + Prometheus 指标。
   OpenCode 有 server 但面向单用户；Codex/Qoder 的平台能力锁在各自厂商云上。
2. **排期智能体**：cron + 租约 + 补跑策略 + daemon 服务化——「每天 6 点让 agent 巡检仓库」这类需求
   三家都没有本地一等公民方案（Codex 靠云、Qoder 无、OpenCode 无）。
3. **MCP 双向**：既当客户端（含 OAuth、热更新），又能把自身暴露为 MCP server 供别的 agent 调用，
   且调用走同一道权限门。
4. **零依赖离线闭环**：`fake/echo` + 纯 Go SQLite + 无 CGO，`go build` 即全功能演示/测试，CI 与气隙环境可用。
5. **工程深度证据链**：每回合少送/少跑（工具输出裁剪 + 只读去重）、限流退避、截断续写、
   TUI 帧缓存（万行历史 0.4ms/帧）等 README 里都带实测数字，属于可验证的性能承诺。
6. **沙箱哲学**：「约束不了就拒绝执行，绝不静默裸跑」+ Docker 路径真 daemon 验证过密钥不落容器。
   这一条比 OpenCode 严格，与 Codex 同向；seccomp denylist 已有，差的是 cgroup/mount-ns 的深度。
7. **持久记忆 + 工作流是「平台」而不是「助手」的能力**：记忆让同一个仓库的下一次会话不必重新踩坑，
   工作流把「先构建、再验证、失败就停」写成可重放的配方。Codex 把这类编排放在云上，Qoder 把它
   锁在 IDE 里，OpenCode 只到自定义命令；copher 两个都落在本地、可审计、与权限/沙箱同一道门。

## 4. Copher 的明确差距（按对手归组）

- **vs OpenCode**：缺生态（客户端复用、社区 skills/插件市场、share 链接）；缺 Bedrock/Vertex 企业入口；
  缺 References（跨仓库上下文）与 WASM/进程内插件；VS Code 扩展只是脚手架；
  PostgreSQL 后端与多节点 leader 选举未做。——以上全部见 README「未实现」，属自觉欠账而非盲区。
- **vs Codex**：缺 cgroup/mount-ns 级沙箱深度（Linux 分支已在**两台真内核**上跑过验收矩阵——
  Ubuntu 24.04 的 6.8.0-142/ABI 4 给到 **PASS=23 FAIL=0 SKIP=2**、Ubuntu 22.04 的 5.15.0-194/ABI 1
  给到 **PASS=26 FAIL=0 SKIP=0**（namespace 腿端到端，点名的 `--net-gate` 三条腿全兑现），且这两趟
  顶出并修好了"netns 那条腿从来没成立过"这个真缺陷；见 [`verification-plan.md`](verification-plan.md) §3。
  欠的是 <5.13 档的硬拒绝实机与 cgroup 配额这一层）；缺云端托管并行任务
  （daemon+jobs 是本机雏形，不是「手机下发、云上开 50 个容器」）；缺模型侧专用强化
  （GPT-5-Codex 是为 agent 训练的这一层优势，平台中立换不回来）；缺 GitHub Action 级集成。
- **vs Qoder**：不是完整 IDE（设计文档 §1.3 明确为非目标）；仓库级索引/Repo Wiki 仍缺；
  长期记忆已有 MVP（project/global 两作用域 + 词法检索 + 预算注入），但还没有 Qoder 那种
  自动仓库文档与全库索引；有 `browser` 工具（本机 Chromium + CDP，navigate/click/type/screenshot/eval，
  截图能进模型），但没有 computer-use/phone-use 那类桌面与移动设备操控（可经 MCP sidecar 补，见设计文档）。

## 5. 逐产品一句话画像

| 产品 | 它赢在哪 | 它对 copher 的威胁点 |
|---|---|---|
| OpenCode | 开源生态 + 功能面最全的参照系 | 若其 server 也补上多租户/排期，copher 差异化被侵蚀 |
| Codex | 沙箱安全模型 + 专用模型 + 云端并行 | 「审批 UX + 安全 + 模型」三件套定义了用户心智基线 |
| Qoder | IDE 一体化、开箱即用、设备操控 | 非开发者向的「什么都替你装好」路线覆盖不同人群 |
| **Copher** | **自托管、可审计、可编排、供应商中立的服务端平台** | — |

## 6. 战略建议（按投入产出排序）

1. **把 Linux 沙箱验收矩阵固定成 CI 门禁**：README 自认的最大安全叙事缺口；脚本与真内核验收
   已经跑通（24.04/ABI 4 与 22.04/ABI 1 两台全绿，namespace 腿端到端，见 §3），剩下的是把它变成
   每次发版都跑的回归（而不是一次性证据），以及让 CI 的镜像矩阵真的覆盖 **ABI 1..3** 那一档——
   GitHub 的 ubuntu-latest 只有 ABI ≥ 4，namespace 那条腿（以及 24.04 runner 上被 AppArmor 挡住的
   点名 `--net-gate namespace`）要 ubuntu-22.04 / debian 12 镜像才验得到。systemd/launchd 两个
   冒烟同样该进 CI。
2. **把 jobs+daemon 讲成「本地版 Codex 云任务」**：补上 Web 端下发→daemon 执行→手机收 `⚑` 结果的闭环叙事，
   这是 copher 已有 80% 积木、而对手在 OpenAI 云上的能力。
3. **记忆从 MVP 走向可用**：现在只有词法检索与手写 note；下一步是「回合结束后提议一条记忆」
   （人批准才写）、按 kind 的预算分配、以及 `memory` 的 Web/TUI 面板。对标 Qoder 的自动仓库知识。
4. **工作流接上排期与事件**：`workflow` 已有配方与运行记录，缺的是「cron 触发一份配方」「CI webhook
   触发一份配方」——这两条恰好是 jobs/triggers 已经有的入口，接起来即可。
5. **VS Code 扩展从脚手架到能装**（stdio 驱动 `copher mcp` 的管线已通），顺带解决「编辑器形态」短板。
6. **References（多仓上下文）**：设计文档 §1.2 已列，对标 OpenCode V2 的核心差异功能。
7. **OpenCode 兼容网关**（设计文档 §1.4 的战略选项）：用最小的代价接入 OpenCode 生态客户端，
   把「没有生态」变成「借用生态」。
8. Bedrock/Vertex 与 PostgreSQL 视企业需求再排期；桌面自动更新缺签名基础设施，优先级放后。

---

## 附：材料来源

- Copher 能力面：[`../README.md`](../README.md)「已实现与未实现」（该节自 L2249 起，行号会随编辑漂移，按标题定位）、CLI 用法（L140–265）、
  [`agent-platform-design.md`](agent-platform-design.md) §1 功能矩阵与非目标。
- OpenCode / Qoder：本仓库 [`../reverse-engineering/`](../reverse-engineering/) 下两份 REA 逆向报告
  （均为安装产物静态分析，未解包 app.asar/SEA，细节以公开资料补充）。
- Codex：公开文档与既有认知整理；**撰写时网络搜索接口不可用，未经联网核实**。
- 矩阵中 ❌ 表示「据所引材料未见该能力」，— 表示「不适用/无法比较」。
