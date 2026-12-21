# Copher 桌面版 · MyGo 实现

这是 copher 桌面版的**第二套实现**，基于 [MyGo](https://github.com/egoist/mygo)（纯 Go 桌面框架），与仓库里原有的 `desktop/src-tauri/`（Tauri 2）**并行存在、互不干扰**。用户可按需要构建其中任意一个：

| 版本 | 目录 | 技术栈 | 构建 |
| --- | --- | --- | --- |
| Tauri 版 | `desktop/src-tauri/` | Rust + Tauri 2 + 系统 WebView | `npm --prefix desktop run build:mac` 等 |
| MyGo 版 | `desktop/mygo/`（本目录） | Go + MyGo + 系统 WebView | `./desktop/mygo/build-mygo.sh build` |

两套壳打开的都是**同一个 copher 后端和同一份 Web UI**：它们都拉起 `copher serve` sidecar，窗口加载它提供的 `web/` 前端（由根模块的 `go:embed` 嵌入二进制）。没有第二套前端，也没有第二份会话数据库——桌面版与 CLI/TUI/手机端共享会话。

## 为什么能并行且互不干扰

- **独立 Go module**：`desktop/mygo/go.mod` 的模块名是 `copher-desktop-mygo`，不修改根 `go.mod`，也不 import 根模块的任何包。`go build ./...`（在根目录）不会把本目录算进去。
- **不触碰 src-tauri**：本目录的脚本只写 `desktop/mygo/` 自己的文件；Tauri 的 Cargo 工程、图标、sidecar、打包脚本全部原样保留。
- **端口段错开**：Tauri 版用 `42090–42109`，MyGo 版用 `42110–42129`。两个版本可以同时运行，不会抢端口。
- **状态目录隔离**：MyGo 版把配置、token、日志写到自己的数据目录（`COPHER_MYGO_STATE` 可覆盖），文件名是 `copher-mygo.json` / `copher-serve.log`；Tauri 版用 `copher-desktop.json`。两者不会互相覆盖配置或 token。
- **copher 数据不隔离**：数据库仍是 `app.DBPath()` 指向的那一份，所以无论用哪个桌面版，会话历史都是同一份。

## 环境要求

- **Go 1.27.4 或更高**（MyGo 1.0 beta.14 要求 `>= 1.27.3`；本机用 `g` 管理，脚本会自动找到 `~/.g/go/bin/go`，当前指向 1.27.4）。`GOTOOLCHAIN=auto` 下低于 1.27.3 会自动下载所需版本。
- 系统 WebView：macOS 自带 WKWebView；Windows 10 需 WebView2 Runtime（Win11 自带）；Linux 需 WebKitGTK 6.0。
- `web/` 前端已构建（产出 `internal/httpapi/ui/index.html`）；构建脚本会检查这一点。

已验证：copher 根模块在 Go 1.27.2 下 `go build ./...` 通过、`copher --version` 正常（1.8.20）；本 mygo 项目在 1.27.4 下 `go build ./...`、`go vet ./...`、`go test ./...` 全部通过，并成功打包出 `Copher Pure.app`（含签名的 sidecar）与 dmg。

## 构建与运行

```bash
# 先构建 web 前端（sidecar 会 embed 它）
npm --prefix web ci && npm --prefix web run build

# MyGo 版：构建本机平台的安装包，产物在 desktop/mygo/build/
./desktop/mygo/build-mygo.sh build

# 指定平台（GOOS/GOARCH，逗号分隔传给 mygo build）：
./desktop/mygo/build-mygo.sh build darwin/arm64 darwin/amd64 windows/amd64

# 或开发模式（热重载 Go 代码）
./desktop/mygo/build-mygo.sh dev

# 只构建 copher sidecar 二进制（不打包）
./desktop/mygo/build-mygo.sh sidecar darwin/arm64
```

脚本先把 copher 按平台编到 `resources/<平台>/bin/copher`（如 `resources/darwin-arm64/bin/copher`），mygo 打包时把它放进 app bundle 并签名：macOS 上位于 `Copher Pure.app/Contents/Resources/bin/copher`，运行时由 `App.Path(PathResources)` 定位。`CGO_ENABLED=0` 构建即可（copher 不依赖 cgo）。

首次启动会弹出原生对话框选择工作目录；也可用 `COPHER_WORKSPACE=/path/to/work` 跳过。设置一次后写入 `copher-mygo.json`，之后静默复用。

## 行为对照（与 Tauri 版一致的部分）

- 在端口段内选空闲端口，优先沿用上次端口以保持 webview origin（localStorage / 主题 / 语言 / 手机 token 不丢）。
- 生成 32 字节随机 hex token，通过 URL **fragment** 传给页面（`#token=...`），不进服务器日志、不进 Referer。
- 以 `copher serve -addr 127.0.0.1:<port> -dir <workspace> -token <token> -terminals` 拉起 sidecar，并设 `COPHER_DESKTOP=1` 让它在父进程退出时自行关闭。
- 轮询 `/healthz` 直到 sidecar 就绪才开窗；sidecar 日志写到状态目录的 `copher-serve.log`。
- 窗口关闭时终止 sidecar，避免 bearer token 在进程退出后继续监听。

## 当前范围

这是一个**最小可用**的 MyGo 桌面壳：窗口、sidecar 生命周期、端口/token/工作目录管理、原生目录选择。Tauri 版里那些深度依赖其插件生态的附加能力（唤醒模式悬浮球、全局快捷键、托盘菜单、FreeTokens 网关侧栏、手机代理）没有在本版实现——它们不是"桌面版能否用 copher"的核心，且 MyGo 的对应机制与 Tauri 插件不同。需要这些功能时请继续使用 Tauri 版。
