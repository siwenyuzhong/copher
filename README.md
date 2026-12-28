<p align="center">
  <a href="https://www.copher.me/">
    <img src="web/public/icon.svg" width="96" alt="Copher">
  </a>
</p>
<p align="center">用 Go 开发的开源 AI 编码工作智能体。</p>

<p align="center">
  <a href="https://github.com/siwenyuzhong/copher/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/siwenyuzhong/copher/ci.yml?style=flat-square&branch=main" /></a>
  <a href="https://www.copher.me/"><img alt="Website" src="https://img.shields.io/badge/website-copher.me-blue?style=flat-square" /></a>
  <img alt="Go" src="https://img.shields.io/badge/Go-1.24-00ADD8?style=flat-square&logo=go&logoColor=white" />
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-MIT-green?style=flat-square" /></a>
</p>

<p align="center">
  <img src=".github/assets/light.png" alt="Copher 桌面应用 · 浅色" width="900" />
</p>

<p align="center">
  <img src=".github/assets/dark.png" alt="Copher 桌面应用 · 深色" width="900" />
</p>

<p align="center">
  <img src=".github/assets/beige.png" alt="Copher 桌面应用 · 米色" width="900" />
</p>

<p align="center">
  <img src=".github/assets/monokai.png" alt="Copher 桌面应用 · Monokai" width="900" />
</p>

<p align="center">
  <img src=".github/assets/pink.png" alt="Copher 桌面应用 · 粉色" width="900" />
</p>

Copher 是一个单二进制的编码智能体：终端 TUI、内置 Web UI 和桌面应用共用同一份会话库。会话、流式输出、工具调用、权限审批、MCP、Skills、子智能体、定时任务和 Git 快照都在里面。接哪家模型由你决定，代码和会话记录留在本机。

---

### 安装

从源码构建（需要 Go 1.24+）：

```bash
git clone https://github.com/siwenyuzhong/copher.git
cd copher
go build -o bin/copher ./cmd/copher
```

内置 `fake/echo` provider，不配任何 API Key 也能完整跑通一个工具回合：

```bash
./bin/copher run -dir . "list files in the current directory"
```

也可以装进 `$GOBIN`：

```bash
go install ./cmd/copher
```

### 桌面应用

从 [copher.me](https://www.copher.me/#download) 下载 macOS / Windows 安装包。

从源码构建：

```bash
npm --prefix web ci && npm --prefix web run build   # 生成嵌入二进制的 Web UI
npm --prefix desktop ci
npm --prefix desktop run build:mac                  # 或 build:win / build:linux
```

桌面壳只是把 `copher serve` 作为 sidecar 拉起来，所以它打开的就是 TUI 与 CLI 在用的那个数据库。

### 快速开始

终端里直接启动 TUI：

```bash
./bin/copher
```

或者启动服务，用浏览器打开内置 Web UI：

```bash
export COPHER_TOKEN="$(openssl rand -hex 24)"
./bin/copher serve -addr 127.0.0.1:4096 -dir .
# 打开 http://127.0.0.1:4096/ ，粘贴上面那枚 token
```

配置是 JSONC，会按全局 `~/.config/copher/copher.jsonc` → 项目 `.copher/config.jsonc` 的顺序合并。在 TUI 里用 `/connect` 接入模型，或直接编辑配置：

```jsonc
{
  "model": "anthropic/claude-sonnet-4-20250514",
  "providers": {
    "anthropic": {
      "type": "anthropic",
      "apiKey": "{env:ANTHROPIC_API_KEY}",
      "models": [
        { "id": "claude-sonnet-4-20250514", "context": 200000, "output": 16384 }
      ]
    }
  }
}
```

### 内置 Agent

| 名称 | 模式 | 说明 |
| --- | --- | --- |
| `build` | primary | 默认，全部工具 |
| `plan` | primary | 只读规划，禁止编辑与 shell |
| `general` | subagent | 通用子智能体 |
| `explore` | subagent | 只读代码库探索 |
| `review` | subagent | 收口前的只读复核 |

用 `/agent <name>` 切换。子智能体由模型通过 `subagent` 工具按需委派；想知道它们在哪一步，用 `@watch-task` 看实时状态。自定义 Agent、Skills 和斜杠命令都是项目里的普通文件。

### 能做什么

- **三种工作环境**：终端 TUI、内置 Web UI、Tauri 桌面壳，共用同一份会话与事件日志
- **任意模型**：OpenAI、Anthropic、Gemini 原生、任意 OpenAI 兼容网关，以及离线 `fake`
<!-- metrics:hook_events=15 --><!-- metrics:hook_config_buckets=15 -->
- **看得见的执行**：思考过程逐行流式上屏，工具卡片带参数与耗时，子智能体进度实时回传
- **权限与安全**：规则化审批、计划模式、只读审计、Linux 下 Landlock/rlimit/seccomp 进程沙箱、每回合 undo 快照
- **可扩展**：MCP（stdio / Streamable HTTP / OAuth）、Skills、自定义命令、事件钩子、插件与 Code Mode
- **离开键盘也在干活**：子智能体、定时任务、事件触发、持久记忆、工作流与 `copher quest`
- **长回合可靠**：上下文自动压缩、429 退避重试、截断续写、SSE 断线重放
- **本地优先**：单个 Go 二进制，SQLite 存储，无 CGO，数据不出本机

### 文档

- [完整使用手册](docs/manual.md)：CLI、配置、API、权限、MCP、插件与全部细节
- [架构与取舍](docs/agent-platform-design.md)
- [打包：二进制 / Web / 桌面](docs/packaging.md)
- 官网：[www.copher.me](https://www.copher.me/)

### 贡献

欢迎提交 Issue 和 Pull Request。发现安全漏洞时请不要开公开 Issue，按 [SECURITY.md](SECURITY.md) 私下报告。

```bash
go test ./...          # 单元与集成测试
go test -race ./...    # 并发相关改动建议跑一遍
```

### 打包须知
```bash
1、纯净版:【Copher Pure】安装包：desktop/mygo
2、Token版:【Copher FreeTokens】安装包：desktop/src-tauri
```

### 许可

[MIT](LICENSE)


