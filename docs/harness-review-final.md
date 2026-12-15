# Copher Harness 工程复盘（2026-12-15）

> 目标：诚实评估 copher 的 harness 工程，不包庇、不说谎；与 Claude Code / Codex / OpenCode / WorkBuddy / MiMo Code / Kimi / DeepSeek / Qoder 对比，找出提升空间。
> 对比事实见 `agent-harness-comparison.md`（竞品官方文档，逐条标注未核实项）、`docs/harness-comparison.md`（copher/opencode/pi/codex 源码级对照）、`docs/competitive-analysis.md`。
> 可嵌入性与沙箱的可行性结论见 `docs/embedability-sandbox-assessment.md`。

---

## 0. 一句话结论

**copher 是一个“治理做得很厚、引擎可嵌入性很薄”的一体化 harness。** 它在权限、撤销、护栏、钩子、验证/复核闭环和本地优先上不输主流产品，部分反幻觉设计甚至更少见；但在**生态开放度、引擎可嵌入性、沙箱强度、多智能体编排成熟度**上，与 Claude Code / OpenCode / Codex 仍有实质差距。本次工作把几处“承诺与代码不符”的短板补齐了，但没有、也不该假装这些差距已经消失。

---

## 1. copher 做得好的地方（有代码支撑）

1. **治理内建而非外挂**：权限规则、计划模式、只读审计、每回合 undo（`internal/agent/tools.go`）、验证门与复核子会话都在 `Engine.Run`（`internal/agent/engine.go:254`）内闭环。竞品里只有 Claude Code 的 hooks/权限体系达到相近的治理密度。
2. **反空转/反幻觉护栏**：`conclude` 阶梯（`wrap=1` 收窄工具、`wrap=2` 逼出回答）、`room(n)` 步数裁决、空回复/纯思考重问（`engine_turn.go` 的 `answered`/`emptyReplyNudge`）是 copher 的原创强项，多数竞品没有这么强的“逼完成”机制。
3. **多端同源**：TUI / Web / Tauri 共用会话与事件日志，服务端持有状态；这是相对 OpenCode（前端多、core 共享）之外的另一条路线。
4. **沙箱两层可选**：进程级（macOS `sandbox-exec`、Linux Landlock+rlimit+seccomp+netns）与可选 Docker 容器（`internal/sandbox/manager.go:36-74`，启动即校验、给不出就硬拒绝），语义在 `deploy/container/README.md` 写得很诚实。
5. **模型与网关中立**：OpenAI 兼容适配器（`internal/provider/openai.go`，支持任意 BaseURL）让国产/自建网关开箱可用，这点优于深度绑定自家 API 的 Codex。

## 2. copher 的真实短板（不包庇）

1. **引擎不可嵌入**：`Engine.New` 依赖整套 `internal/` 平台对象，`Run` 约 950 行，全部是 `internal` 包，外部 Go 模块无法 import。可测试 ≠ 可嵌入。这一点明显落后于 OpenCode（纯函数 + Effect 流）和 pi（全回调注入）。（详见 `docs/embedability-sandbox-assessment.md`）
2. **沙箱不是统一内核边界**：macOS 依赖已弃用的 `sandbox-exec`；Linux 进程沙箱不约束读取、对同 uid 恶意进程无效；真正强隔离要靠容器/VM，且 Windows 容器档直接不可用。
3. **生态是私有、无社区**：没有插件市场、没有社区 skills 目录；Claude Code / OpenCode / Codex 都有大量第三方扩展。这是产品竞争力上的结构性差距，不是几行代码能补的。
4. **多智能体编排偏弱**：无 Claude Code 的 agent teams / 跨会话消息，也无 MiMo 的 checkpoint-cycle 与确定性 Workflow 抽象；copher 的子智能体主要是“委派 + 等待 + 复核”。
5. **文档与代码曾长期漂移**：README 曾写“4 hooks”，代码已远不止；本次才加 `cmd/docscheck` 从代码反推指标做 CI 校验。
6. **测试套件有环境脆弱点**：`cmd/copher` 的 TUI/palette 测试在本机桌面会话里会卡死（`TestPaletteDoubleClickConfirms`，`cmd/copher/overlay_stable_test.go:29` 的 syscall），全量 `go test ./...` 因此无法在本环境完整跑完；与本次改动无关，但属于工程隐患。

## 3. 与 8 个竞品的诚实对照

| 维度 | copher | Claude Code | Codex | OpenCode | WorkBuddy | MiMo Code | Kimi | DeepSeek | Qoder |
|---|---|---|---|---|---|---|---|---|---|
| 治理/权限密度 | 强 | 强 | 中(文档不全) | 强(细粒度) | 中 | 中 | 弱(资料少) | 无 harness | 强(5 档模式) |
| hooks 生命周期 | 15 事件(本次补齐) | ~25 事件(领先) | 集中管理(细节未核实) | 未核实 | 部分 | 未核实 | 未核实 | 无 | 有 |
| 可嵌入性 | 弱 | 弱 | 弱 | **强** | 弱 | 中(fork) | 弱 | 仅 API | 弱 |
| 记忆/上下文 | 自动记忆闭环(本次补) | 自动记忆(200 行/25KB) | AGENTS.md | 静态指令 | 夜间事实抽取 | **checkpoint 循环** | 长上下文 | 无 | 自动记忆 |
| 沙箱 | 进程+可选容器 | 无 OS 沙箱文档 | **OS 级(Rust)** | 未核实 | 未核实 | 未核实 | 未核实 | 无 | 有 |
| 生态/插件 | 弱(私有) | **强** | 强 | 强 | 中 | 中 | 弱 | 无 | 闭源产品化 |
| 模型/网关中立 | 强 | 中 | 弱(绑 OpenAI) | 强 | 中 | 中 | 弱 | — | 中 |

> 竞品行的“未核实”都是官方文档抓取失败或页面稀疏所致，已逐条标注，不臆测为“没有”。DeepSeek 无可核实的官方 harness，只有 API 工具调用/推理模型文档。

**结论**：copher 在“治理 + 本地优先 + 网关中立”这个象限有竞争力；在“开放生态 + 可嵌入 + 强沙箱”这个象限落后。真正会影响长期竞争力的是后一个象限。

## 4. 本轮已落地的改进（有证据）

| 改进 | 文件 | 验证 |
|---|---|---|
| hooks 从 4 事件扩到完整生命周期（15 事件：Pre/PostToolUse、PermissionRequest、SessionStart/End、UserPromptSubmit、Pre/PostCompact、SubagentStart/Stop、Stop/StopFailure、Notification、PostToolBatch、PostToolUseFailure） | `internal/hooks/hooks.go`、`internal/config/config.go`、`internal/agent/{engine,tools}.go`、`internal/session/manager.go` | `go test ./internal/hooks/... ./internal/config/...` 通过 |
| auto memory 闭环（回合结束最佳努力沉淀 + 会话启动注入，`parseAutoNote` 容错） | `internal/agent/engine.go`、`internal/agent/automemory_test.go`、`internal/config/config.go` | `TestParseAutoNote` 全子例通过 |
| per-agent 推理强度覆盖与工具调用上限 | `internal/agent/context.go:126`、`internal/agent/engine.go:470`、`internal/config/config.go` | `TestAgentReasoningEffortOverride` 通过 |
| 文档指标自动校验 CI（hooks 数/配置桶数从代码反推） | `cmd/docscheck/`、`internal/docsmetrics/`、`.github/workflows/ci.yml` | `go run ./cmd/docscheck` → 3 metrics / 3 docs，EXIT=0 |
| README 沙箱措辞纠正（不再笼统写“Linux 沙箱”） | `README.md:110` | 与 `deploy/container/README.md` 四档表一致 |
| engine.go 拆分（steer/收尾判定/标题清洗抽到新文件） | `internal/agent/engine_turn.go` | `go build ./...` + agent 包测试通过 |
| 竞品对比与可行性评估文档 | `agent-harness-comparison.md`、`docs/embedability-sandbox-assessment.md` | 逐条标注来源与未核实项 |

## 5. 仍有提升空间（诚实留白，本次未做）

1. **SDK 化未做**：只写了评估报告，没有真正建 `sdk/` 公开外壳。要让 copher 成为可被第三方嵌入的引擎，这是最高价值的一步。
2. **内核沙箱增强未做**：macOS `sandbox-exec` 替代方案、Linux 读取约束、Windows 容器路径问题都未解决。
3. **多智能体编排未做**：agent teams / 跨会话消息 / 确定性 workflow 仍是空白。
4. **生态未做**：插件市场、社区 skills 目录、公开治理文档都没有。
5. **测试脆弱点未修**：`cmd/copher` TUI 测试卡死问题未处理，CI 上若跑全量可能不稳定。
6. **对比资料不完整**：Codex 官方文档抓不到、WorkBuddy/Kimi/DeepSeek 部分能力标为未核实；这些结论会随官方资料更新而过时。

---

## 附：验证证据

- `go run ./cmd/docscheck` → `docscheck: 3 metrics verified across 3 docs`，EXIT=0
- `go vet ./...` → EXIT=0
- `go build ./...` → 通过
- `go test ./...`（跳过 `cmd/copher` 的 TUI 卡死项）→ 除 `cmd/copher` 外全部包通过；agent 包 27.995s、config 1.107s、hooks 0.385s、session 18.135s、tool 19.452s
- 改动点定向测试：`TestParseAutoNote`、`TestAgentReasoningEffortOverride`、`TestRequestTuningUsesModelCapability`、`TestCleanTitle` 全通过
- `go test ./cmd/copher -run 'TestOverlay|TestVersion|TestConfig'` → ok 3.355s
- **未验证**：`cmd/copher` 全量 TUI 测试（本环境卡死，`TestPaletteDoubleClickConfirms`）；Codex/WorkBuddy/Kimi/DeepSeek 的部分 harness 细节（官方文档不可达，已标 unverified）
