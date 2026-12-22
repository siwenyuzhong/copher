# copher × RSI：递归自我改进 agent 的进阶实现设计

## 0. 一句话结论

copher 已经长出了 RSI 的骨架：技能可写可装可改、决策日志、自动记忆、workflow verify 守门、
skill 获取管道。缺的是两条腿——**改进效果没有度量闭环**（`internal/evals` 只能手动跑），以及
**提示词/上下文层不可自修改**（system prompt 硬编码在 `internal/agent/context.go:741`，模型没有任何
工具能改自己下一轮读到的指令层）。本设计给出一条不碰模型权重的纯上下文层 RSI 路线：

> 经验 → 假设（skill / 上下文层变更）→ 度量验证 → 归因 → 采纳或淘汰

## 1. copher 现状：哪些 RSI 闭环已经存在

| 闭环 | 机制 | 位置 |
|---|---|---|
| 技能写装用改 | `write` 到 `.copher/skills` 下，下一轮自动出现在 `<available_skills>` | `internal/skills/skills.go` |
| 决策日志 | 压缩时自动提取 DECISIONS 段 → `.copher/decisions.md` | `internal/agent/decisions.go:59-95`、`engine.go:1582-1586` |
| 自动记忆 | memory 工具，project/global 双 scope，pinned 置顶 | `internal/memory/memory.go`、`internal/tool/memory.go` |
| verify/review 守门 | workflow recipe 的 verify 步骤失败即停；review 代理对抗审查 | `internal/workflow/run.go:125`、`internal/tool/subagents.go` |
| 技能获取管道 | find-skills → webfetch → audit-skill（强制门）→ 安装 | `internal/skills/builtin.go` |
| 复盘分流（进行中） | 压缩时 LESSONS 段 → `.copher/lessons.md` 队列 → 下一 turn 分流 | `docs/retro-loop-design.md` |

**两个核心缺口：**

1. **无效果度量**。`internal/evals` 是 `//go:build evals` 隔离的手动场景评测（`internal/evals/run.go`），
   不在任何自动闭环里。一次改进有没有让任务成功率上升、工具错误数下降、轮数变短，没有任何东西在记录。
2. **指令层不可进化**。system prompt 由 `ag.Prompt` + 环境块拼出，`<available_skills>` 一次性注入
   （`internal/agent/context.go:741` 起的 `systemPrompt`，技能列表来自 `internal/skills/builtin.go`）。
   模型能写仓库里的 `AGENTS.md` 和 `.copher/skills`，但没有工具能改自己下一轮读到的**指令组织层**。

## 2. 外部模式：当前最火的两个 RSI 方案

**Darwin Gödel Machine（DGM，arXiv:2505.22954，Sakana AI + UBC）**
agent 迭代修改自身代码，每次修改用 SWE-bench 经验验证通过才进 archive；维护 agent 档案树做
多路径开放探索，SWE-bench 成绩从 20.0% 提到 50.0%。可移植的三要素：

- **经验验证门**：每次自我修改必须过 benchmark 才能采纳，未验证的修改不覆盖当前版本。
- **档案树（archive）**：保留多个变体而非单线覆盖，允许多路径并行探索、允许回退。
- **沙箱 + 人类监督**：自我修改在隔离环境产生，人工确认后才落主树。

**ACE（Agentic Context Engineering，arXiv:2510.04618，ICLR 2026）**
把上下文当作"进化中的 playbook"（evolving playbook），Generator / Reflector / Curator 三角色
增量更新。论文指出两个失败模式：brevity bias（摘要化丢掉领域细节）和 context collapse
（迭代整段重写导致知识流失）。可移植的三要素：

- **playbook = 结构化条目**：每条带 helpful/harmful 标注和计数器，不是一整段散文。
- **增量项级更新**（delta operations）而非全文重写——防 context collapse。
- **执行反馈直接当监督信号**：不需要人工标注，任务成败本身就是训练信号。

## 3. 安全护栏（红线，所有自修改必须过）

凡是让模型"改自己下一轮读到的指令层"，五条缺一不可：

1. **沙箱变更**：提示词/skill/manifest 变更先在 subagent `isolate` 的私有 checkout 产生 patch，
   不直接写主树（现有 `subagent isolate` 机制原样复用）。
2. **度量门**：变更必须让固定 eval 套件的通过率不降（补丁版 ≥ 基线），或显著降低平均工具错误数。
3. **人类确认**：patch 由主 turn 应用——主 turn 是用户唯一可 undo 的位置，用户可以拒绝。
4. **可回滚**：每次采纳记入 decisions.md；旧版本留在 git 历史。
5. **审计面**：变更内容、动机、度量结果三者绑定记录（见 4.4）。

这五条来自 DGM 的实践（sandboxing + human oversight），也符合 copher 现有权限模型：
自修改走 isolate patch 时，patch 必然回到主 turn 应用，天然经过用户，不需要额外开关。

## 4. 设计：在 copher 上加四条 RSI 机制

### 4.1 度量闭环（前提条件，先做）

RSI 的第一性问题：**改进的"好不好"由什么说了算？** DGM 用 SWE-bench，copher 用 `internal/evals`。

- **固定 eval 套件**：从现有场景挑 8–12 个组成 RSI 套件（`.copher/evals/suite.jsonc`），
  每个场景声明断言字段（`Facts` 已有 Tools/Files/UndoFiles/Failures 等断言面）。
- **基线录制**：`scripts/rsi-evals.sh` 一键跑套件，结果写 `.copher/evals/baseline.json`
  （通过率、平均轮数、工具错误数、平均 token）。
- **变更门**：任何 RSI 自修改落地前重跑套件与基线对比：通过率不降且平均工具错误数不升 → 通过；
  否则 patch 拒绝并记录原因。

### 4.2 进化单元：skill 列表的筛选与排序（ACE 落地点）

优先做 **skill 描述与筛选层**，而不是直接改 `ag.Prompt`——后者风险高、难归因，放最后或永不自动改。
`<available_skills>` 现在是全部技能一次性注入，技能越多提示词越肥，但哪些真被用到没人统计。

- **使用计数器**：`skill` 工具加载时在 `.copher/skills/usage.json` 里 `count++` 并记最近加载时间。
- **可进化清单**：`<available_skills>` 的排序/截断/描述规则写成 `.copher/skills/manifest.jsonc`：
  `{ "sort": "usage", "keep": 12 }`。模型改 manifest 即改变自己下一轮看到的技能列表；
  manifest 变更属于指令层自修改，必须过第 3 节红线。
- **描述进化（ACE 式条目化）**：`.copher/skills/descriptors.json` 每条技能一个条目，带
  helpful/harmful 计数。retro 分流（Reflector）按任务成败更新计数；条目饱和后触发"重写描述"提案，
  提案必须过 evals 门 + 用户确认。**只做条目级增量，一进一出一计数，绝不整段重写**（防 context collapse）。

### 4.3 归因闭环（Reflector 落地点）

现有 retro skill 已经会问"值得保留吗？写进哪个文件？"，升级为 ACE 三角色分工：

- **Generator** = 平常干活的 turn；
- **Reflector** = 复盘 turn（压缩点触发，沿用 `docs/retro-loop-design.md` 的 lessons 队列），
  从执行反馈（workflow 结果、测试失败、用户纠正）提取"哪条经验该写、哪条技能描述该降权"；
- **Curator** = 把增量合并进 playbook/skill 条目；条目 >40 条或 30 天未用时触发重写提案，
  重写提案必须过 evals 门 + 用户确认。

**outcome 归因**：任务结束后（压缩点或 job 完成点）对本次用过的技能条目按任务成败 ±1；
任务失败时把失败步的末工具调用记入 `usage.json` 的失败上下文，供 Reflector 降权时引用。

### 4.4 档案树（DGM archive 的轻量版）

- **变更历史**：每次采纳的 RSI 变更在 `.copher/evals/history.jsonl` 记录
  `{date, patch 摘要, baseline 指标, 新指标, decision}`；回滚 = git revert 或恢复历史条目。
- **多变体并存**：关键机制支持变体（如 manifest 的 sort 取 usage / recency / hybrid），
  用 evals 数据决定谁常驻——小规模版的档案树探索。

## 5. 落地顺序（两周路线）

原则：**先度量，后进化；先描述层，后提示词层**。

1. **第 1–2 天 · 4.1 度量闭环**：固定 eval 套件 + `scripts/rsi-evals.sh` + baseline 录制与对比逻辑。
   验收：能对任意两个版本输出指标对比表。
2. **第 3–5 天 · 4.2 进化单元**：技能加载计数器（`internal/skills/skills.go` 加载路径回写）+
   manifest 可进化层（`context.go` 的 available_skills 注入处读 manifest）。
   验收：改 manifest 后下一轮 prompt 中的技能列表按新规则排序截断。
3. **第 6–7 天 · 4.3 归因闭环**：压缩点 ±1 归因 + retro skill 升级为 Reflector/Curator 分工。
   验收：失败任务后，相关技能条目 harmful 计数 +1 并出现在 retro 队列里。
4. **第 8–10 天 · 端到端演练**：选一个真实改进假设（如"按 usage 排序技能列表能减少无效加载"），
   走完整链路：isolate patch → evals 门 → 主 turn 应用 → history.jsonl 记录。
   验收：一次完整的、可回滚的、有度量背书的自修改。
5. **暂不做**：直接改 `ag.Prompt` 的自动进化、多 agent 档案树的完整版——等前面四步稳定后再评估。

## 6. 为什么这条路线成立

- **不碰权重**：全部进化发生在上下文层（skill/manifest/descriptors），DGM 改的是 Python 代码，
  copher 改的是自己的"提示词资产"——同一思想、更低风险。
- **每个环节都有现成挂点**：度量用 `internal/evals`，沙箱用 `subagent isolate`，守门用 workflow verify，
  复盘用压缩点 lessons 队列，确认用主 turn 应用。新增代码集中在计数器与 manifest 读取两处。
- **失败安全**：度量门挡住坏变更，档案树保证可回滚，红线保证用户始终在环上——
  这正是 DGM 论文强调 "All experiments were done with safety precautions" 的原因。
