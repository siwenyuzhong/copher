# Copher 桌面应用

仓库里有**两套可并行的桌面壳**，打开的是同一个 copher 后端与同一份 Web UI，会话数据也共用：

- **Tauri 版**（本文档，`src-tauri/`）：Rust + Tauri 2，`npm --prefix desktop run build:*` 构建。
- **MyGo 版**（`mygo/`）：纯 Go + [MyGo](https://github.com/egoist/mygo)，`./desktop/mygo/build-mygo.sh build` 构建。两者端口段错开（Tauri 42090–42109，MyGo 42110–42129）、状态文件隔离，可同时安装运行，互不干扰。详见 `desktop/mygo/README.md`。

以下 Tauri 版说明保持不变。

---

Tauri 2 的原生窗口 + 把 `copher serve` 作为 sidecar 拉起来。窗口里显示的就是仓库自带的
Web UI（`web/`，`go:embed` 在 copher 二进制内），所以桌面端没有第二套前端，也没有第二份
会话数据：它打开的是 TUI 与 CLI 一直在用的那个库。

```
Copher.app
├── Contents/MacOS/copher-desktop     # 壳：Rust，只管进程、窗口、托盘
└── Contents/MacOS/copher             # sidecar：go build ./cmd/copher（含嵌入的 UI）
```

壳不做任何业务。它只做四件事：在 42090–42109 里挑一个空闲端口（尽量沿用上次那个，见「运行时行为」）、生成一个随机 token、用 `-addr/-token/-dir`
拉起 sidecar、把 `<address>/#token=…` 装进窗口。前端首访时会把 `#token=` 写进
`localStorage` 并用 `history.replaceState` 抹掉 fragment，因此之后所有请求都是同源相对路径。

## 开发

```bash
npm --prefix web ci && npm --prefix web run build   # 产出 internal/httpapi/ui/（会被 embed）
npm --prefix desktop ci
npm --prefix desktop run dev                        # 先 go build sidecar，再 tauri dev
```

`desktop/scripts/prepare-sidecar.mjs` 在 `internal/httpapi/ui/` 缺少 `index.html` 或 `_next/`
时会直接失败——否则打出来的包会 embed 进占位页，装好后是个空白窗口。

可用的环境变量（都会传给 sidecar）：

| 变量 | 作用 |
| --- | --- |
| `COPHER_WORKSPACE` | 跳过首次启动的「选择工作目录」弹窗。脚本化启动/打包验证必需 |
| `COPHER_DB` | 覆盖数据库路径。不设就是与 TUI/CLI 共用 `app.DBPath()`，这是默认且期望的行为 |
| `COPHER_DESKTOP_STATE` | 壳自己的文件（日志、`copher-desktop.json`）放这个目录，且此进程不再受 single-instance 接管、也不读写窗口位置。macOS 上 Tauri 的路径 API 走 `NSHomeDirectory`、不认 `$HOME`，所以打包验证只能靠它把真实 home 隔出去 |

调试期想看前端，直接开 sidecar 的日志：`tail -f ~/Library/Logs/com.copher.desktop/copher-serve.log`
（Linux `~/.local/share/com.copher.desktop/logs/`，Windows `%LOCALAPPDATA%\com.copher.desktop\logs\`）。里面每次
启动都会记一行 `pid / addr / dir` 与最终生效的 `PATH`。

## 打包

```bash
npm --prefix desktop run build:mac      # app + dmg
npm --prefix desktop run build:linux    # deb
npm --prefix desktop run build:win      # nsis
npm --prefix desktop run verify         # 对着产物做一次冒烟测试
npm --prefix desktop run verify:terminal # 用真的 sidecar 跑一遍终端协议
```

产物在 `desktop/src-tauri/target/release/bundle/`。三平台只能在各自系统上打：`deb`/`nsis`
的打包器需要本机的 GTK/WebView2 工具链，交叉打包不在范围内。

`verify` 检查的是「装上去能不能用」而不是「文件在不在」：dmg 能挂载且里面有 `Copher.app`、
sidecar 真的进了 bundle、用临时 `HOME` 起得来、`/healthz` 免 token 返回版本号、`/api/*`
无 token 是 401、只有一个进程在监听、sidecar 的命令行里确实带着 `-terminals`、token 没有
写进日志、窗口标题是 Copher、`SIGTERM` 之后没有残留进程且端口已释放。
它用临时 `HOME` 跑，所以不会碰开发机上的偏好设置、窗口状态或真实数据库。跑之前先确认没有别的 Copher
实例活着：单实例插件会把这次启动变成「聚焦已有实例」，脚本连的那个地址随旧实例一起没了，报出来的是
`ECONNREFUSED` 而不是打包真有问题。

`verify:terminal` 需要 Node 22.6+ 与先跑过一次 `npm run sidecar`。它不用浏览器，而是把
`web/src/lib/terminal.ts` 本文件（连同 `api.ts`）拷进临时目录、用 `--experimental-strip-types`
直接跑起来，对着一个临时目录里的 `copher serve -terminals` 走完一次生命周期：空列表 → spawn →
握手拿到尺寸 → 按键进、输出出 → resize 落到服务端 → 断开后重连能从环形缓冲重放 → kill →
程序退出时只回一个 `exit` 帧。这样前端协议不再只能靠人手工点。

macOS 上未签名的构建会被 Gatekeeper 拦一次（右键 → 打开）。本机要出可分发的包需要
`APPLE_SIGNING_IDENTITY` 与证书相关 secret；CI 在没有这些 secret 时照样产出未签名包。

## 图标

`web/public/icon.svg` 是唯一来源：

```bash
npm --prefix desktop run icons          # sharp 栅格成 1024² → tauri icon
```

它会写 `desktop/src-tauri/icons/`（已提交）和 `desktop/icon-source.png`（已 gitignore）。

## 运行时行为

- **端口**：只在 42090–42109 这 20 个里挑，先试上次那个（`copher-desktop.json` 里的 `port`，在区间内且
  `bind` 得到就用），否则取区间里第一个空闲的；20 个全被占才退回 `bind(127.0.0.1:0)` 的临时端口，并在
  `copher-serve.log` 记一句——临时端口不在壳的授权列表里，页面内的壳菜单会失灵。为什么是这个区间：窗口加载的是
  remote origin，`capabilities/default.json` 只能按 origin 授权，写 `http://127.0.0.1:*` 等于把这套 IPC
  给任何一个先占住某个本地端口的进程。为什么粘住端口：WKWebView 的 `localStorage` 按 origin 分家，而 origin
  含端口——每启动一次换一次端口，主题、语言、会话栏收起这些偏好就等于每次启动都清空。这里有处理论上的竞态（别人可能抢走），
  所以健康检查失败会换一个端口重试一次，而不是去解析 `copher serve` 打印的启动文本。区间与那份 capability
  的一致性由 `cargo test` 里的一条用例锁住。
- **只听 127.0.0.1**，随机 token。`/healthz` 与 UI 资源免 token，其余 `/api/*` 必须带 token。
- **token 走 fragment**：导航的是 `…/#token=…`。浏览器从不把 fragment 发给服务器，所以这一趟既不留进
  sidecar 的访问日志，也不可能被页面上某次跳转的 `Referer` 带出去；前端读到它就存进 localStorage 并
  `replaceState` 抹掉。CLI 打印的 `/?token=` 那条入口原样不动（README 已声明它会进浏览器历史）。
- **文档级 CSP 在 Go 端**：`tauri.conf.json` 里的 `csp` 只作用于 tauri origin，本页是
  `http://127.0.0.1:<port>`，所以策略得由 `internal/httpapi/csp.go` 写在每个 HTML 文档响应上。目前是
  Report-Only：`default-src 'self'`、`frame-ancestors 'none'`、`object-src 'none'`，加上这份 Next 静态导出
  自己就有的两处 `unsafe-inline`（引导脚本与内联样式）。违规由浏览器 POST 到 `/api/csp-report`，同一条只写一次
  日志、总量封顶（那条路由免 token，因为浏览器发报告时身上没有凭据）。转成强制策略是换一个 header 名。
- **工作目录**：首次启动弹目录选择器（`COPHER_WORKSPACE` 可旁路，脚本与打包验证就靠它），选中结果存
  `appData/copher-desktop.json`。之后有两个入口换目录：输入框下方那枚工作目录标签（只在桌面壳里可点）和托盘的
  「选择工作目录…」，两条都走 `tray::change_workspace`——弹原生选择器、写设置、再 `reconnect()`：**先**杀
  旧 sidecar、**后**在新目录上起一个（新 token，端口能复用就复用），然后 `serve()` 把窗口导航过去。导航带的是新
  `#token=`，所以前端 `api.ts` 会顺手把 localStorage 里的旧 token 换掉；取消选择器就什么都不发生。
  先杀后起留了一小段空档，但页面紧接着就重载，所以看到的是刷新而不是错误页。
  换目录**不改数据库位置**：换的只是 `-dir`（也就是 project 归属），历史会话都还在原来的库里。
- **页面能调壳的哪条命令**：窗口加载的是 remote origin，所以自定义命令必须同时出现在 `build.rs` 的
  `AppManifest::commands` 与 `capabilities/default.json` 的 `allow-<命令名>`（下划线写成连字符）里，缺一条
  就被 Tauri 的 ACL 挡在 Rust 之外，前端只会收到一句 `Command ... not allowed by ACL`。目前只有
  `choose_workspace` 这一条。
- **`-terminals`**：壳给 sidecar 的命令行里带这个 flag，`/api/terminals*` 才存在。它是整个 HTTP API
  里唯一一条「运行一个权限引擎没过问的程序」的路由，所以服务端默认不注册（`server.terminals` 为假时
  连路由都没有），只有这个只听回环、token 由壳自己生成的调用方显式打开。起进程仍走 `terminal` 工具
  同一套 launcher 与 sandbox，`shell.maxTerminals` 与工作区边界一并生效。
- **应用内终端**：右侧抽屉的「终端」入口（`web/src/components/panels/TerminalPanel.tsx` + xterm.js）
  连的就是上面那条 WebSocket。入口只在桌面壳里出现（浏览器里 `window.__TAURI__` 不存在就不画这个按钮），
  因为换到一个普通的 `copher serve` 上它只会拿到"没有开放"。关标签页不杀程序：重开面板会带游标回到
  那块 1 MiB 环形缓冲里续读。
- **文件预览**：图片、markdown、高亮文本之外，PDF 走 `<iframe>`、音视频走 `<audio>/<video>`，用的都是
  `/api/fs/raw` 那条自带 `?token=` 的直链（服务端 `http.ServeFile` 按扩展名给 Content-Type，也支持 Range，
  所以拖动进度条可用）；docx 由 mammoth 转 HTML、DOMPurify 净化后才进 DOM，两个库都是点开对应文件才
  动态加载。
- **退出**：壳正常退出会 kill sidecar。壳被 `kill -9`/崩溃时，sidecar 靠 `cmd/copher` 里的
  `watchParent`（2 秒轮询 `getppid()`）自行收尾，不会留下一个握着端口和 token 的孤儿进程。
  Windows 上没有这个父子语义，因此不做——Windows 的壳退出走的是自己的 kill 路径。
- **PATH**：Finder 启动的 `.app` 只有 `/usr/bin:/bin:/usr/sbin:/sbin`，agent 用到的
  `git`/`ripgrep`/`node` 一个都找不到。`desktop/src-tauri/src/env.rs` 会补
  `/opt/homebrew/bin`、`/usr/local/bin`、`~/.local/bin`（Windows 补常见 git 路径），只加存在的目录。
- **关闭窗口**：默认退出应用。托盘里的「关闭窗口时留在托盘」打开后，关窗只是隐藏——因为托盘
  图标找不到的应用等于消失的应用，所以这个开关默认是关的。
- **开机自动启动**：默认关，托盘里开。macOS 用 Login Item（`MacosLauncher::AppleScript`）。
  注意 `tauri dev` 会把**当前调试二进制**注册成登录项；在开发机上打开这个开关后，记得关掉或
  重新构建，否则下次登录会拉起一个指向 `target/debug/` 的旧壳。
- **窗口状态**：尺寸位置由 `tauri-plugin-window-state` 记忆。
- **系统通知**：一轮任务结束（或失败）时由前端 `web/src/lib/desktop.ts` 触发，浏览器里是 no-op。

## 自动更新：自制清单 + 替换二进制

没有用 Tauri 的签名 updater，也没有 GitHub Releases：更新通道是 `internal/update`，读
`https://www.copher.me/update/latest.json`（`COPHER_UPDATE_URL` 可覆盖，测试与镜像都走它），
按 `GOOS-GOARCH` 取该平台的**裸二进制**，校验 sha256 后 rename 覆盖正在运行的可执行文件。
运行中的进程继续用旧 inode，新版本在下次启动生效。桌面壳里 sidecar 的二进制在 `.app` 内，
所以设置页更新完成后要由壳重启（`restart_app` 命令，`RunEvent::Exit` 会先关掉旧 sidecar）。

入口有三处，都走同一个包：

- CLI：`copher update`（检查并安装）、`copher update -check`（只看）、`-json` 机器可读；
- TUI：`/update`（检查并安装）、`/update check`（只看）；
- 桌面设置页：「检查版本」→ 有新版本时「一键更新」→「重启应用」。

发布：在 mac 上跑 `scripts/make-latest-json.sh [版本]`——自动交叉编译终端裸二进制
（darwin-arm64/amd64、windows-amd64，暂时不做 linux）、打桌面 mac arm64/x64 的 .dmg 与
windows x64 的 nsis 安装包，并生成清单，产物都在 `dist/update/`，整个目录传到服务器的
`/update/` 即可。版本号以参数为准，自动同步 Go 与桌面四处。清单格式：

```json
{
  "version": "1.0.0",
  "notes": "这一版改了什么",
  "pub_date": "2026-11-11T10:00:00Z",
  "platforms": {
    "darwin-arm64": {"url": "https://www.copher.me/update/copher-1.0.0-darwin-arm64", "sha256": "<hex>"},
    "darwin-amd64": {"url": "https://www.copher.me/update/copher-1.0.0-darwin-amd64", "sha256": "<hex>"},
    "windows-amd64": {"url": "https://www.copher.me/update/copher-1.0.0-windows-amd64.exe", "sha256": "<hex>"},
    "darwin-arm64-desktop": {"url": "https://www.copher.me/update/Copher_1.0.0_aarch64.dmg", "sha256": "<hex>"},
    "darwin-amd64-desktop": {"url": "https://www.copher.me/update/Copher_1.0.0_x64.dmg", "sha256": "<hex>"},
    "windows-amd64-desktop": {"url": "https://www.copher.me/update/Copher_1.0.0_x64-setup.exe", "sha256": "<hex>"}
  }
}
```

`version` 按点分段做数值比较（`2026.11.9 < 2026.11.10`），`sha256` 缺省时不校验——别缺省。
`platforms` 里没有当前平台的条目时，检查会如实说没有可下载的包，不会装错架构。
带 `-desktop` 后缀的三条是安装包链接，只给 `copher.me/update` 下载页列出来用：更新器只按
`GOOS-GOARCH` 精确查键，永远取不到它们；桌面端「一键更新」下载的仍是裸二进制。
清单与二进制放在 `/update/` 子目录，和官网首页互不影响。macOS 分发仍需要签名与公证，
替换二进制不会改变 Gatekeeper 的判定；Windows 上先 rename 成 `.old` 再覆盖，因为那边不允许
直接替换运行中的可执行文件。

## CI

`.github/workflows/desktop.yml`：`macos-14` / `ubuntu-22.04` / `windows-latest` 三个 job，
先 `web` 构建（喂给 embed）→ `npm ci`（desktop）→ `prepare-sidecar` → `tauri build` → `verify`
→ `upload-artifact`。签名步骤全部由 secret 是否存在守卫。现有 `.github/workflows/ci.yml`
（纯 Go）不受影响。
