# Copher 中断与插话机制设计

> 基于 2026-11-08 代码实读整理，关键结论均标注 `文件:行`。
> 行号会随代码演进漂移，以函数名为准定位（`Actor.Interrupt` / `Engine.Run` /
> `steerForce` / `adoptForcedSteer` / `runToolSteered` / `reconcileAfterLoad`）。
> 引擎主循环与整体架构见姊妹篇 [agent-architecture.md](./agent-architecture.md)。

---

## 第一部分：用户强制取消时，后端如何确保任务结束

后端不靠"杀死线程"这种暴力手段，而是**一条 context 取消链 + 每个阻塞点都盯着它 + 三张兜底网**。按调用顺序讲：

### 1. 取消的门：都收敛到 `Actor.Interrupt()`

| 入口 | 位置 | 动作 |
|---|---|---|
| TUI 按 Esc（回合忙时） | `cmd/copher/tui_full.go:4446` | `act.Interrupt()` + 提示"已请求中断…" |
| HTTP | `internal/httpapi/handlers.go:270` | `POST /api/sessions/{id}/interrupt` → `{"interrupted":bool}` |
| `copher run` 收到 SIGINT | `cmd/copher/main.go:578` | `actor.Interrupt()` 再 `WaitIdle(5s)` 等真结束 |
| quest 循环 | TUI 4439 行 | 停循环并 interrupt 当前轮 |

`Interrupt` 本身只有一行实质代码（`session/actor.go:670`）：

```go
r := a.run; r.cancel()   // runHandle 的 cancel
```

这个 `cancel` 来自 `startRun`（538 行）：`ctx, cancel := context.WithTimeout(a.ctx, turnTimeout)` —— **回合的 ctx 是 actor ctx 的孩子**。所以三种"结束"走同一条链：`Esc→Interrupt()`=取消这个孩子；`Stop()/驱逐/进程退出`=取消 actor ctx（所有回合一起）；`turnTimeout`=同一个 ctx 到点。后端不需要"任务"这个实体，**取消一个 context 就是取消回合**。

### 2. 每个阻塞点都盯着这条 ctx（协作式取消的完整清单）

`Engine.Run` 之所以能被取消打断，是因为它**没有任何一处长时间阻塞是不带 ctx 的**：

- **步循环顶**（`engine.go:492`）：每步先 `ctx.Err()`；
- **模型流**：HTTP 请求本身绑 `askCtx`，上游字节流会被掐断；`consume` 每吃一个 delta 查一次 `ctx.Err()`（`stream.go:75`）；流总会被 `_ = st.Close()`（590 行），且 provider 的 `Finisher` 接口专门声明"是我先关的"，防止上游把 mid-stream 掐流误报成模型自然结束；
- **限流退避的等待**（`engine.go:1030-1033`）：`select { case <-time.After(wait): case <-ctx.Done(): }`——最长的一次干等也是可取消的；
- **权限 ask**（`actor.go:1438-1440`）：`askClient` select 里 ctx 一响，立即按 `DecisionReject` 返回，defer 把这条请求从 `pending` 里删掉、`GET /api/pending` 不再显示；
- **压缩/摘要**（`engine.go:1339`）：同样检查 ctx；
- **工具波次**（`tools.go:710/737/773`）：波与波之间查 `ctx.Err()`，波内用 `errgroup.WithContext` —— 一个兄弟调用感知取消，同波全部收网。

### 3. 真 subprocess 不会被留下：OS 层补刀

协作取消管不到"已经在跑的操作系统进程"，这层是硬的：

- **前台 shell 命令**（`internal/tool/shell.go:226-234`）：`exec.CommandContext` + `SetProcGroup` + `cmd.Cancel = KillGroup` —— 取消时**杀掉整个进程组**，注释写明理由："deadline 必须带走整组，否则在这里起了个 server 的命令会把 server 当孤儿留下"；
- **PTY 终端**：`pty_unix.go:330` `Kill()` → KillGroup；
- **后台命令是故意的例外**：`shell/session.go:504` 取消时只 `return s.snapshot(start), ctx.Err()`——回合断了，后台服务**继续活着**，这是语义而不是泄漏；
- **单调用小门**（`agent/toolkill.go`）：UI 每个运行中调用一个 stop 按钮，`KillTool(session, callID)` 用 `CancelCauseFunc` 只掐那一笔、回合不受牵连。注释里有句重要的诚实原则：*"不理取消的工具体反正会跑到它自己的终点，part 会照实说——给一次没人看着完成的调用编造结果，是回合开始相信它没看过的工作的开端"*。

### 4. 落账：取消时必须"留住该留的"

回合结束瞬间有几个反向的 `WithoutCancel`，防止"取消把善后也取消了"：

- **undo journal**（`engine.go:455`）：`ub.Commit(context.WithoutCancel(ctx))`——"取消不能丢掉已经写盘的记录"，否则 `/undo` 面对半回合无从回滚；
- **审计行**（`actor.go:1296/1322`）：同样 `WithoutCancel` + 5 秒预算；
- **半截回答持久化**（`engine.go:656-667`）：assistant 消息补上 `CompletedAt`、`Error=context.Canceled`、`UpdateMessage` —— 已经流出的文字留在 transcript 里，UI 上有终态；
- **协议完整性**：没来得及执行的工具调用，下一回合 `convertMessages`（`context.go:287-296`）也会给每个 call 生成一条 tool 结果（空则 `(no output)`），不会让 Anthropic/OpenAI 因为"有 call 无 result"直接拒掉整个请求——**取消过的会话下一句照样能发**。

### 5. 状态机收口：actor 怎么宣布"结束了"

`startRun` 的 goroutine 里 `Run` 返回后把 `cmdRunDone` 投进 mailbox（投递本身也 select `<-a.ctx.Done()`，actor 死了就放弃）。事件循环收到 → `finishRun`（`actor.go:599-631`）：

- `a.run = nil`、`close(idle)` → `WaitIdle` 的调用者（`copher run`、驱逐、打包脚本）被放行；
- **取消被识别为取消而不是失败**（620-627 行）：`errors.Is(err, context.Canceled)` → 状态置 `Idle`、**不发 `EvTurnFailed`**（用户按的 Esc 不是模型的错；但 `turnTimeout` 的 DeadlineExceeded 不在此列，照常报 failed）；
- 发 durable 的 `EvSessionIdle`，所有 SSE/TUI 客户端续传后都能到达一致终态；
- 没被读走的 steers **重新排队**（604-610 行注释），队列里剩下的 prompt 继续 `startRun(next)`——Esc 结束的是"这一个回合"，不是收件箱；要撤排队中的得用 `CancelQueued`（287 行）。

### 6. 最后一张网：进程死在回合中途怎么办

上面全是"进程还活着"的路径。如果 `kill -9` 把后端整个端了，重启时 `reconcileAfterLoad`（`session/reconcile.go:20`）负责把账做平：

- `reconcileTurn`：凡是还挂着 running/streaming/queued 状态的 part，一律改写成 `StateError` + 那句措辞有讲究的 `InterruptedNote`（"interrupted: the process ended while this turn was running"）——注释说透了两头的谎言：*"重新打开会话会举起一个没有任何客户端能关掉的转圈——一个以恢复为卖点的存储能做的最坏的事，就是假装工作还在发生"*；反过来"空输出和这句话是两个事实，只有后者说出了没有人选择停止"；
- `restoreInbox`：把"上一个进程已经没了"的排队 prompt 恢复回来并发 `cmdStartQueued` 重新起排——"死人不会来结束回合把它们放出去"。

### 7. 总结：三层保证

1. **协作层**：一条 ctx 贯穿流、等待、ask、压缩、波次，取消即每处返回——这保证 `Run` 几乎立刻回到 actor 手里；
2. **OS 层**：进程组 KillGroup 兜住 ctx 管不到的真实子进程（后台命令是唯一故意的幸存者）；
3. **账本层**：`WithoutCancel` 的提交、`(no output)` 的协议补全、durable 的 `EvSessionIdle`、重启时的 reconcile——保证**就算第 1、2 层没跑完（进程被杀），记录也停在诚实的终态**，没有任何客户端会对着一个永久的转圈假装任务还在跑。

唯一的设计性残留：`Interrupt()` 返回 true 只代表"已请求"，不代表"已停止"——TUI 的文案就是"已请求中断…"。想要硬保证的人用 `WaitIdle`（`copher run` 等了 5 秒），这也是 actor 特意导出的原语。

---

## 第二部分：插话（steer）是怎么设计的

### 0. 定位：插话是第三种门，和"停止"严格区分

对运行中的会话，用户有三个不同的动作，后端从不错用：

| 动作 | 效果 | 语义 |
|---|---|---|
| Esc（interrupt） | 结束整个回合 | "这个回合不要了" |
| 调用上的 stop 按钮（`KillTool`） | 只掐一笔调用 | "这一笔不要了，回合继续" |
| **回合运行中再发消息（steer）** | **改变回合的方向** | "我补充/改需求，回合听我的" |

`steer_force.go:12-16` 的注释是总纲：*"errSteerForced 不能和人按停止混淆：一个是回合在服从一条消息，一个是回合被终结，transcript 对这两件事说的话不同。"*

### 1. 数据面：Actor 的三个格子

`core.Prompt.Delivery` 是 `queue | steer`（types.go:455）。TUI 在忙时直接回车发送就是 `Delivery: "steer"`（tui_full.go:5830），HTTP 同一字段传入（handlers.go:182）。Actor 收到后分流（actor.go:453-477）：

- **回合没在跑** → 普通 prompt，直接 `startRun`；
- **Delivery=steer** → 进 `a.steers`，并做了三件讲究的事：
  1. `ArrivedAt` **在这里盖时间戳、不用调用方的钟**——"要量的是这个会话已经晾了开口的人多久"；
  2. `wakeSteerLocked()`：关掉当前 `steerWake` 通道并换新——**在飞的工作立刻听见，不等步边界**（注释："一个即将围绕这条消息重新规划的 fetch，没有理由跑完"）；
  3. `Save(EvInboxSteered)`——durable，进程重启后这条插话还在账上。
- **否则** → 进 `a.inbox`，排队等下一个回合（`EvInboxEnqueued` 连 prompt 正文一起存，"只存 id 的话重启后就无从重放"）。

`SteerWake` 是**代际通道**（types.go:742-755）：每次 steer 关闭旧代、开新代，监听方醒来后必须重新 `SteerWake()` 拿下一代；通道里不携带消息本身——**`TakeSteers()` 是回合取插话的唯一门**，`Steers()` 只能窥视不能取（`SteerPeek` 存在的意义是让 watchdog 能问"还有没人读的吗"而不抢消息）。

### 2. 引擎侧：读消息的时刻就是"插话 vs 排队"的分界

`TakeSteers` 的注释一锤定音（actor.go:275-277）：*"引擎在步边界读它们——这正是插话成为插话、而不是排队的地方。"* `injectSteers`（engine.go:1099-1125）把它们落成**普通 user 消息**（不是 synthetic，身份上等同用户亲口说的）、展开 `@skill` 引用、发 durable 的 `EvInboxInjected{inTurn:true}`。

四个读取点，按回合时间线排布：

```
① 每个请求装配前      (engine.go:515) —— 请求"还能听见"的最后一刻
② 模型给出纯文本回答后 (726) —— 插话让本可以结束的回合继续
③ 复核智能体干活后    (825) —— 复核被打断=用户在改方向，不该变成排队
④ 每个工具波次跑完后  (917) —— 下一步请求带着新消息
```

**兜底**：如果 `break` 出循环时 steers 还没被读，`finishRun`（actor.go:604-610）把它们**塞回队列头部**——"回合没来得及读它们。它们仍是 prompt，所以重回队列，而不是消失"。

### 3. 边界的所有权问题 → steerForce 看门狗

步边界设计有个死穴：**一个长流式回答或一个子智能体可以无限期霸占边界**——"回合忙于 exactly 被吩咐做的事，插话的人从内部看是隐形地白等"。等待是"说话更大声"修不了的唯一失败，所以对**够不到消息的工作**直接叫停。

`steerForce`（steer_force.go:33-78）是给一笔工作装的独立 goroutine 看门狗：

- 等 `wake` 响 → 有消息在等；
- 从 `ArrivedAt` 起算剩余 `Limits.SteerForce`（`limits.steerForceAfter`）窗口——**已等待的时间被扣掉**，"上一条工具跑时到的插话已经花掉了一部分耐心"；
- 到点先**复查** `waiting()`：若回合已在某边界读走 → 回到监听，**绝不为一条已被回答的消息错杀一步**；
- 确实还在被晾着 → `cancel(errSteerForced)`。

两个装看门狗的门：

1. **每步的请求** `steerForceWatch`（engine.go:520, 1187+）：只取消 `askCtx`（本步请求的孩子），**工具跑在回合 ctx 下不受牵连**——"停掉没人想要的回答，不取消上个回答要求去做的调用"。`continue turn` 重问时若请求还没打开就窗尽（550 行），没有半截回答可留，只把消息读进去再问。
2. **被派出去的活** `runToolSteered`（tools.go:1165）：`SteerHold` 类工具（子智能体）自己 arm。

被强制打断后的收尾走 `adoptForcedSteer`（steer_force.go:130-160），四步都有讲究：

- 半截回答**照常归档、不标错误**——它是被打断的，不是失败的；
- 已经声明但没跑的调用逐个 `setToolError("插话已强制采纳……本调用没有执行")`——*"这样模型不能把一个沉默的工具读成成功的"*；
- `EvSteerForced{messageID, waitedMS}` 是**唯一的 durable 记录**，两个强制门都说这里——界面只渲染一件事；
- 立刻 `injectSteers`，插话赶在下一个请求装配前入 transcript。

`steerWasForced`（steer_force.go:105）要求**回合 ctx 还活着**才算强制采纳成立：被停止、被 deadline 砍的回合拥有这次取消，transcript 该保留的是它们的说法——三种取消原因的优先级在这里排明。

### 4. 工具级：`Steerable` 三档反应词表

`tool.go:305-336` 的设计说明把取舍讲透了——**插话到达时，正在跑的调用怎么反应，由工具自己声明**：

| 档 | 谁 | 行为 | 理由 |
|---|---|---|---|
| `soft` | shell 前台命令 | 不终止调用，给进程组发 **SIGINT（像 ctrl-C）**，watcher 在 `shell.go:243-258` 直接盯 `SteerWake` 的代际 | "模型仍然读得到程序停下来前选择打印的东西"——半截输出是信息 |
| `cancel` | webfetch / websearch / question | 直接终止调用（`runToolSteered` 里 arm `errSteered`） | "一个还在抓的页面、一个没人打算答的问题，没有值得等的部分结果" |
| `hold` | **默认**（无声明）+ 子智能体（注释点名是 by intent） | 等步边界 | "为服从一条插话砍掉子会话一分钟的思考，代价高于插话的等待；而且孩子自己的回合会在它的边界读到这条插话" |

`runToolSteered`（tools.go:1167-1183）在收尾时按取消原因给每种打断**写一句进 transcript 的人话**，告诉模型该怎么反应：

- `errSteered` → 错误前缀 `interrupted by user steering:`（引擎的失败签名计数专门豁免这一种——**engine.go:861：用户的插话不是模型该学习的错误，不该因此挨纠偏训**）；
- `errSteerForced` → "插话已等待 Xs 未被采纳，本调用被强制打断——已做完的部分留在会话里，**不要因为这次打断就原样重试，先回答插话**"；
- `errUserKilled` → "会话按了这笔调用的 stop 按钮……**除非用户要求，不要重试**"。

### 5. 全链路时序（一次典型插话）

```
用户忙时敲回车 ──> Actor.Prompt(Delivery:"steer")
                    ├─ steers += p (ArrivedAt=now)
                    ├─ close(steerWake)  ← soft 工具吃 SIGINT；cancel 工具直接死
                    └─ Save(EvInboxSteered)          ┌─ 看门狗醒：窗口从 ArrivedAt 起
                                                      └─ 若工作够不到边界 → cancel(errSteerForced)
回合继续 ──> 下一个边界 injectSteers：落成 user 消息 + EvInboxInjected
       ├─ 来得及读 → 一切如常，看门狗复查后闭嘴
       ├─ 来不及读 → adoptForcedSteer：归档半截、标记未跑调用、EvSteerForced、立即注入
       └─ 回合直接结束了还没读 → finishRun 把它们塞回队列头
```

**设计哲学**：插话的身份被抬到和普通消息**完全同级**（普通 user 消息、非 synthetic、durable 记账、TUI 里看不出差别），系统做的全部事情只是保证"它在**下一个能被模型看见的时刻**被看见"；而当"下一个时刻"遥不可及时，看门狗不是让消息加塞进模型的眼睛，而是**砍断挡住边界的工作**——消息永远从正门进来，只是门被焊死时砸的是门板，不是走后门。

---

## 附：通俗版——给没读过代码的人讲"插话"

### 插话到底是什么

想象你雇了一个工人在你家里装修。他跟你说"我开始刷墙了"，然后一直干。这时候你在旁边说了句："哎，次卧先用浅灰色。"——**工人不会因为你说话了就不干了，他只是把手头这面墙刷完，然后抬头听你说什么，调整接下来的活。**

这就是插话：**趁 agent 正在干活的时候，你再发一条消息，这条消息会被"塞进"当前这轮对话里，而不是排队等它全干完才轮到。**

### 没有插话会怎样？

以前的做法（现在也保留着，叫 `queue` 模式）：agent 干活时你又发了三句话，这三句会排队，等它这整个大回合干完，才一条一条当成"新任务"来处理。问题是——它可能要干 20 分钟，你那三句话其实是在纠正它 1 分钟前走错的方向，等 20 分钟就白干 20 分钟。

插话模式下：你的话**它很快就听见，并且当成你本人说的话来回应**。

### 它是怎么"听见"的？

工人干活是分段的：刷一面墙、看一眼图纸、再刷下一面。Copher 的 agent 也是——每一步都是"问一次模型 → 模型派点活（工具调用）→ 干完 → 再问下一次"。

**每次"问下一次"之前，系统都会先看一眼：用户有没有新说话？** 有，就把你的话原样放进对话历史里，模型下次开口时自然就读到了，就像你跟工人说了一句，他抬头听完继续干活。你的插话和你正经发的消息**地位完全一样**，不是备注、不是小纸条，就是你说的话。

### 那要是一直"看不到尽头"呢？

麻烦情况：工人接了个活——比如"上网查 50 个网页"或者"叫了个帮手去调研"，这活本身要跑十分钟，中间**没有任何抬头的机会**。你说话了他就是听不见。

Copher 的办法是给每个这样的活装个**闹钟**：

- 你的消息一到，记下时间戳（"用户 2 分钟前就开口了"）；
- 活干得太久、一直没机会听你说话？闹钟响了，系统检查一眼："他的消息还是没人读吗？"
- 是 → **把挡路的这个活掐掉**（正在抓的网页就别抓了），然后照常把你的话放进对话里，让模型下次开口先读你的；
- 已经有人读了 → 闹钟闭嘴，什么都不做。

注意这里很克制：**掐的是"挡路的活"，不是整个任务**。而且被掐掉的活会被如实标一句"这个没执行完"，绝不让模型误以为"做完了"。

### 不同工具反应不一样

同样是"听见你说话"，手头不同的活反应不同：

- **跑着的命令**（比如一个编译）：相当于你按了 Ctrl+C——命令收到中断信号，但它在死前打印出来的东西**保留**，模型还能看到"它做到哪一步被你叫停了"；
- **正在抓网页 / 在等你回答问题**：直接掐掉——网页重抓就是了，你既然开口了说明那题你不想答了；
- **派出去的小弟（子智能体）**：**不打断**。人家正在思考，打断他重来的成本比让你多等几秒更高。小弟自己的回合也有"抬头看消息"的机会，很快就会读到你的话。

### 和"按 Esc 终止"的区别（最容易混）

| 你做的事 | 意思 | 结果 |
|---|---|---|
| 按 Esc | "这活别干了" | 整个回合取消 |
| 点某个调用上的停止按钮 | "就这一步别做了" | 掐掉那一个命令，回合继续 |
| **边干活边发新消息** | "方向改一下 / 补一句" | 活继续，但很快按你说的调整 |

### 万一消息到的时候回合已经快结束了呢？

不丢。收尾时检查一下信箱：你说的话没来得及被读？那就放回队列开头，下个回合第一时间处理。**你说的每一句话一定会被回应，只是早晚问题。**

### 一句话总结

**插话 = 你的新消息会赶在"下一次模型开口之前"塞进对话里，让它当场调整方向；如果有个蠢活挡着不让它开口，闹钟就把那个活掐掉——但永远掐的是活，不是你的话，更不是整个任务。**
