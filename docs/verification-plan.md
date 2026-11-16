# 验证计划：把"未经实机验证"逐面变成有证据的断言

本仓库的 README 诚实地列了一堆「代码级完成、未经运行验证」。这个文档 + `scripts/` 下的工具，
就是把那张欠账清单逐条还掉的操作手册。每条给出：**主张 → 工具 → 环境 → 通过标准**。

| # | 欠账 | 工具 | 需要的环境 | 状态 |
| --- | --- | --- | --- | --- |
| 1 | 危险命令词表是启发式，漏没漏没数字 | `internal/policy/dangerous_corpus_test.go` + `testdata/dangerous_commands.jsonc` | 无（本机即可） | ✅ 已落地：56 条语料，18 个已知漏防、3 个过拦、1 个双地板洞，全部钉死 |
| 2 | 多租户"可单测，没部署验证过" | `scripts/tenant_e2e.sh` | 无（本机起真 `copher serve`） | ✅ 已落地：30 项断言本机全绿（真进程、真 curl、真限流桶） |
| 3 | Linux Landlock/rlimit/netns 未实机 | `scripts/sandbox_acceptance.sh` | **真 Linux 内核**（CI runner / VM / VPS） | ✅ 已实机两台：Ubuntu 24.04（6.8.0-142/ABI 4）**PASS=23 FAIL=0 SKIP=2**、Ubuntu 22.04（5.15.0-194/ABI 1）**PASS=26 FAIL=0 SKIP=0**——namespace 默认腿与点名的 `--net-gate` 端到端全绿；共顶出三个真缺陷并修复（netns 从没成立、闸门哨兵放错墙、`-u` 当成 userns 探针）；仅 <5.13 硬拒绝档与 CI 固化待办 |
| 4 | systemd/launchd 单元文件未实机 | `scripts/daemon_launchd_smoke.sh` + `scripts/daemon_systemd_smoke.sh` | 本机 / Linux VM | ✅ 已实机：launchd **PASS=9 FAIL=0**（kill -9 → 8s 重新拉起）、systemd user **PASS=18 FAIL=0**（Restart/enable/卸载提示全兑现）；`--target system` 与 SIGTERM 租约归还待补 |
| 5 | Windows shell/PTY 分支未实机 | CI `test-windows` job（`continue-on-error` 基线期） | GitHub `windows-latest` | 🔧 接线就绪 |
| 6 | 审批代答（Codex auto_review 式）没有这个功能 | 影子评测配方（本文件 §6），数据源 = `permission.requested/replied` 持久事件 + `/api/audit` | 真实使用积累 | 📋 配方待执行 |
| 7 | `/goal` 式"推进-复核"循环没有 | 内置 `review` 只读 agent + 回合出口闸门（本文件 §7） | 无 | ✅ 已落地 2026-11-02：`internal/agent/review*.go`，`go test ./internal/agent` 的 `TestReviewer*`/`TestParseVerdict*` 全绿，fail 时 findings 回灌且只回灌一次 |
| 8 | 跨回合推进（"独立做完整个项目"）没有 | `copher quest` + `.copher/spec.jsonc`（本文件 §8） | 真模型 provider | ✅ 真模型两趟已跑（收敛 3 轮 2m48s；必然红的验收在 `stallLimit` 处停；`-yolo` 未批准买不到回合），欠的只剩"判定通过后对整份 spec 的复核"需要仓库 |

## 1) 危险命令对抗语料（本机，已完成）

```bash
go test -count=1 -v -run TestDangerousCommandCorpus ./internal/policy
```

- 透镜是 **危险词表地板**（`Defaults()` 自己：开头一条 `{*, *, Allow}`，危险命令的 Ask 重贴在其后）——default 模式的 ASK 地板会兜住一切非白名单命令，只有在这块地板上才看得见词表本身漏没漏。这里不借 `bypassPermissions` 之口：那一档如今只剩一条 wildcard，真的什么都不问。
- 三种状态：`covered`（回退即红）、`known-fn`（钉住"现在确实漏"，**补上反而红**，逼你改分类）、`known-fp`（钉住过拦成本）。
- `pinnedDoubleMiss` 名单钉死了"词表地板和 default 都放行"的命令：目前唯一成员是 `cat /dev/null > ~/.zshrc`——`cat` 在只读白名单里，而重定向能清空工作区外的文件。**新增成员会让测试红**，这就是"漏防有编号"的机制。
- 已记录的 18 个漏防都附了建议规则（`find -exec rm`、`git push -f`、`git switch/restore`、env 前缀、子 shell 括号、解释器间接……）。编码执行（base64|sh）这类**词法上无解**的，写进语料的目的是让文档说实话：那条路的尽头是沙箱，不是词表。

补语料 = 往 JSONC 里加一条；让测试跑一次，按它的分类指引走。

## 2) 多租户 live e2e（本机，已完成）

```bash
bash scripts/tenant_e2e.sh
```

与 `internal/httpapi` 进程内测试的差别：这测的是**装配后的真进程**——项目级 `copher.jsonc` 真的被读到、中间件真的挂上、每 project 的令牌桶真的在转。覆盖：UI 壳公开/数据 401、scoped key 落自己 project、跨租户 10 个端点全 404（含 SSE）、`?projectID=*` 403 vs owner 200、readOnly 403、429+Retry-After、A 桶不被 B 拖累、审计边界。
本机首跑 **30/30 全绿**——README 那条"多租户未经部署验证"可以降级为"已通过 live e2e，未经生产拓扑验证"（TLS 反代、多进程共享 db、断线重连仍缺）。

## 3) Linux 沙箱矩阵（需要真内核）

```bash
go build -o bin/copher ./cmd/copher
COPHER_BIN=./bin/copher bash scripts/sandbox_acceptance.sh
```

环境选择（按省事排序）：GitHub Actions（CI 已接，22.04=5.15/ABI<4 与 24.04=6.8/ABI4 两档）；`colima`/`lima`/`tart` 起 Ubuntu VM；云 VPS（Debian 12=6.1 正好落在"strict 只剩一条腿"的档位）。**不要用 Docker Desktop 里的 Linux**：landlock syscall 可能被 seccomp 挡、userns 可能被禁，且内核是 Docker VM 的，版本不可控——本仓库真的因此拿到过一次假绿（见下）。

### 已实测：Lima Ubuntu 24.04（真内核，2026-11-04）

```bash
limactl start --name=copher-linux --vm-type=vz --tty=false --cpus=4 --memory=4 \
  --set '.containerd.system=false' --set '.containerd.user=false' template:ubuntu-24.04
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o bin/copher-linux-arm64 ./cmd/copher
limactl copy bin/copher-linux-arm64 copher-linux:/tmp/copher
limactl copy scripts/sandbox_acceptance.sh copher-linux:/tmp/sandbox_acceptance.sh
limactl shell copher-linux -- bash -lc 'COPHER_BIN=/tmp/copher bash /tmp/sandbox_acceptance.sh'
```

`--probe` 报出的这台内核：`landlockAbi: 4 / landlock: true / userNamespaces: true / seccomp: true /
procs: 15329 / openFiles: 1048575`，`uname -r` = **6.8.0-142-generic**。

结果（`--net-gate` 与 seccomp 探针修正后重跑，数字对应 HEAD）：**PASS=23 FAIL=0 SKIP=2**

| 组 | 验到的 |
| --- | --- |
| 文件系统 | 工作区内可写；同盘工作区外不可写；`TMPDIR` 可写；`--allow-write` 追加目录可写；工作区外仍可读（设计如此）；exec 位没被挡 |
| rlimit | `FSIZE` 超限写大文件被 SIGXFSZ 掐死；fork 炸弹在 `timeout` 兜底前自行饿死（rc=127，0s）；软限 300 下请求 `--procs 4096` 被夹住且照常启动；`AS` 256MiB 内可跑、2GiB 被拒 |
| seccomp | 被 exec 的程序 `/proc/self/status` 里 `Seccomp: 2`（过滤器真的挂在它身上，不是"装上了但没绑"）；`--no-seccomp` 让它回到 0，**同时 Landlock 那条边界照样拒**（逃生口只关它自己那一层）；**被拒调用对照也在真内核上了**：`unshare -U` 无约束可用（基线成立）→ 受约束被拒 → `--no-seccomp` 还原，三腿齐 |
| strict 网络 | 外连被拒（基线：本机本来出得去网）；`--net` 显式放行；**回环 bind 也被拒** |
| 点名的闸门 | 拼错的名字 → 拒绝、未执行、且报出 `sandboxNetGate`；`--net-gate landlock` 在 ABI 4 上与 auto 拿到同一堵墙（外连拒、回环也拒、普通命令照跑）；`--net-gate namespace` 在这台机器上**如实拒绝**——namespace 建起来了（父进程 clone 那条腿被显式走到），但 24.04 的策略不给拉起 `lo` 的权利，于是"拒绝且一个字节都不执行" |

两个 SKIP 各有各的性质：netns 那条腿的正向矩阵是**设计分支**（ABI≥4 上 auto 不走 netns，
Landlock 拦得更紧），点名的 namespace 回环腿是**这台机器的策略挡住**——脚本没有把它记成
FAIL，因为"拒绝且未执行"正是这台机器上唯一正确的结局；两条的正向断言都由 22.04 那台跑绿（见下）。
此前第三个 SKIP（"被拒系统调用对照在这台机器没有对照物"）其实是**探针自身的缺陷**：
util-linux 的 `-u` 是 UTS namespace，非特权下 `unshare(CLONE_NEWUTS)` 本来就 EPERM——拿它当
基线等于把内核自己的权限检查误记成"这台机器策略拦着"。改成 `-U`（不带 `-r`：那个要写
`/proc/self/uid_map`，Landlock 会掺进来）后，对照在两台机器上都成了真证据。

这台内核把两处"设计假设"顶成了两个真问题，都已修：

1. **`unshare(CLONE_NEWUSER)` 对 Go 进程返回 EINVAL**——调用者必须是单线程的，而 Go 程序永远不是。
   旧代码在 `Confine()` 里 `unshare`，于是 netns 这条腿**从来没成立过**，只是 24.04 上 Landlock ABI 4
   自己就把 TCP 拦了，掩盖了它。现在的形状：namespace 由**父进程 `clone(2)` 创建**
   （`cmd/copher/sandbox_ns_linux.go` 的 `enterNamespaces`，`SysProcAttr.Cloneflags` + uid/gid map），
   子进程收到 `COPHER_SANDBOX_NAMESPACED=1` 标记后只做剩下的收口；`Confine()` 不再自己 unshare，
   拿不到标记又确实需要 namespace 时硬拒绝。判据写成测试：`TestNamespacesAreOnlyTheFallback`。
2. **Ubuntu 24.04 的 AppArmor 收紧了非特权 userns**（`kernel.apparmor_restrict_unprivileged_userns=1`，
    `unprivileged_userns` profile 第一行 `audit deny capability,`）。这意味着即便 namespace 建起来了，
    里面也没有 `CAP_NET_ADMIN`，`lo` 拉不起来——手工 `unshare -Urn` 同样失败，所以这不是 copher 的
    bug，是那台机器的策略。组合"ABI<4 且 profile 收紧"在已发布发行版里不存在（22.04=5.15/ABI1 不装
    这个 profile，24.04=6.8/ABI4 不需要 netns），因此代码路径是**能则严、不能则拒**，不静默降级。

由此定下的语义，连同"闸门可由人点名"这一层，都进了脚本与测试：strict 走 Landlock 这条腿时
**没有回环例外**（TCP 规则绑进程，`127.0.0.1` 也在其内），走 namespace 这条腿时**必须**留下可用的
`lo`；两条腿都可以用 `--net-gate`/`sandboxNetGate` 点名（见 README 沙箱一节），点名的闸门给不了
就是拒绝，不回退到另一条腿——`netHandled()` 在 namespace 档返回 0，因为 Landlock 对"处理了却没
给规则"的权利是全局拒的，留着 TCP 位就等于把用户明说要留的回环又堵死。代码级判据：
`TestSandboxStrictRefusesSockets`、`TestSandboxNetGateChoice`（`cmd/copher/sandbox_linux_test.go`）、
`TestNamedGateIsRefusedWhenItDoesNotExist`、`TestNamedNamespaceGateLeavesLoopbackToTheKernelRules`、
`TestNamingAnUnknownGateIsNeverAvailable`（`internal/shell`）。

同一台 VM 里跑包内测试（记得用该 uid 真实的 HOME，否则写失败的用例自己先撞 `permission denied`）：

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o /tmp/copher-cmdtest ./cmd/copher
limactl copy /tmp/copher-cmdtest copher-linux:/tmp/copher-cmdtest
limactl shell copher-linux -- bash -lc 'cd /tmp && ./copher-cmdtest -test.run Sandbox -test.v'
```

**8 个顶层 PASS，内含 1 个子测试 SKIP**：`TestSandboxProbeReportsTheKernel`、
`TestSandboxRefusesWritesOutsideTheWorkspace`、`TestSandboxTightensTheResourceCeilings`、
`TestSandboxStrictRefusesSockets`、`TestSandboxNetGateChoice`（三个子腿分开报：拼错闸门名
的硬拒绝、点名 landlock 的档位判定都在本机 PASS；只有"点名 namespace 留回环"那条撞本机策略
——能建 namespace、不给拉起 lo 的权利——记 SKIP 并把拒绝消息原样贴出）、
`TestSandboxWithoutAProgramRefuses`、`TestSandboxRefusesDeniedSyscalls`（此前它因 `-u` 探针
的误会而 SKIP，换成 `-U` 后在这台机器上是真 PASS）、
`TestSandboxAttachesTheFilterToTheProgram`（这条不需要任何特权调用，读的是内核自己在
`/proc/self/status` 里写的模式号，两台机器都绿）。

同一趟里 `limactl shell` 的登录环境是 `uid 501 / HOME=/home/chenweiyong.guest`，测试二进制必须用这个
**真实 HOME** 跑：手工把 `HOME` 改成 `/home/chenweiyong` 会让"写工作区外被拒"那条用例自己先撞上
`mkdir /home/chenweiyong: permission denied`——那是测试基础设施在报错，不是沙箱在报错。

### 已实测：Lima Ubuntu 22.04（真内核 5.15.0-194-generic，Landlock ABI 1，2026-11-04）

补上最后一档缺的机器——**namespace 这条腿是默认腿**的那一档：

```bash
limactl start --name=copher-2204 --vm-type=vz --cpus=2 --memory=4 \
  --set '.containerd.system=false' --set '.containerd.user=false' template:ubuntu-22.04
```

`--probe`：`landlockAbi: 1 / landlock / userNamespaces / seccomp 全 true`。这台机器没有
`apparmor_restrict_unprivileged_userns` 这个开关，`unshare -Ur`/`-Urn` 直接可用——与 24.04 正好互补。

结果（数字对应 HEAD）：**PASS=26 FAIL=0 SKIP=0**

| 组 | 验到的 |
| --- | --- |
| 文件系统 / rlimit / seccomp | 与 24.04 同档全绿；seccomp 三腿（`-U` 基线可用 → 受约束被拒 → `--no-seccomp` 还原）同样齐 |
| strict 网络（默认走 namespace 这条腿） | 外连被拒、`--net` 放行、**新 netns 里 `lo` 已拉起：127.0.0.1 bind+connect 成功**——这条就是此前任何机器上都没端到端跑过的那半 |
| 点名的闸门 | 拼错 → 拒绝并报 `sandboxNetGate`；`--net-gate landlock`（ABI 1 给不了）→ 拒绝、未执行、措辞点名缺的是 6.7+ 的 TCP 规则；`--net-gate namespace` → clone 腿被显式走到、回环 bind+listen 照常、**外连仍断**、**工作区外写入仍被拒**（点名 namespace 不拆 Landlock 的文件墙，`netHandled()` 只放开 TCP 位） |

包内测试 **7 顶层 PASS + 1 SKIP**：SKIP 的是 `TestSandboxStrictRefusesSockets`——"连回环也拒"
的断言属于 Landlock 腿，这台机器的默认腿是 namespace，按设计分支跳过，其正向断言由
`TestSandboxNetGateChoice` 的三个子腿在本机全 PASS 顶上。

这台机器顶出了两个验收侧的真缺陷，都已修：

1. **闸门哨兵放错了墙的一侧**：`--net-gate` 段落用 `touch $ROOT/gate_ns_sentinel` 探测 namespace
   腿是否被走到，而 `$ROOT` 在工作区外——命令真被约束执行了，`touch` 被 Landlock 合法拒绝，
   脚本把这误读成"这台内核拒绝了 namespace 闸门"，产出一条假 SKIP。哨兵改放 `$WS` 内。教训：
   **拒绝对照探针选的动作必须被其余所有墙允许**，两道墙共存时"没执行"证明不了任何一边。
2. **`-u` 不是 user namespace**（上文 24.04 处详记）：修哨兵时顺带查出 seccomp 对照的 SKIP
   在两台机器上都是这个拼写造成的——util-linux 里 `-u` 是 UTS、`-U` 才是 user。

### 作废的一档：Docker Desktop（linuxkit 5.15.49）

曾报 `PASS=2 FAIL=0 SKIP=8`，**这个数字不可引用**：验收脚本的 `sb` 帮助函数漏了 `"$@"`，"PASS" 是
参数没传进去的空跑。修好后没再拿它跑过。这台内核的 `landlock:false / userNamespaces:true` 只能用于
"要求了却施加不了 → 必须拒绝"这一条，而那条现在由 ABI 缺失分支的脚本段与
`confinementRefusal` 的测试覆盖——**<5.13 真内核的硬拒绝仍未实机跑过**，需要 Ubuntu 20.04（5.4）这类机器。

### 仍缺的档位

- ~~**5.13~6.6（ABI 1-3）+ 可用 userns** → netns 这条腿端到端~~ ✅ 已由 Ubuntu 22.04
  （5.15.0-194/ABI1）补上：**PASS=26 FAIL=0 SKIP=0**（见上节），Debian 12（6.1/ABI3）是同档备选。
- **<5.13（无 Landlock）** → 只验硬拒绝且哨兵文件不出现。需要 Ubuntu 20.04（5.4）这类机器。

跑完补一刀严格测试（把"因缺能力而跳过"翻成失败并点名缺口）：

```bash
COPHER_REQUIRE_TESTED=1 go test -count=1 -race ./internal/shell ./internal/tool
```

**通过标准**：FAIL=0；SKIP 允许存在但必须给出"去哪台内核补跑"的下一站。

## 4) systemd / launchd

macOS（**已实机，2026-11-04，本机 arm64**）：

```bash
go build -o bin/copher ./cmd/copher
COPHER_BIN=./bin/copher bash scripts/daemon_launchd_smoke.sh
```

结果：**PASS=9 FAIL=0**。逐条兑现：`--print-only` 一字不写盘且说明落点；`--yes` 写出的 plist
不含显眼假 `COPHER_TOKEN`（含 `COPHER_DB`，白名单成员）；launchd 真的拉起（pid 55043）；
`kill -9` 后 **8 秒内被重新拉起**（pid 55043 → 55102，`launchctl print` 的 `runs = 2`），
copher 自己的日志里两条 `daemon started` 分别为这两个 pid——plist 里写的
`RunAtLoad` + `KeepAlive{SuccessfulExit:false}` 是真语义，README 可以按这个说；
`uninstall` 删得干净，且**不动没有标记行的外来同名文件**。

跑这一节必须知道的两个坑（都是脚本现在处理的、曾经真咬过人的）：

1. **数据库不能跟着 `mktemp -d` 走**。解锁配置里 sealed provider key 的密钥是**按状态目录**命名的，
   换了目录等于换了一把新钥匙：daemon 会在 launchd 来得及展示任何行为之前，因为
   `provider "mrouter" apiKey: secret: cannot unlock that value: cipher: message authentication failed`
   而秒退，脚本只看得到"没有活着的 pid"。（这句是当时的现象：解不开现在是置空加警告，不再拒绝启动，
   但换目录仍等于换钥匙——那条 provider 会以未配置起来，冒烟照样跑不出真结论）现在脚本向 `copher daemon status` 问状态目录，
   把 `COPHER_DB` 放在那里（`launchd-smoke.db`，收尾删掉）。
2. **`kill -9` 后 5 秒还没回来不等于 KeepAlive 失效**。launchd 对同一 job 快速连续退出有自己的节流
   （实测出现过 >5s、也实测过 8s），所以脚本轮询到 25 秒并把真实延迟报出来。
   pid 也改从 `launchctl print` 读：job 崩过一次之后，`launchctl list` 里那一行会直接消失。

Linux（**已实机，2026-11-04，Lima Ubuntu 24.04.5 / 6.8.0-142-generic，systemd user 实例**）：

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o bin/copher-linux-arm64 ./cmd/copher
limactl copy bin/copher-linux-arm64 copher-linux:/tmp/copher
limactl copy scripts/daemon_systemd_smoke.sh copher-linux:/tmp/daemon_systemd_smoke.sh
limactl shell copher-linux -- bash -lc 'COPHER_BIN=/tmp/copher bash /tmp/daemon_systemd_smoke.sh'
```

结果：**PASS=18 FAIL=0**。逐条兑现：`--print-only` 不写盘，且它打印的文本与 `--yes` 写进
`~/.config/systemd/user/copher.service` 的那份**逐字相同**（"先看再装"不是空话）；单元里
`Restart=on-failure` + `RestartSec=5`；`Environment=` 只含白名单键（脚本另用显眼假 token 验
`COPHER_TOKEN` 不在其中）；`systemctl --user start` 后 `MainPID` 有进程，且 **`copher daemon status`
报的 pid 与 systemd 的 MainPID 一致**——常驻由服务管理器带着跑时，copher 自己的眼睛也看得见；
`kill -9` 后 **6 秒**（正是 `RestartSec=5` + 轮询粒度）被重新拉起，`NRestarts=1`；
`enable` 真的在 `default.target.wants/` 留下指向单元文件的符号链接、`disable` 收干净；
`uninstall` 删文件并提示"还要 `systemctl --user disable`"（删文件 ≠ 停用，脚本把这句钉成断言），
且不动没有标记行的外来同名文件。

跑之前得知道的两个前提，脚本已经处理：`systemctl --user` 要求有真的用户级 bus（`limactl shell`
的登录会话有 `XDG_RUNTIME_DIR=/run/user/501`；容器里没有，脚本直接 exit 2 而不是假绿）；
数据库留在真实状态目录（同 launchd 那一节的第一条）。

仍未实机的两档：`--target system`（要 root，写 `/etc/systemd/system/`）、以及下面这条只能真机验的
租约归还。

最后验一条 README 里最有分量的承诺：**SIGTERM 优雅退出时租约主动归还**——`/jobs create` 一个每分钟任务，触发进行中 `kill -TERM` daemon，确认 pid 日志里 lease 被释放、下一次触发不冻结一小时。这条只能真机验。

> 状态（2026-11-04）：**这条仍欠**。代码级已有（`internal/job/scheduler.go` 的 shutdown release 与
> `internal/job/scheduler_test.go` 的 `an interrupted run should release its claim`，以及"SIGKILL 不跑
> release 所以租约存活"的对照），但真机端到端需要一个**正在跑且跑得够久**的 job，而 VM 里没有可用
> provider，job 一进去就失败、自己就把租约还了，观察不到 SIGTERM 那一支。补法：在一台配好 provider
> 的 Linux 机器上跑同一段脚本的思路——`POST /api/jobs`（cron `* * * * *`）→ `POST /api/jobs/{id}/run`
> → 立刻 `kill -TERM` daemon → `sqlite3` 读该行 `lease_owner/lease_until` 应为空 → 新 daemon 立刻能 claim。

## 5) Windows 分支

CI `test-windows` 已接（`continue-on-error`，基线建立期红了就是产出）。要看的点按 README 自认的范围，别多要：

- `shell_session` 走 `cmd.exe`：`@@CPHER@@` 标记协议（cwd/export 跨调用存活、标记被剪掉）、`%ComSpec%` 默认；
- PowerShell **不该**被接受为持久会话；
- `terminal` 工具在 Windows 应**根本不存在**（不是报错）；
- 请求 `sandbox != off` → 硬拒绝；
- 进程组处理与符号链接路径的 Windows 语义。

全绿后删掉 `continue-on-error` 转正。

已还的一笔（2026-11-04）：`GOOS=windows go vet ./internal/shell` 之前**根本编译不过测试目标**——
`drive_test.go` 没有构建标签，却调了只在 `//go:build unix` 下存在的 `spawnShell`。这不是 Windows
行为问题，是测试文件的构建约束缺失，而它被 `continue-on-error` 的红色掩盖着。现已把需要真 pty 的
那条挪进 `drive_unix_test.go`，`GOOS=windows go vet ./cmd/copher ./internal/shell ./internal/tool`
干净。**教训**：基线建立期的红，必须逐条读日志确认它红在"平台行为"而不是"我们的测试建不起来"。

## 6) 审批代答（auto_review 式）——先影子，再上线

没有的功能不能验证存在，但可以验证**值不值得做**。数据源都是现成的持久事件：

```bash
# 攒一个数据集：(命令, 上下文, 人类答复)
curl -H "Authorization: Bearer $T" "$BASE/api/sessions/$SID/events?after=0" \
  | jq '[.events[] | select(.type=="permission.requested" or .type=="permission.replied")]' > shadow.jsonl
```

用 `smallModel` 逐条重放代答，量三个数：**与人类一致率 / 致命误放行数（必须为 0）/ 可省弹窗比例**。
一致率 ≥95% 且误放行 0，才值得做成 `approvals_reviewer` 那样的功能；否则维持人工。这个脚本可以放进 `scripts/` 的第二步——先积累真实使用数据。

## 7) `/goal` 式推进-复核循环——已落地，剩下的是产品验证

落地形状：改过文件的回合在自然出口（`engine.go` 里 `len(calls)==0` 那支）收口前，把「问了什么、
动了哪些路径、有没有跑检查、它自己怎么说」交给内置的只读 `review` agent（`Mode: subagent`，
工具集是 `read/read_many/get_file_outline/glob/grep/list_dir/git/get_diagnostics`，**没有写工具**，
所以它满足不了自己的意见、也不会递归触发第二层复核），它以 `VERDICT: pass|fail` 结尾；fail 就把
findings 作为 `RoleSynthetic` 注回作者，`review.maxRounds` 有界（默认 1）。缺 `VERDICT` 行按
fail-open 放行并发 notice：一个格式错误的复核不该把回合卡死。

代码验证已完成：`go test -count=1 -run 'TestReviewer|TestParseVerdict' ./internal/agent`。
断言的是回路的形状——被拒时 findings 确实回到作者、只回一次、回合仍有界出口；只读回合不付子会话的钱；
`plan`/自定义 agent 默认不带这个闸门。

**仍未做**：原计划里那句"跑五个真实任务，看弹窗成本与任务完成度是否值得"是产品验证，不是代码验证，
需要真模型与真实任务，还欠着。

顺带还掉的一笔：`docs/verification-plan.md` §6 的审批代答（`auto_review` 式）**没有**被这项覆盖——
它要的是「拿 `smallModel` 影子重放权限决定、量与人类的一致率」，数据源与判据都不同，仍是 📋。

## 8) 外层循环（`copher quest`）的真会话配方

要验的主张只有一句：**回合之间的判定者是代码，不是模型**。所以通过标准不是"任务做完了"，而是
"循环只在验收命令的退出码转 0 时停，且只在有人批准过那条命令时才去跑它"。

代码级证据（三层 + 真模型两趟）：

```bash
go test -count=1 ./internal/quest ./internal/app ./internal/policy      # 假 driver 逐条守住停滞/轮数/墙钟/用量/中断/未批准即停
go test -count=1 -run 'TestQuest' ./internal/app                        # 真 store/manager/engine/policy + 真 shell 跑验收命令
go test -count=1 -run 'TestSubagent' ./internal/session                  # 子智能体继承发起回合的模型（否则闸门跑在离线 echo 上空转）
go test -tags evals -count=1 ./internal/evals                           # 两条 quest 场景：跑到命令转绿；零脚本证明未批准买不到回合
```

真模型配方已于 **2026-11-02 在 macOS/arm64 中弹跑过**，`deepseek/deepseek-v4-pro-0813`。项目建在 `/tmp`，
所以 key 解得开的前提是先别把数据库挪出状态目录（`-db` 指到 `/tmp` 就会换一把 master key，见
README「密钥与加密存储」）：

```bash
DB="$HOME/Library/Application Support/copher/quest-smoke.db"   # 放在状态目录里，key 才解得开
copher quest -dir /tmp/quest-smoke -db "$DB" -approve          # 逐条 y/n：批准落进 approvals
copher quest -dir /tmp/quest-smoke -db "$DB" -dry-run          # 只判一次、不开回合
copher quest -dir /tmp/quest-smoke -db "$DB" -max-rounds 6     # 真跑
```

**收敛那趟实际发生的**（3 步小项目：counter 包 + 它的并发测试 + README，测试先写好且是红的）：

- 未批准时 `-dry-run` 三条全报 `未运行（unapproved）`，一条命令都没执行；批准后 `-dry-run` 真的跑出
  `通过 go build ./... / 退出 1 go test ./... / 退出 2 grep -q '^# ' README.md`，简报里带着
  `undefined: New` 与 `grep: README.md: No such file or directory` 的原始输出尾巴。
- 第 1 回合模型写完两个文件、跑绿命令、宣布"三条验收命令均已跑绿"。**judge 不认**：命令确实全绿，
  但台账 3 项未清，于是第 2 轮的 brief 只有这一句 —— 这就是"判定者是代码不是模型"在真模型上的样子。
- 第 2 轮模型把台账清成 3/3 done，第 3 轮判定 `satisfied`，`Result`：3 轮 · 2m48s · 198k input / 6.9k output。
- 唯一没兑现的是判定通过后的**整份 spec 复核**：工作目录不是仓库，`vcs.WorktreeDiff` 报
  `not a git repository`，它自己打印了"复核没跑成，结论只建立在命令上"。这条仍欠（见 README「未实现」）。

**停滞那趟**（验收里放一条无论如何过不了的 `test -e /no/such/path/ever`，`maxRounds=5`）：
第 3 轮停，`结束：stalled · 3 轮 · 用时 7m24s`，非零退出，并把缺什么直接说出来
（`连着 2 轮判定没有任何变化（缺：验收命令没过：test -e /no/such/path/ever 退出 1）`）。
没有转到 `maxRounds` 把额度烧满。这一趟里 provider 返回了两次
`403 insufficient_quota`（免费额度耗尽），回合失败**没有**让循环误判成收敛——它照旧只认命令与台账。

**信任边界那趟**：`-yolo` 起一条没批准过的 quest，期望第一轮就停、给出清单、一个回合都不买。
`-yolo` 起先撞出的**是一个真漏洞**：`bypassPermissions` 的 `{*, *, Allow}` 把 `acceptance` 的 ASK 地板
冲掉，judge 于是真的执行了未批准的命令。修法是这条判断不再问 `Check`（模式能把它兜宽），改问
`ApprovedExactly` —— 只认"有人为这条命令字符串留过 yes"，见 `internal/policy/policy.go`、
`internal/session/actor.go:CheckAcceptance`、测试 `TestQuestApprovalIsNotAWidenablePermission` 与
`TestApprovedExactlyIgnoresTheBypassCatchAll`。修完后同样一趟：
`结束：unapproved · 1 轮 · 用时 0s`，两条命令 `未运行（unapproved）`，非零退出。

---

### 完成后的副产品

跑完 §3–§5，README「未实现」里那三段"未经实机运行验证"各自要么删掉、要么改成"已于 <日期> 在 <内核/镜像> 验证，证据见 <链接>"。**欠账清单变短的过程，就是这个计划的全部产出。**
