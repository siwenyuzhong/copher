# copher 引擎可嵌入性与内核沙箱可行性评估

> 2026-12-15，基于当前仓库代码实读。结论先行：**copher 有“可嵌入的零件”，但还不是一个可嵌入 SDK；当前沙箱是进程级（macOS Seatbelt / Linux Landlock+rlimit+seccomp+netns）加可选 Docker 容器两层，不是统一内核沙箱。**

## 1. 引擎可嵌入性：现状

`internal/agent.Engine` 的构造是 `New(cfg *config.Config, reg *provider.Registry, tools *tool.Registry, sk *skills.Catalog, log *slog.Logger)`（`internal/agent/engine.go:108`），随后靠一串 `Set*` 注入依赖：`SetSpawner`/`SetFanOut`（:122/:138）、`SetUndo`、`SetHooks`、`SetMemory`、`SetMCP`、`SetWorkflows`、`SetShells`、`SetSandbox`（:177-232）等。单元测试也用这种“裸 Engine + Set*”的方式起回合，说明核心循环本身可以在完整 `app` 之外跑。

但这些都是 `internal/` 下的包，外部 Go 模块无法 import；而且必填参数仍是 `*config.Config`、`*provider.Registry`、`*tool.Registry` 这一整套平台对象，没有稳定的公开 API、版本承诺或生命周期契约。换句话说：**可测试 ≠ 可嵌入；可注入 ≠ SDK。**

一个真实 embedding 要回答的问题目前都没有文档化答案：
- 最小可运行依赖集合是什么？哪些 `Set*` 是可选的、哪些 nil 会在某个分支 panic？
- `core.Host` 的最小实现由谁提供？会话/事件/审批/权限/撤销谁负责持久化？
- 取消语义：一个 embedding 关闭时，正在跑的 shell、后台任务、子会话怎么收尾？
- 升级契约：`config.Config` 加了字段后，embedding 的 TOML 如何兼容？

## 2. 合理的 SDK 化路径（低风险到高收益）

1. **先做 `sdk/` 公开外壳，不改引擎内部**：`sdk.New(ctx, sdk.Options{...})` 负责组装默认 registry/config/log/hooks/memory，返回 `*sdk.Client`；`Client.Run/Session/Close`。所有类型用别名暴露，避免外部直接依赖 `internal`。
2. **把 `Set*` 改为可选依赖的显式文档和默认值**：给每个 `Set*` 标“必填/可选”，`New` 后即可跑最小 fake 模型回合；`SetSandbox`、`SetMCP` 等 nil 路径已有 nil-tolerant 设计，要固化为契约。
3. **定义最小 `Host`**：提供内存版 `core.Host`（事件写内存、审批自动拒绝/回调），让 embedding 不必先跑 SQLite/HTTP 服务。
4. **稳定取消与关闭**：`Client.Close` 统一停 shell/background/subagent/MCP，暴露一次 `Run` 的 context 取消语义。
5. **再谈 Go module 版本**：`sdk` 独立 module 或至少 `sdk/` 目录加 `doc.go` + example test，才能让第三方真正依赖。

这条路径不会要求重写 `Engine.Run`；它的收益是把“平台内部引擎”变成“库”，而不是把库再拆成更小的库。

## 3. 沙箱现状（不要让文档夸大）

仓库里有两套互相独立的东西：

- **进程沙箱**：`internal/shell/sandbox_darwin.go`（`sandbox-exec -p profile`）和 `sandbox_linux.go`（Landlock + rlimit + seccomp + 可选 netns），配置 `shell.sandbox = workspace|strict|off`，平台给不出能力就硬拒绝。它约束“能写哪里、能否联网、占多少资源”，**不约束读取**，不是 VM。
- **Docker 容器沙箱**：`internal/sandbox/manager.go` 的 `New` 会验证 `container.image`、Windows 直接拒绝、docker 不在 PATH/daemon 不应答就启动失败（`manager.go:36-74`）。容器按会话+工作区隔离，默认关。

`deploy/container/README.md:14-19` 的四档表把语义写得很清楚：默认什么都没有；进程沙箱不依赖 docker；阶段二只把模型生成的命令放进容器；阶段一把整个 copher 放进容器。README 应沿用这套说法，不应笼统写“Linux 沙箱”让人误以为有统一内核边界。

## 4. 内核沙箱可行性

**Linux：部分已有，扩展可行但投入大。** Landlock ABI 1 做文件系统写限制，ABI ≥4 可做 TCP bind/connect；rlimit 管资源，seccomp denylist 管系统调用，netns 管网络（需父进程 `clone` 并起 `lo`）。这些都是进程内自约束，对“模型生成的命令”够用，但面对恶意宿主机/同 uid 进程没有强隔离。要更进一步只能走容器/VM/独立 uid，这超出了现有配置模型。

**macOS：只有 `sandbox-exec`（已弃用但可用）。** 没有 Landlock 对应物；要统一跨平台的“内核沙箱”只能落到容器/VM。

**统一结论**：不要把“内核沙箱”当作近期能一键做好的卖点。诚实的路线是：保留并测试现有进程沙箱；把 Docker 容器边界作为需要强隔离时的明确选项；SDK 文档如实写明每一档的边界。

## 5. 与本次优化项的对应

- `engine.go` 拆分只是降低阅读成本，不等于可嵌入性提升；真正缺的是 `sdk/` 公开 API 与最小 Host。
- Hook 全事件和 auto memory 已经是 competitor-parity 级别的补齐；沙箱/SDK 是 copher 相对 OpenCode/pi 仍然落后的地方。
- 低风险优先顺序：SDK 外壳 + 文档 > 沙箱措辞纠正 > 测试矩阵；内核沙箱增强排后。
