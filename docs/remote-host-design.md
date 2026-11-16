# 远程服务器操作：设计改动点清单

把「大模型 SSH 到服务器执行命令」做成一等能力：危险操作先确认、全部留痕、终端页实时可见。

## 0. 结论：已有的 vs 要新增的

现有代码已经覆盖了这个需求的大半，**不需要新建一条远程执行通道**：

| 需求 | 已存在 | 位置 |
| --- | --- | --- |
| 危险命令先问人 | `ModeAsks`：一切变更动作 Ask，只读白名单放行 | `internal/policy/policy.go` |
| 黑名单兜底 | 配置里的 `policies` 硬 deny（`bypassPermissions` 压不住它；危险命令的 Ask 层则会被那一档代答） | `internal/policy/policy.go` |
| 弹窗确认链路 | `newRequest` → `askClient` → `ReplyPermission`，事件 `EvPermissionRequested/Replied` | `internal/session/actor.go:1225,1239,810` |
| 留痕 | `audit` 表 + `SaveAudit/ListAudit/DeleteAuditBefore` | `internal/store/audit.go`、`sqlite.go:130` |
| PTY 与字节流 | `ring`（绝对 offset + `dropped`）、`Terminals`（按 scope 持有） | `internal/shell/ring.go`、`terminals.go` |
| 模型驱动交互终端 | `terminal` 工具：spawn/send/snapshot/read/resize/wait/kill/list | `internal/tool/terminal.go` |
| 实时推流到浏览器 | WS `/api/terminals/{id}/attach`，60ms pump / 32KB chunk；`?scope=` 可观看 agent 的终端 | `internal/httpapi/terminals.go:37,50` |
| 前端终端 | xterm.js + fit addon | `web/src/components/panels/TerminalPanel.tsx` |
| 人打断 agent | `Steerable` / `SteerCancel` | `internal/tool/interact.go:27` |
| 凭证存储 | macOS Keychain（`security` CLI），含 headless 降级 | `internal/secret/keychain_darwin.go` |

新增工作集中在五处：**host 成为数据模型的一等维度**、**分类器从黑名单翻成"默认写"**、**命令边界哨兵**、**双投影**、**远程可恢复性**。

---

## 1. 三条设计原则

**P1 — 审计与确认是两个独立的层，不要合并。**
审计覆盖 100% 的远程命令（含只读），零摩擦，成本只是写库。确认只用于不可逆 / 影响面大的子集。
如果对每个 `touch`、`mkdir`、`systemctl restart` 都弹窗，用户会在几天开始无差别点「始终允许」，原本要取得的安全性归零 —— 这类功能最常见的失败方式是弹窗疲劳，不是漏报。

**P2 — 一份原始字节流，两份投影。**
终端页与审计要 raw（含 ANSI、进度条重绘、颜色：只有原样才「像实时」，也是证据）；模型要 stripped + spill 限长 + `internal/redact` 过一遍。
只留一份必然二选一地坏：给 raw 爆上下文，给 filtered 毁掉审计与进度条。`redact` 只放在**通往模型**那条路上 —— 审计存 raw。

**P3 — 分类器默认「写」，证明只读才放行。**
黑名单列举不完副作用（`mv`/`sed -i`/`crontab`/`iptables`/`useradd`，以及任何正常写盘的程序如 `go build`）；只读命令是有限集，白名单可行。
这样漏报的方向是安全的：不认识的命令 → 弹窗，而不是静默执行。

---

## 2. 改动点清单

### A. host 进入数据模型（P0）

**改动**
- `internal/core/types.go`：`PermissionRequest`(:402) 与 `Approval`(:412) 增加 host 标识；`Audit`(:423) 增加 `Host`、`ExitCode`、`TerminalID`、`OffsetStart/End`。
- `internal/store/sqlite.go:130` 的 `audit` 建表 + 迁移；索引从 `idx_audit_project(project_id, created_at)` 扩为含 `host`。
- 主机清单配置：`internal/config` 增加 hosts 段（别名、user、hostname、port、key、jump/ProxyJump、标签如 `env=prod`）。**解析 `~/.ssh/config` 而不是自造一套**，让用户已有的跳板机配置直接可用。

**资源格式（关键决策）**
policy 的 `Rule.Resource` 对远程必须把 host 编进去，否则「在测试机上放行过的 `systemctl`」会连带放行生产机：

```
shell:prod-web:systemctl restart nginx
```

规则支持 host 段通配（`shell:*:rm -r*`、`shell:staging-*:apt *`）。

**必须处理的现状**
`actor.go:955` 的 `ListApprovals(ctx, projectID)` 与 `core.Approval` 都是项目级作用域。远程的「始终允许」**必须把 host 作为必填维度**，否则一次放行会扩散到所有主机。这是本清单里优先级最高的一条。

---

### B. 分类器：默认写（P0）

**改动**：新增 `internal/policy/classify.go`，`shell` 资源在进入 `Engine.Match` 之前先过结构分析，产出 `ReadOnly / Mutating / Opaque` 三态。

**判定顺序**
1. 按 `;` `&&` `||` `|` 换行分段，**逐段判定取最大风险**。
2. 任何段含 `>` `>>` `$(` 反引号 heredoc → `Mutating`（堵住 `ReadOnlyShellCommands` 已注明的洞：注释里写了 *a segment starting with ls is trusted even as `ls $(rm -rf /)`*，本地可接受，远程不行）。
3. 解释器类（`sh -c` / `bash -c` / `python -c` / `perl -e` / `ruby -e` / `node -e` / `xargs` / `awk '... > "file"'` / `curl … | sh`）→ `Opaque`，弹窗文案明确写「此命令的副作用无法静态判断」。
4. 段头落在 `ReadOnlyShellCommands`（扩：`ss` `ip a*` `journalctl` `dmesg` `id` `free` `lsof` `netstat` `top -b -n1` `vmstat` `lsblk` `mount` 只读形式）→ `ReadOnly`。
5. 其余 → `Mutating`。

**三态怎么用**
- `ReadOnly` → 直接放行，只写审计。
- `Mutating` → 走确认（除非规则/approval 放行）。
- `Opaque` → 走确认（规则/approval 放行则不问）。`acceptEdits` 管不到它，但 `bypassPermissions` 的
  `{*, *, Allow}` 排在预设层、会代答它——这一档不再对"看不透的命令"破例，只留 `policies` 硬 deny 与 `plan`。

**风险等级（决定 UI 强度，不改变「都要审计」）**
```
low    新建/写入：touch, mkdir, mv, cp, sed -i, chmod(非-R)
high   进程/服务：kill, pkill, systemctl stop|restart|disable, service
critical 不可逆/整机：rm -r|f, dd, mkfs, shutdown, reboot, halt, 包管理器 remove
```
`critical` 且目标是远程 → **不用单击确认，要求重打字输入主机别名**（像 sudo 那样回显目标名）。重启/关机会把 agent 自己的会话一起带走，且事后毫无恢复手段，单击不足以让人停下来。

---

### C. 执行层：ssh 复用现有 PTY（P0）

**核心决定：远程终端就是 `Terminals` 里的一个 PTY，其 `Command` 是 `ssh`。** 不要用 `golang.org/x/crypto/ssh` 自造传输层 —— 那要重新实现 known_hosts 校验、`~/.ssh/config` 解析、ProxyJump、agent 转发，系统 `ssh` 全都免费给。

**改动**
- `internal/shell/terminals.go` 的 `SpawnOptions` 增加 `Host *HostSpec`；`Launcher` 已有能力把 `Command` 当命令行解释（支持 `sh -c` 和带引号管道），复用它拼 `ssh` 参数。
- 必带参数：`-tt`（强制分配 PTY，否则远端 `sudo` 提示静默挂起、无颜色、无进度条 —— 这是「远程终端看起来坏了」的头号原因）、`-o BatchMode=yes`（禁掉无法应答的密码询问）、`-o ControlMaster=auto -o ControlPersist=60m`（连接复用，避免每条命令一次握手）、`-o StrictHostKeyChecking=accept-new`（首连接 TOFU，并在 UI 上显示远端 host key 指纹）。
- `internal/tool/shell.go` / `terminal.go` 的 schema 增加 `host` 参数；缺省时落在本地（保持现有行为不变），模型可用 `host: "prod-web"` 切到远端。
- `Env`（`internal/tool/tool.go`）需要能拿到 host 清单与凭证解析结果。

---

### D. 命令边界与退出码：哨兵（P0）

`ssh -tt` 之后，远端 shell 的 prompt 与 echo 都混在字节流里，**不能靠解析 prompt 来分段**（会错），也不能靠 `ssh` 的进程退出码（tmux 接管模式下那个退出码属于 tmux 会话）。

**改动**：`internal/shell` 增加包装函数，产出

```
echo __CPH:<callID>:B; <cmd>; echo __CPH:<callID>:E:$?
```

- 哨兵**保留在 raw 流里**（审计要完整，且边界即证据），只在通往模型的投影里剥掉。
- 解析出 `exitCode` 后写进 `Audit`，回答「哪条命令失败了」。
- `callID` 已有：`Env.CallID`（`tool.go` 注释说明引擎按调用复制 `Env` 来填它），直接复用，不新增标识体系。

---

### E. 双投影落地（P0）

**改动**
- raw 路径：现有 WS pump（`terminals.go:37` 的 60ms / 32KB / 1MB ring）不动，前端 `TerminalPanel.tsx` 原样喂 xterm.js。
- 模型路径：`terminal` 的 `snapshot`/`read` 输出后接 ①剥哨兵 ②`internal/redact` ③`Env.Spill` 限长。现有 `Spill`/`SpillFile`（`tool.go`）就是统一的截断出口 —— 注释要求「no tool invents its own wording for the bytes it dropped」，新路径必须走它。

**远端输出的控制字符**：远端进程写进本地终端的 OSC 序列可以改窗口标题、伪造光标位置、触发粘贴。raw 供审计，但渲染前需要一层白名单化的 filter（转义给 xterm.js 是必要的，它本身会解析这些序列 —— 重点是别把远端文本当作本地指令）。成本很低，但要做。

---

### F. 审计：host 维度 + 服务端留痕（P1）

**关键认识：客户端 DB 里的记录是我们的叙述，不是证据。**

**改动**
- `store/audit.go`：记录远程命令**全部**（当前 `core.Audit` 注释说「a plain allow is the expected path and is not kept」—— 远程必须反过来，静默放行的只读命令也要留，否则事后无法还原操作序列）。
- 每条含：`host`、原始命令文本、`exitCode`、发起的 `sessionID/agent/model`、决定来源（`policy` / `client`，沿用现有 `Origin` 语义）、指向 raw transcript 的 `(terminalID, offsetStart, offsetEnd)`、写前快照句柄（见 G）。
- **主机侧留痕**：`tmux pipe-pane -t <sess> 'cat >> ~/.copher/remote-audit.log'` —— transcript 落在**被操作的机器上**。本机库丢了/被清/或同一主机有多个客户端时，远端那份才可追溯。这也是 `retention.go` 的保留策略管不到的独立一份。

**存储位置取舍**：raw transcript 体积大。建议本地按 `(terminalID, offsetRange)` 落文件、DB 只存指针，复用 `Spill` 的落盘机制；远端那份由 pipe-pane 追加，不由我们负责轮转。

---

### G. 写前快照 —— 本清单里唯一真正重的一块（P2，但决定价值）

`internal/undo/journal.go` 对本地文件做写前快照，**对远端主机完全无效**（它 `os.ReadFile`/`WriteFile` 本地路径）。

缺了这一环，确认弹窗只是心理安慰：点错之后没有任何恢复手段。让审计从「事后日志」变成「可还原」的唯一办法是写操作前抓证据：

- 对命令涉及的远端路径做 `tar` 回本地（小目录）或远端 `/tmp` 备份 + 记 sha256；审计条目存该句柄。
- 无法静态知道涉及哪些路径的命令（`Opaque`）→ 退化为要求操作限定在**远端 git 仓库内**（用 `git stash`/`git diff` 兜底），或明确告知用户「此操作不可恢复」。
- 快照失败时：**阻断执行并报错，不要静默降级**。降级到「无快照但已确认」正是用户以为自己有保护的那一刻。

替代方案（更省，但不是同一件事）：写操作前只做 `find <path> -newer` 式清单 + 全量 raw transcript。能回答「改了什么」，不能回答「改回来」。要选哪个先定。

---

### H. 控制权与跨 scope 观看（P1）

**双写者打到同一个 PTY 是唯一真会出乱子的地方**：人敲了键盘，模型下一次 `read` 会看到并非自己造成的输出并据此得错误结论。

**规则**
- 会话归 agent 独占；人的键盘输入**必须走 `send`**（受 policy 管），不能在 WS 上开一条绕过确认的写入口。
- 人在终端页输入且会话正被 agent 占用 → 复用 `Steerable`/`SteerCancel`（`interact.go:27`）打断 agent 的 pending wait，并明确告知「用户已接管此终端」；不允许静默交织。
- UI 需要「当前掌握者：Agent / 你 / 只读」的指示灯。状态不明确时用户不敢点。

**安全项（需优先处理）**：`httpapi/terminals.go` 的文件头注释已经点明这是 HTTP API 里唯一一个「permission engine never saw」的能力，`?scope=`（:50）允许调用者指名**另一个真实会话的 scope** 来观看 agent 打开的终端。本地这只是可见性；当那个终端是一条 `ssh` 生产机的活动 shell，`scope` 就成了越权读取面。`terminalOf`(:59) 目前只校验 scope 相等 —— 需要补：观看远程终端要独立的 `attach-remote` 权限动作，且默认 `Ask`（一次性、可记 approval）。

**另一个必须显式说明的现实**：静态检测看到的是模型吐出的文本。远端执行 `curl … | bash`、或跑一个自己下载并执行的脚本，规则拦不住。真正的强制边界是**登录的是哪个账号**。这一点要写进 UI 文案，别让确认弹窗看起来像沙箱保证。长期正解是在主机侧配受限账号 / jumpserver 授权。

---

### I. 前端：分工与锚点（P1）

用户要求的分工是「对话框显示思考内容 / 具体操作在终端页展示」。补一条必要约束：**对话框不能只有思考内容** —— 如果 chat 里没有「哪台机器、哪条命令」，用户面对滚动的终端字节流不知道该看哪个 tab。

**改动（`TerminalPanel.tsx` + chat 侧）**
- **每个 host 一个 tab**，标题 `别名 · env 标签`，掌握者指示灯（见 H）。
- chat 内联卡片：`prod-web · systemctl restart nginx · [等待确认]`，点击 → 终端 seek 到 `offsetStart`。**工具调用 ↔ 字节区间的映射是让分屏真正成立的东西**，否则两个面板各滚各的。`ring` 的绝对 offset + `dropped` 语义正好提供它。
- ring 已滚掉时显示「此段已滚动丢弃」，不要静默空白。
- 确认弹窗出现时，**终端 tab 上同时 inline 显示「等待批准」**：否则用户看到命令静止不动会理解成执行很慢。
- 「等待输入」态：agent 跑了 `less`/`vi`/密码提示会永久阻塞 turn。要有可发现的状态 + 一键代输入，而不是挂着。

---

### J. 凭证（P2）

- 私钥/passphrase 走 `internal/secret`（Keychain，已有 `COPHER_KEYCHAIN=off` 的 headless 逃生门）。**不要写进项目配置或 DB。**
- 优先依赖 `ssh-agent` + 系统 `ssh`，这样大多数情况下我们根本不接触私钥；只有 agent 不可用时才落 Keychain。
- 密码认证：`BatchMode=yes` 下会直接失败 —— 明确不支持，引导用密钥。不要为了兼容密码引入 `expect`，那会把凭证暴露进 argv 和 transcript。

---

## 3. 需要拍板的决策

> 四条均已拍板并落地，记录如下。原文保留，便于看见当时的取舍。

1. **`host` 编进 `Rule.Resource` 字符串（`shell:host:cmd`）还是升为 `Rule` 的独立字段？** 前者不动 `Engine` 结构、但通配语义变复杂；后者干净但触及 `Approval`/`Policies` 所有调用方。
   **已定：编进资源串。** `policy.RemoteResource/SplitRemoteResource` 一对函数负责编解码，`ValidHost` 拒绝含 `:` / 空格 / `..` 的主机名，因此资源串本身是无歧义的；`Host` 同时作为 `audit` 表的独立列存一份，因为运维问的是「prod-web 上发生过什么」，而 join 前缀不是字段。`prod-web:*` 这种 glob 覆盖该主机上的全部终端动作。

2. **远程工作跑在远端 tmux 里，还是裸 `ssh -tt` 每命令一条连接？**
   **已定：交互式终端走 tmux，一次性命令仍然一条裸连接。** `remote.sessionMode` = `tmux` / `raw` / `auto`（默认 `auto`：探测，没有就降级为裸连接并在 spawn 行里说明这条连接断了工作就没了）。理由与原文一致：断线存活、`pipe-pane` 天然给服务端留痕、人可用 `tmux attach -t <session>` 直接接管，因此不需要设计输入转发协议。会话名由 alias + 会话 id 推导，能被知道两者的人命名与清理。一次性命令不进 tmux：它的输出要被当文本读，而包装层会改写换行。

3. **可恢复性做到哪一档？**
   **已定：G 档，全量写前快照，tar 流进本地 blob store。** `remotesnap.Take` 从命令行读出路径（上限 16 个，拒绝 `/etc`、`/var` 这类整目录），拷进 `state/remote-snapshots`（与 spill 分库：spill 过期规则不该决定别人能撤销多久），句柄是 sha256 并写进 `audit.snapshot_id`。**失败即阻断**：拷不下来就不执行该命令 —— 让人以为可以撤销而其实没有存，是比不撤销更坏的承诺。`Restore` 在校验字节回灌前先重算哈希。

4. **弹窗门槛按 `Mutating` 还是按 `high/critical`？**
   **已定：`Mutating` 默认 Ask（含新建/写入），`Opaque` 一并 Ask，只读白名单放行但照样审计。** 与 P1 的担心相对，实际摩擦由「一次批准、按主机存」压低：审批以 `action + host:cmd` 存储，`shell_remote` 与本地 `shell` 是两个 action，因此给测试机点过的「始终允许」在结构上不可能覆盖生产机。

**另：`attach_remote` 现在同时是模型侧的 Ask 与 HTTP 侧的检查。** 观看别人的远程终端在模型侧走 `terminal` 工具的 `attach` op，运行时按主机称重（`gateAttach`）；`RemoteRules` 默认 Ask、`RemoteDenials` 在 plan 下 Deny，而 `bypassPermissions` 下刻意不重申 —— 宽容模式可以允许看，但 `IsRemoteAction` 保证这一行仍然落库。

---

## 4. 里程碑建议

- **P0 可用**：A（host + 资源格式 + approval 的 host 维度）+ B（分类器）+ C（ssh launcher 复用 PTY）+ D（哨兵）+ E（双投影）。全部落在现有原语上，量级以天计。
- **P1 可信**：F（host 化审计 + 服务端留痕）+ H（单写者规则 + 跨 scope 观看授权）+ I（卡片锚点、状态可见）。
- **P2 可恢复**：G（写前快照）+ J（凭证）。G 是决定这个功能真实价值的一块，需要单独设计评审。

---

## 5. 已落地的对外接口（后端）

前端暂未接：**这些是接口形状，不是页面**。

| 路由 | 作用 |
| --- | --- |
| `GET /api/audit?host=prod-web` | 一台机器的操作历史（`host=` 空值 = 所有服务器、不含本机行）。已有的门 |
| `GET /api/terminals?scope=`、`GET /api/terminals/{id}/attach` | 终端列表与实时流；远程终端带 `host`/`remoteSession`/`sanitized`，跨 scope 观看别人的远程终端需要该主机的审批 |
| `GET /api/remote/hosts` | 主机清单：别名/label/env/地址/凭据模式与「本机能不能真给它一个密钥」/会话模式/该机活动终端数与可撤销份数，外加 `agent`（SSH_AUTH_SOCK 与身份条数）、`policy`（四类远程 action 的策略底座）、`remote`（全局 ssh 配置） |
| `POST /api/remote/hosts/{alias}/check` | 可达性探测：跑一条只读命令（`uname -s; which tmux`），回答 reach / 有无 tmux / ssh 原话 / 凭证缺在哪。未声明的 alias 直接 400 |
| `GET /api/remote/snapshots?host=` | 写前留下的拷贝列表（句柄、机器、来自哪次对话、当初被批准的那条命令、能否撤销） |
| `POST /api/remote/snapshots/{hash}/restore` | 把机器放回拷贝的那一刻。独立 action `remote_restore`，按主机称重：批准过那条命令不等于批准撤销它。有活会话就走正常确认，否则要求已存的主机级审批；两种情况都写审计行并用 `SetAuditOutcome` 补上结果 |

工具侧同步扩了 `terminal` 的 `attach` op，并在每次远程 spawn/send/kill 的 `Result.Data` 里同时给出 `copher:terminal`（→ `ToolPart.Terminal`，聊天页据此跳到终端页并定位字节区间）与 `copher:audit`（→ 同一行审计的 offset）。区间用 `Terminal.Settle` 取得：敲下去与回显到屏是两件事，留痕要的是后者。

