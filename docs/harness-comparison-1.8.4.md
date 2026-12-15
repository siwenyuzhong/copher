# Copher Harness 最新对比报告（v1.8.4，2026-12-15）

> 本报告是上一轮 `docs/harness-review-final.md` 的更新版，纳入本轮已落地的优化与刚打出的 1.8.4 包。目标不变：诚实、不包庇、不臆测，目的是让 copher 更有竞争力。
> 事实来源：竞品逐条带 URL 的原始调研见 `agent-harness-comparison.md`；copher 源码级对照见 `docs/harness-comparison.md`、`docs/competitive-analysis.md`；可嵌入性/沙箱评估见 `docs/embedability-sandbox-assessment.md`。凡官方文档抓不到或页面稀疏处一律标“未核实”，**不把“没查到”写成“没有”**。

---

## 1. 一句话结论（更新后）

**copher 依旧是“治理厚、开放薄”的一体化 harness；本轮把几处“文档承诺与代码不符”的短板补齐了，但结构性差距没有消失。**

本轮的真实变化：hooks 从 4 个扩到 **15 个完整生命周期事件**、补上 **auto memory 闭环**、加了 **per-agent 推理强度/工具上限**、引入 **docscheck 从代码反推指标做 CI 防漂移**、README 沙箱措辞改正、`engine.go` 拆分出 `engine_turn.go`。这些让 copher 在“治理密度 + 反幻觉护栏”这个强项上更扎实，也让文档第一次有了自动校验。

但必须诚实：**引擎仍不可嵌入、沙箱仍不是统一内核边界、生态仍是私有无社区、多智能体编排仍偏弱**。这四项是长期竞争力的短板，本轮只做了评估，没有解决。

---

## 2. copher 现在做对了什么（有本轮代码/验证支撑）

1. **治理闭环内建且更完整**：权限规则、计划模式、只读审计、每回合 undo（`internal/agent/tools.go`）、验证门与复核子会话都在 `Engine.Run`（`internal/agent/engine.go:254`）内闭环。本轮 hooks 扩到 15 事件（`internal/hooks/hooks.go`，配置桶 15 个 `internal/config/config.go`），`docscheck` 从代码反推这两个数字，`go run ./cmd/docscheck` → `3 metrics verified across 3 docs`，EXIT=0。竞品里只有 Claude Code（约 25 事件）在 hook 广度上明确领先，其余多数未核实或更弱。
2. **反空转/反幻觉护栏仍是原创强项**：`conclude` 阶梯（`wrap=1` 收窄工具、`wrap=2` 逼出回答）、`room(n)` 步数裁决、空回复/纯思考重问（`engine_turn.go` 的 `answered`/`emptyReplyNudge`）。多数竞品没有这么强的“逼完成”机制。
3. **auto memory 闭环补上了**：回合结束最佳努力沉淀、会话启动注入、`parseAutoNote` 容错（`internal/agent/engine.go`、`internal/agent/automemory_test.go`）。这把 copher 从“只有静态指令”提升到与 Claude Code/Qoder/WorkBuddy 同一梯队——虽然 Claude Code 的 200 行/25KB 上限和 MiMo 的 checkpoint 循环仍更成熟。
4. **成本/推理控制更细**：per-agent 推理强度覆盖与工具调用上限（`internal/agent/context.go:126`、`internal/agent/engine.go:470`、`internal/config/config.go`），`TestAgentReasoningEffortOverride` 通过。这正对标 Qoder 的 credit 分层/thinking 开关和 OpenCode 的模型内 effort 后缀。
5. **多端同源 + 网关中立**：TUI/Web/Tauri 共用会话与事件日志；OpenAI 兼容适配器（`internal/provider/openai.go`，支持任意 BaseURL）让国产/自建网关开箱可用，优于绑死 OpenAI 的 Codex。
6. **文档防漂移机制建立**：README 的 hook 指标由 `<!-- metrics:hook_events=15 -->` 等标记锚定，CI 跑 docscheck 从代码反推校验；沙箱措辞改为“Linux 下 Landlock/rlimit/seccomp 进程沙箱”，不再让人误以为有统一内核边界。

---

## 3. copher 的真实短板（诚实留白，本轮仍未解决）

1. **引擎不可嵌入**：`Engine.New` 依赖整套 `internal/` 平台对象，`Run` 约 950 行全在 `internal` 包，外部 Go 模块无法 import。本轮只写了 `docs/embedability-sandbox-assessment.md` 给出 SDK 化路径（先建 `sdk/` 公开外壳、显式标注可选 `Set*`、定义最小 `Host`、稳定取消/关闭），**没有真正实现**。落后于 OpenCode（纯函数 + Effect 流）和 pi（全回调注入）。
2. **沙箱不是统一内核边界**：macOS 依赖已弃用的 `sandbox-exec`；Linux 进程沙箱不约束读取、对同 uid 恶意进程无效；Windows 容器档直接不可用（启动即硬拒绝）。真正强隔离要靠容器/VM。README 已如实措辞，但能力本身没增强。
3. **生态私有、无社区**：没有插件市场、没有社区 skills 目录，而 Claude Code/OpenCode/Codex 都有大量第三方扩展。结构性差距，不是几行代码能补。
4. **多智能体编排偏弱**：无 Claude Code 的 agent teams/跨会话消息，也无 MiMo 的 checkpoint-cycle 与确定性 Workflow 抽象；copher 的子智能体主要是“委派 + 等待 + 复核”。本轮未动。
5. **测试套件有环境脆弱点**：`cmd/copher` 的 TUI/palette 测试在本机桌面会话会卡死（`TestPaletteDoubleClickConfirms`，`cmd/copher/overlay_stable_test.go:29` 的 syscall），`go test ./...` 无法在本环境完整跑完；与本次改动无关，但仍是工程隐患。

---

## 4. 与 8 个竞品的对照（更新到 v1.8.4）

| 维度 | copher（本轮后） | Claude Code | Codex | OpenCode | Qoder | WorkBuddy | MiMo Code | Kimi | DeepSeek |
|---|---|---|---|---|---|---|---|---|---|
| 治理/权限密度 | **强**（内建闭环） | 强 | 中(文档不全) | 强(细粒度) | 强(5 档) | 中 | 中 | 弱(资料少) | 无 harness |
| hooks 生命周期 | **15 事件(本轮补齐)** | ~25 事件(领先) | 集中管理(细节未核实) | 未核实 | 有 | 有(部分) | 未核实 | 未核实 | 无 |
| 可嵌入性 | 弱(仅评估，未做 SDK) | 弱 | 弱 | **强** | 弱 | 弱 | 中(fork) | 弱 | 仅 API |
| 记忆/上下文 | **auto memory 闭环(本轮补)** | 自动记忆(200 行/25KB) | AGENTS.md | 静态指令 | 自动记忆 | 夜间事实抽取 | **checkpoint 循环** | 长上下文 | 无 |
| 成本/推理控制 | **per-agent 覆盖(本轮补)** | 提示缓存文档 | 未核实 | 模型后缀 `#high` | credit 分层/thinking | 模型/effort 开关 | 未核实 | API token | API 定价 |
| 沙箱 | 进程+可选容器 | 无 OS 沙箱文档 | **OS 级(Rust)** | 未核实 | 有 | 未核实 | 未核实 | 未核实 | 无 |
| 生态/插件 | 弱(私有) | **强** | 强 | 强 | 闭源产品化 | 中 | 中 | 弱 | 无 |
| 模型/网关中立 | **强** | 中 | 弱(绑 OpenAI) | 强 | 中 | 中 | 中 | 弱(偏自家模型) | — |

> “未核实”= 官方文档抓取失败（Codex `developers.openai.com` 403/超时、DeepSeek `harness` 页 404、GitHub README 超时）或页面稀疏（Kimi、OpenCode hooks、WorkBuddy 深链），已逐条标注，不臆测为“没有”。DeepSeek 只有 API 工具调用/推理模型文档，无可核实的第一方 harness。

**结论**：copher 在“治理 + 本地优先 + 网关中立 + 反幻觉护栏”象限有竞争力，本轮又加固了 hooks、记忆和成本控制；在“开放生态 + 可嵌入 + 强沙箱 + 成熟多智能体”象限仍落后。影响长期竞争力的是后者。

---

## 5. 本轮优化 → 竞争力影响（逐项）

| 优化 | 落地文件 | 对竞争力的作用 | 验证 |
|---|---|---|---|
| hooks 4 → 15 事件（Pre/PostToolUse、PermissionRequest、SessionStart/End、UserPromptSubmit、Pre/PostCompact、SubagentStart/Stop、Stop/StopFailure、Notification、PostToolBatch、PostToolUseFailure） | `internal/hooks/hooks.go`、`internal/config/config.go`、`internal/agent/{engine,tools}.go`、`internal/session/manager.go` | 治理密度接近 Claude Code，钩子可编程空间大幅扩大 | `go test ./internal/hooks/... ./internal/config/...` 通过；docscheck 3/3 |
| auto memory 闭环（回合结束沉淀 + 会话启动注入 + `parseAutoNote` 容错） | `internal/agent/engine.go`、`internal/agent/automemory_test.go`、`internal/config/config.go` | 从“无记忆”进入主流梯队 | `TestParseAutoNote` 全子例通过 |
| per-agent 推理强度覆盖 + 工具调用上限 | `internal/agent/context.go:126`、`internal/agent/engine.go:470`、`internal/config/config.go` | 对标 Qoder/OpenCode 的成本与推理控制 | `TestAgentReasoningEffortOverride` 通过 |
| docscheck：hooks 数/配置桶数从代码反推做 CI | `cmd/docscheck/`、`internal/docsmetrics/`、`.github/workflows/ci.yml` | 根除“文档说 4 hooks、代码 15”的长期漂移 | `go run ./cmd/docscheck` → 3 metrics / 3 docs，EXIT=0 |
| README 沙箱措辞纠正 | `README.md:110` | 对外承诺与代码能力一致，减少信任损耗 | 与 `deploy/container/README.md` 四档表一致 |
| engine.go 拆分（steer/收尾判定/标题清洗 → `engine_turn.go`） | `internal/agent/engine_turn.go` | 降低主循环体积，为未来 SDK 化铺路 | `go build ./...` + agent 包测试通过 |
| 竞品对比与可行性评估文档 | `agent-harness-comparison.md`、`docs/embedability-sandbox-assessment.md` | 把提升空间变成有据可查的路线图 | 逐条标注来源/未核实项 |
| v1.8.4 mac 包（终端 arm64 + dmg + latest.json） | `dist/update/`（gitignore） | 上述优化进入可分发产物 | 六处版本号同步为 1.8.4；dmg `hdiutil verify` VALID；打包 EXIT=0 |

---

## 6. 下一步优先级（诚实建议，按 ROI 排序）

1. **最高价值：建 `sdk/` 公开外壳**（`docs/embedability-sandbox-assessment.md` 的路径）。不动 `Engine.Run` 主体，只暴露 `sdk.Client.Run/Session/Close`、标清 `Set*` 必选/可选、给内存版 `Host`、明确取消/关闭语义。这是把 copher 从“产品”变成“平台”的一步。
2. **多智能体编排**：引入类似 MiMo 的确定性 Workflow（有界重试、自动并行）或 Claude Code 的 agent teams/跨会话消息。copher 现有的“委派+复核”太单薄。
3. **沙箱增强**：macOS 替换 `sandbox-exec`、Linux 读取约束、Windows 容器路径。至少把“进程沙箱不约束读取”的边界在 UI/CLI 里对用户可见。
4. **生态开放**：插件/skills 市场或至少社区目录。这是产品竞争力结构性短板，非技术单点。
5. **工程健康**：修 `cmd/copher` 的 TUI 测试卡死，让 `go test ./...` 能在 CI 完整跑；本轮只能靠 `-skip` / `-run` 规避。

---

## 7. 方法说明与未做项

- **未做**：SDK 实现、内核沙箱增强、多智能体编排、生态建设、TUI 测试修复——均为评估/建议，本轮没有改动对应代码。
- **未验证**：本包未上传发布（需把 `dist/update` 传到服务器 `/update/`）、未打 git tag、未做 GUI 启动验证（只做了文件类型/`hdiutil verify`/版本号核对）；`latest.json` 的 `notes` 为空（打包时未给 `-n/-f`）。
- **竞品事实**：以 `agent-harness-comparison.md` 里带 URL 的官方页面为准；抓取失败的条目保留“未核实”，不因本次报告更新而臆造能力。
