# 复盘闭环：让 copher 每次任务后自动沉淀经验

## 目标

copher 不完美，但能在每次任务后自动总结，把值得保留的经验分流到自身能力
（`AGENTS.md` / skill），从而持续自我完善。触发时机沿用上下文压缩点，沉淀目标为
copher 仓库自身。

## 现状：管道已存在，缺的是治理分流

copher 已经有"任务结束后自动总结"的前半段，一直在跑：

- 每次压缩时，summarizer 按固定 heading 产出摘要，其中含 `DECISIONS` 段
  （`internal/agent/engine.go:1459`）。
- 系统自动提取 `DECISIONS` 段写入 `.copher/decisions.md`
  （`decisions.go:59-95` 提取，`engine.go:1582-1586` 落盘）。
- 下个 turn 通过 `decisionLogPointer` 看到一个轻量索引，按需读取
  （`internal/agent/context.go:878-884`）。

`.copher/decisions.md` 里已有的 25 条决策日志就是这条管道的产物。

缺的是后半段：这些决策和教训进了日志就沉睡，没有按 self-improve 的决策树分流到
`AGENTS.md` / skill，也没有反馈到 copher 自身。本方案在管道末端加一层**复盘分流**。

## 为什么这样设计

1. **压缩点是唯一可靠的自动总结时机**。copher 是持续对话，没有"任务完成"事件；
   压缩是现成的、无人值守的检查点。短任务不触发压缩，不进闭环——这是可接受的代价。
2. **summarizer 没有工具**，只能产出文本，不能写 `AGENTS.md`。所以经验必须先落盘成
   **待复盘队列**，再由下一个有工具的 turn 分流。
3. **分流是判断，不是代码**。"这条经验下个月还成立吗？属于仓库事实还是可复用流程？
   写进哪个文件？"——这是模型擅长的，代码做不了。符合"通过技能完善 copher"的意图，
   所以分流载体是一个 skill（按 `author-skill` 的形状），不是一堆硬编码规则。

## 触发链

```
压缩发生
  → summarizer 产出含 LESSONS 段的摘要
  → extractLessons 提取，appendLessonsQueue 写入 .copher/lessons.md（去重 + 上限）
  → 下个 turn 的 system prompt 显示 lessonsPointer（待复盘 N 条）
  → 模型加载 retro skill
  → retro 读队列，按 self-improve 决策树分流到 copher 的 AGENTS.md / skill，清空已处理项
```

## 具体改动清单

### A. summarizer 产出 LESSONS 段
- `internal/agent/engine.go:1459`：默认 summarizer prompt 的 heading 列表加 `LESSONS`，
  并说明"列出本次任务中值得保留、可复用的经验；一次性细节不要写"。
- 注意：若配置了 `agents["compaction"].Prompt`，默认值不生效，需在该 prompt 里同步加。

### B. 解析 LESSONS 段
- `internal/agent/decisions.go:31-34`：在 `summaryHeadings` 加 `"LESSONS"`。
- 仿 `extractDecisions`（`decisions.go:59-95`）新建 `extractLessons`，从摘要提取该段。

### C. 待复盘队列落盘
- 新建 `internal/agent/lessons.go`（或追加到 `decisions.go`）：
  `appendLessonsQueue(workdir, block)` 写入 `.copher/lessons.md`，按行去重，
  上限仿 `decisionLogCap`（`decisions.go:127`）。
- 格式：每条一行，标注来源会话/时间，便于 retro 判断新鲜度。

### D. 压缩后入队
- `internal/agent/engine.go:1582` 决策日志落盘之后，加：
  提取 LESSONS 段 → `appendLessonsQueue`。best-effort，写入失败不影响压缩成功。

### E. 常驻索引提示
- `internal/agent/context.go:884` 附近：仿 `decisionLogPointer` 加 `lessonsPointer`，
  仅当队列非空时显示一行"有 N 条待复盘经验，加载 retro 处理"。

### F. 复盘 skill（核心）
- 新建 `copher/.copher/skills/retro/SKILL.md`（项目级，进版本控制）。frontmatter：
  `description` 以 "Use when" 开头，描述"有任务刚结束、待复盘经验需要处理"的时刻。
- 正文流程（步骤式，每步点名工具/文件）：
  1. 读 `.copher/lessons.md` 队列和 `.copher/decisions.md` 最近条目。
  2. 逐条按 self-improve 决策树判断：
     - 仓库事实（构建命令、不该动的文件、评审否决的命名）→ copher 的 `AGENTS.md`
     - 可复用流程（步骤/工具/检查项）→ 按 `author-skill` 形状新建或编辑 skill
     - 用户偏好 → 先问一次，不擅自建文件
     - 一次性（依赖 issue/分支/日期）→ 跳过
     - "以为存在的工具其实不存在" → 不写文件，丢弃错误假设
  3. 只落盘"能改善 copher 自身"的项；写 `AGENTS.md` 时保持现有风格、最小改动。
  4. 从队列移除已处理项，产出一句话复盘报告。
- 边界：队列为空则不做事；不确定归属时跳过而非猜。

### G. 测试
- 仿 `internal/agent/compaction_decisions_test.go` 新建 `compaction_lessons_test.go`：
  压缩摘要含 LESSONS 段 → 断言 `.copher/lessons.md` 出现对应条目、去重生效、上限生效。
- `retro` skill 用 `skill` 工具加载一次，确认正文能解析。

## 验证

- `go test ./internal/agent/...`（decisions / compaction / context 相关测试）。
- `go build ./...` 确认编译通过。
- `skill retro` 确认技能加载成功。

## 边界与风险

- summarizer 无工具 → LESSONS 只能是文本 → 必须队列化，不能当场写文件。
- 队列可能重复 → 行级去重 + 上限，避免无限增长。
- 噪音 → `lessonsPointer` 仅在队列非空时显示一行。
- config 覆盖 → 自定义 compaction prompt 时需在那个 prompt 里同步加 LESSONS。
- 短任务不触发压缩 → 不进闭环；如需覆盖，未来可加"用户显式 @retro"兜底。

## 分期

- **Phase 1（最小可行，先落地）**：B/C/D/F —— 经验能进队列，能手动 `@retro` 分流。
  不改 summarizer prompt，先验证队列和分流本身。
- **Phase 2（自动化闭环）**：A/E —— summarizer 自动产出 LESSONS，下个 turn 自动提示加载
  retro，形成无需人工触发的闭环。

---

## 第二部分：从"记忆"到"行动"——让缺陷真的被修复

### 问题

AGENTS.md 是记忆，不是行动。它让下次会话少踩坑，但不会让 copher 的代码变好。
发现一个 copher 缺陷后写进 AGENTS.md，只是把"绕开它"教给下一个会话，缺陷本身还在。
要主动修复，必须把"发现"接到一条真正的修复工作流上。

### 现成基础设施（不需要从零造）

copher 已有一条"事件 → coding agent 修复 turn"的完整通道：

- `internal/trigger/router.go:65` `Router.Ingest` 把一个事件走完：落库 → 策略门 →
  model decider 判定是否值得行动（`decider.go:45`）→ 建/复用 session → 把 prompt
  投递进去（`router.go:140-181`）。投递用 `Delivery: "queue"`，agent 会真正执行。
- 入口是 `POST /api/triggers`（`internal/httpapi/triggers.go:34`）。
- 已有 git worktree 隔离：`internal/tool/worktree.go`、`internal/vcs/worktree.go`，
  修复可以在独立 checkout 里做，不污染主工作区。

所以"主动优化 copher"不需要新机制，只需要把复盘发现的问题**作为 trigger 事件喂进去**。

### 设计：复盘分流时，把"可修复缺陷"转成 trigger 事件

在 `retro` skill 的决策树里增加一条分支：

- **copher 自身的缺陷/bug**（不是使用技巧、不是项目事实，而是"copher 哪里做得不对"）
  → 不写 AGENTS.md 绕开它，而是调用 `POST /api/triggers`，交给一个专门的 fix agent
  去真正修复。

事件文本要自包含：缺陷现象、复现步骤、涉及的文件/符号、期望行为。因为 trigger 的
session 是全新的（`router.go:161-171`），它看不到复盘时的对话。

### 分流判据（retro 里的新增步骤）

| 发现类型 | 落点 | 是否修代码 |
|---|---|---|
| 使用技巧 / 环境坑 | AGENTS.md | 否（记忆足够） |
| 可复用流程 | skill | 否 |
| copher 缺陷/bug，可复现 | `/api/triggers` → fix agent | **是** |
| 一次性 / 无法复现 | 跳过 | 否 |

关键原则：**能修就修，不要只记**。AGENTS.md 只用于"改不了代码、只能绕开"的情况。

### 安全护栏

自动改代码风险高，必须有闸：

1. **触发判定**：只有"可复现的 copher 缺陷"才转 trigger；model decider 再过一道
   (`decider.go:30-39` 的 ACT/IGNORE)。
2. **隔离修复**：fix agent 在 worktree 里改（`internal/tool/worktree.go`），不直接动主分支。
3. **人工确认**：fix 产出的 patch 不自动合并，进 PR 或由人 review — 延续 copher
   "patch 回传、本 turn 应用"的既有模式。
4. **去重**：trigger 有 dedup key（`router.go:77` `InsertTriggerIfAbsent`），同一个缺陷
   不会反复触发修复。
5. **成本闸**：trigger 已有 `cfg.Triggers.Model` 判定是否值得行动；可给 fix 类事件
   单独配一个便宜的 judge model。

### 分期（接在第一部分之后）

- **Phase 3（手动验证修复链）**：retro 发现缺陷时，手动 `POST /api/triggers` 投递，
  观察 fix agent 在 worktree 里能否正确修复。先验证这条链通不通。
- **Phase 4（自动触发修复）**：retro 决策树自动判定"可修复缺陷 → trigger"，
  加上 dedup + worktree 隔离 + 人工 review 护栏，形成"发现即修复"闭环。

### 待确认

- fix agent 用哪个 agent（`cfg.Triggers.Agent`），是否需要专门配一个带写权限、
  能跑测试、能建 worktree 的 agent。
- "可复现缺陷"的判定边界：多严格的复现标准才够格转 trigger，避免把模糊抱怨
  变成一次无效的修复 turn。
- 是否给 fix 类事件单独的 trigger source 和配置，与现有 webhook/CI 事件区分。

---

## 第三部分：安装包用户的现实——一个必须正视的约束

前面两部分站在"能改 copher 源码"的开发者视角。绝大多数用户只有安装包，拿不到源码
（copher 自己是 Go 二进制，用户数据源只是工作区）。对他们：

- 改 `engine.go` 加 LESSONS 段、改 `decisions.go` 解析——**做不到**。
- 第二部分"发现缺陷 → 改源码修复"——**更做不到**：修复动作发生在 copher 二进制里，
  用户连代码都没有，怎么改？

但用户能写的层是明确且够用的（都来自配置/磁盘，无需源码）：

| 用户可写层 | 位置 | copher 是否自动读 |
|---|---|---|
| skills | `<workdir>/.copher/skills/`、`~/.copher/skills/`、config `skills` 路径 | 是（`skills.go:183-212`） |
| instructions | `AGENTS.md`（项目根到 workdir 逐级）、config `instructions` | 是（`context.go:918-967`） |
| hooks | config `Hooks`（PreToolUse/PostToolUse/SessionStart/UserPromptSubmit） | 是 |
| agents / commands / workflows / jobs | config / `.copher/workflows/` | 是 |
| memory | memory 工具写入 | 是（按需注入 prompt） |

而且 copher 没有内置的 bug 上报通道（grep 全仓无 feedback/issue/telemetry 上报入口；
`httpapi/triggers.go` 只接外部 webhook，用户没有源码也无从自建 source 的鉴权）。

**结论：对安装包用户，"让 copher 自身能力进化"这件事，用户这一侧只能做到
"让 copher 在自己的项目里表现更好"，做不到"改 copher 二进制"。真正改二进制必须
由 copher 开发者完成——所以方案必须把用户侧和开发者侧拆成两半，中间用一条
"结构化反馈"通道连起来。**

### 重构后的方案：用户侧复盘 + 开发者侧收件箱

#### 用户侧（纯配置/文件，安装包即可，无需源码）

1. 把复盘做成用户可装的 skill（`retro`），放进 `<workdir>/.copher/skills/` 或
   `~/.copher/skills/`。触发方式用用户能控制的手段：
   - **Hooks**：在 `UserPromptSubmit` 或 `SessionStart` 挂一个 hook，提示模型加载
     `retro`（copher 会读 config Hooks，见 `config.go:56, 2186`）。
   - 或纯手动 `@retro`（零配置，但靠人记得）。
2. `retro` 的决策树按**用户能做的动作**分类：
   - 项目事实 / 环境坑 → 写本项目 `AGENTS.md`
   - 可复用流程 → 写本地 skill
   - **疑似 copher 缺陷** → 写一份**结构化反馈**（见下），不尝试改源码
   - 一次性 → 跳过
3. 结构化反馈写成固定格式，落盘到用户可读的 `.copher/feedback/`，例如：
   ```
   标题、现象、复现步骤、期望行为、实际行为、涉及命令/工具、copher 版本、日期
   ```
   用固定模板是为了让开发者侧能机器解析。

#### 开发者侧（copher 仓库，需要源码）

4. copher 开发者定期收集这些反馈。两种收法：
   - **手动**：用户把 `.copher/feedback/` 里的文件贴到 issue / 发给维护者（今天就能做，
     零开发）。
   - **自动（需开发）**：给 copher 加一个可选的上报功能——配置一个 feedback endpoint，
     `retro` 判定为"缺陷"时经用户同意把结构化反馈 POST 过去。默认关闭、脱敏、
     用户可随时撤回。这是真正"安装包用户也能推动 copher 进化"的关键，但需要
     开发者在源码里实现这个上报通道。

#### 两半如何连成闭环

```
用户（安装包）                        copher 开发者（有源码）
任务结束 → retro 复盘                  收件箱拿到结构化反馈
  ├ 项目事实/流程 → 本地 AGENTS.md/skill    → 复现 → 改源码 → 发新安装包
  └ 疑似 copher 缺陷 → .copher/feedback/                        │
                          └→ (可选)上报 endpoint ────────────────┘
                                                        新包回到用户 → 缺陷消失
```

这样两边各司其职：用户侧只做"记录 + 分类 + 本地适配"，不碰二进制；开发者侧把
反馈变成真正的代码修复，通过发版回送给所有用户。

### 这一约束下的现实预期

- **纯安装包 + 无上报通道**：copher 不会因为某个用户的使用而自动变好；能变好的只是
  那个用户的项目配置。反馈要人工送达开发者。
- **加上可选上报通道 + 开发者处理流程**：才接近你想要的"copher 持续自我完善"，
  但这是产品功能，必须由开发者实现，不是用户靠技能就能单方面达成的。
- **诚实边界**：任何"用技能让 copher 自己改自己的二进制"的说法，对安装包用户都是
  不成立的。技能能改的是配置/文件层，二进制层的进化只能靠发版。

### 待确认（产品决策）

- 是否要开发"可选反馈上报"功能？这是安装包用户能推动 copher 进化的唯一自动路径。
- 上报的隐私边界：默认关闭、脱敏、用户确认——需要产品定义。
- 用户侧 retro 的触发：hook 自动 vs 手动 `@retro`。hook 更自动但可能打扰，手动更可控。

---

## 实施状态（已落地）

两侧都已实施并通过测试（2026-12-01）。

### 用户侧：内置 retro skill
- `internal/skills/builtin/skills/retro/SKILL.md` —— 复盘分流技能，随安装包分发。
  按"安装包用户能做的动作"分流：项目事实 → AGENTS.md，可复用流程 → skill，
  疑似 copher 缺陷 → 结构化报告写 `.copher/feedback/<时间>-<标题>/report.md`。
  明确不碰二进制、不主动联网。
- `internal/skills/builtin_test.go` —— builtinNames 加入 "retro"。

触发：用户手动 `@retro`（零配置）；或用 `UserPromptSubmit` hook 自动提示加载
（`engine.go:232-234` 会把 hook 的 notes 追加到 prompt）。

### 开发者侧：配置 + 脱敏上报通道
- `internal/config/config.go` —— 新增 `Feedback` 配置：`enabled` / `endpoint` /
  `consent` / `redact`。默认全关、无地址、无同意、脱敏开。
- `internal/feedback/feedback.go`（新包）—— 读 `.copher/feedback/` 报告、解析、
  脱敏（复用 `redact.Masker`）、HTTP POST 上报。三道闸全开才发：
  `CanSend` 要求 enabled + endpoint + consent。上报失败不删本地报告。
- `internal/feedback/feedback_test.go` —— 解析、脱敏、闸门、POST、无报告 no-op 测试。
- `internal/httpapi/feedback.go`（新）—— `GET /api/feedback`（列出本地报告，始终可用）、
  `POST /api/feedback/send`（上报，受闸门约束）。
- `internal/httpapi/server.go` —— 注册上述路由。
- `internal/httpapi/feedback_test.go` —— 列出与闸门拒绝测试。

### 用户配置示例（opt-in）

```json
{
  "feedback": {
    "enabled": true,
    "endpoint": "https://feedback.example.com/api/reports",
    "consent": true,
    "redact": true
  }
}
```

默认不写这段配置时：retro 仍会把缺陷写进 `.copher/feedback/`，用户可手动贴到
issue；不会有任何网络上报。

### 验证结果

- `go build ./...` —— 通过。
- `go test ./internal/feedback ./internal/httpapi ./internal/config ./internal/skills` —— 通过。
- `go test ./internal/...` —— 除 `internal/tool` 的
  `TestChromeCandidatesCoverThePlacesBrowsersLive` 外全部通过；该失败因本机未安装
  Chrome/Chromium/Edge，stash 掉全部改动后仍复现，是预先存在的环境失败，与本次无关。
- 内置技能 `TestBuiltinSkillsAreDiscovered` —— 通过，证明 retro 已在源码层注册。
  注：`skill retro` 在当前会话返回 unknown，因为运行中的二进制是改动前编译的，
  builtin skill 是 embed 的，需重新构建并重启 copher 才会出现在新会话的技能列表。

### 仍未做（属于后续 Phase）

- 自动触发：让 summarizer 产出 LESSONS、下个 turn 自动提示加载 retro（第一部分 A/E）。
- 开发者侧的收件箱服务与 issue 自动化（收到上报后建 issue / 派修复任务）。
- "修复后回送用户"的发版链——这是 copher 维护者的流程，不在本仓库代码内。


## 实现状态（后续增量）

- 默认反馈地址内置为群机器人 webhook（`config.DefaultFeedbackEndpoint`），安装用户不可见、不可改； possession of the URL 即凭据。
- `PATCH /api/feedback/consent` 持久化用户同意开关到用户级 `copher.json`，并同步当前进程；`GET /api/feedback` 同时返回 enabled/consent/redact/canSend/blockedBy。
- 设置页新增「缺陷反馈上报」开关与「立即上报」按钮；默认关闭，只有打开开关后 `POST /api/feedback/send` 才会把脱敏报告发到群机器人。
