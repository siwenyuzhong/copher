# SDD 文章总结 × copher 设计对比

> 对象文章：《搞懂什么是 SDD：Vibe Coding 进阶必看》（艾笑，微信公众号，2026-11-13，
> https://mp.weixin.qq.com/s/SR1KMfFRKRpG-qo5naoI2A ）。
> 本文先总结文章，再逐条对照 copher 的实际设计；copher 侧结论标注 `文件:行`，
> 行号会随代码漂移，以仓库现状为准。

---

## 一、文章总结

**核心论点**：Vibe Coding 能把模糊想法快速变成能演示的第一版，但持续迭代会失控——
需求互相打架、改一处崩三处、AI 说"完成"却无从核对、没人敢接手。解法是 SDD
（Spec-Driven Development，规格驱动开发）。

**三条核心理念**：

1. **设计走在前面**——先用自然语言把规格写清楚，规格是唯一真理来源；
2. **一切自动生成**——代码、测试、技术文档全部由 AI 依据规格产出；
3. **文档永不过期**——只维护规格文件，改规格后代码、测试、文档自动跟着更新。

**四个环节**：`Spec → Plan → Tasks → 实现 → Verify`

| 环节 | 核心问题 |
| --- | --- |
| Spec | 系统必须如何表现，受哪些约束，怎样验收 |
| Plan | 按什么顺序落地，影响哪些文件和接口 |
| Tasks | 这一步具体改什么，完成条件是什么 |
| Verify | 实际结果是否满足规格，有什么证据 |

外加 **Traceability**：每条验收条件（AC）都能沿
"Spec 规则 → Plan/Task 动作 → Test → Evidence 证据"追下去。
文章用火车票候补案例走完全链，反复强调**"完成必须拿出证据"**——
"支付成功"不等于"出票成功"；且范围确认与风险取舍这类人工确认不能被机器替代。

**落地形态**：作者将其做成 aef-sdd Skill（workflows + templates +
scripts/check_sdd.py 检查结构、覆盖与证据），对标 Spec Kit、OpenSpec。

---

## 二、相似点

| SDD 概念 | copher 对应物 |
| --- | --- |
| Verify：完成要有证据 | `docs/verification-plan.md:1-4`：每条主张给出"主张 → 工具 → 环境 → 通过标准"，README 诚实列出"代码级完成、未经运行验证"的欠账清单 |
| 验收条件核对 | 回合出口收尾判定链含**验证门 → 复核智能体**（`docs/agent-architecture.md:51`）；`internal/agent/review*.go` fail 时 findings 回灌回合且只回灌一次（`docs/verification-plan.md:14`） |
| Spec 驱动跨回合推进 | `copher quest -spec .copher/spec.jsonc`（`cmd/copher/main.go:698`）外循环：judge 每轮重跑验收命令、只认退出码与 ledger 证据（`internal/quest/judge.go:24`） |
| Tasks 要有完成条件 | quest 的 acceptance commands 即"怎么算完成"的可执行版；验收不通过就不收敛 |
| Traceability | durable 事件带全局 seq 落库、断线续传（`docs/agent-architecture.md:22,29`）；`permission.requested/replied` 持久事件 + `/api/audit` 作审计数据源（`docs/verification-plan.md:13`） |
| 结构可检查 | aef-sdd 用 `check_sdd.py` 查文档结构/覆盖；copher 用 `cmd/docscheck` 对照源码验证文档中的代码级数字，防漂移 |

## 三、关键差异

1. **位置相反：方法论 vs 执行引擎。** SDD 是"规格在前"的方法：人写规格、AI 重生成
   代码；copher 不生成也不维护规格——`.copher/spec.jsonc` 是它的**输入**。
   aef-sdd 负责链条前端（Spec→Plan），copher 负责末端（Tasks→Verify），是互补的
   上下游，不是同类产品。

2. **验收标准形态：叙述性 AC vs 可执行命令。** 文章六条 AC 是给人核对的自然语言；
   copher 的 acceptance 是 `exit 0` 才算过的命令，还带 sandbox 网络闸门与防克隆
   提权的信任边界（`internal/quest/judge_test.go:120`）。更严格，但表达力受限于
   "命令写得出来"。

3. **真理来源方向相反。** 文章："规格是唯一要人维护的东西"；copher 的文档自称
   "基于代码实读整理，行号会漂移"（`docs/agent-architecture.md:3-4`）——代码与会话
   是事实来源，文档追着代码走；没有"改规格自动重生成实现"，只有"spec 不达标
   就再跑一轮"。

4. **人工确认的落点不同。** 文章把人放在文档评审点（Review Contract、Open
   Questions）；copher 把人嵌进运行时：权限审批挂起不占并发槽
   （`docs/agent-architecture.md:27`）、计划审批、`-yolo`/`-non-interactive` 明确
   标注为无人值守例外（`cmd/copher/main.go:569,281`）。理念一致（关键决定留给人），
   粒度不同（工具调用级 vs 文档级）。

5. **Protected Behaviors 兜底方式不同。** 文章用 Spec 的"保留行为"区块约束 AI
   别改坏旧功能；copher 用 git 快照/undo、sandbox、危险命令对抗语料
   （`docs/verification-plan.md:8`）在运行时强制——不靠 AI 读规格自觉，靠边界拦。

## 四、一句话

文章教人"把需求写成机器可核对的规格再动手"；copher 是"拿到这样的规格之后，
能无人值守把它做完的那台机器"。`copher quest` + `.copher/spec.jsonc` 正是 SDD
链条最后一环的自动化实现，而"证据第一、规格只是输入"是两者最本质的分歧。
