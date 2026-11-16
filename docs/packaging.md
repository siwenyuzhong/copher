# 打包：二进制、Web、桌面，以及每条命令在哪个目录跑

README 讲"怎么跑起来"，`desktop/README.md` 讲桌面壳的行为，`docs/verification-plan.md` 讲验证欠账。
这个文档只做一件事：**把三条打包路线的命令按顺序列全，并写明每条命令的工作目录**——因为它们的
执行目录不一样（仓库根 / `web/` / `desktop/`），而搞错的后果不是报错，是打出一个空白窗口或者
一个装着旧界面的包。

## 0) 先记住这条依赖链

```
web/ 源码 --next build（静态导出）--> web/out --scripts/sync.mjs--> internal/httpapi/ui/
   --//go:embed all:ui--> copher 二进制 --prepare-sidecar.mjs--> desktop/src-tauri/binaries/copher-<triple>
   --tauri build--> Copher.app / .dmg / .deb / .exe
```

- `internal/httpapi/ui/` 是**签入仓库的构建产物**（`.gitignore` 里排除的是 `web/out`、`web/.next`、
  `web/node_modules`，不是它）。所以裸 `go build` 不需要 Node：新 clone 直接就能出完整二进制，
  界面是签进去的那一版。**只有改过 `web/` 才需要重跑导出**，否则二进制里还是旧界面。
- 嵌入靠 `internal/httpapi/ui_embed.go` 的 `//go:embed all:ui`。`all:` 前缀不是可选的：产物根下有
  `_next/`，而 embed 的通配模式默认跳过以 `_` 和 `.` 开头的名字，少了 `all:` 整个前端资源都进不了
  二进制——`internal/httpapi/ui_assets_test.go` 钉住这一点。
- 桌面端不做前端构建：`desktop/scripts/prepare-sidecar.mjs` 只检查 `internal/httpapi/ui/` 里有没有
  `index.html` 与 `_next/`，缺了**直接失败**（不是警告）。它宁可不让你打出一个装好是空白窗口的包。

所以顺序永远是：**（改过前端就先）导出 web → 打二进制 → 桌面 sidecar → tauri build**。

仓库里**没有 Makefile / justfile**：日常开发的可复用入口是 `web/package.json` 与
`desktop/package.json` 的 npm 脚本，其余就是下面这些直接命令。**发布打包有一条命令**：
`scripts/make-latest-json.sh [版本]`（mac 上跑）自动交叉编译终端二进制（darwin-arm64/amd64、
windows-amd64）、打桌面 mac arm64/x64 的 .dmg 与 windows x64 的 nsis 安装包（cargo-xwin 交叉，
缺的工具链自动装），最后生成 latest.json，产物都在 `dist/update/`；暂时不做 linux。
清单的 `platforms` 同时收裸二进制（`GOOS-GOARCH`，自更新用）和带 `-desktop` 后缀的安装包
（下载页列出用），所以官网 `/update` 页面能一次看到全部六个文件。
顶层 `scripts/` 其余五个里，`install-makensis-macos.sh` 是上面这条命令的辅助（macOS 上编一份
可用的 `makensis`，缺了会被自动调用，见第 3 节第 6 条），其余四个（`sandbox_acceptance.sh`、
`tenant_e2e.sh`、两个 daemon 冒烟）是**验收脚本不是打包脚本**——它们要求 `bin/copher` 已经存在，
缺了就让你回去跑第 1 节那条 `go build`。抄进 CI 时照 CI 的做法给每一步声明 `working-directory`，而不是把 `cd` 串起来——
两条路线的目录不一样，串 `cd` 一旦中间失败就停在错误的目录里。

## 1) 二进制（CLI / TUI / serve，内含 Web UI）

**工作目录：仓库根。**

```bash
# 目录：仓库根
go build -o bin/copher ./cmd/copher        # 本机架构；产物里已嵌好 UI
go install ./cmd/copher                    # 装到 $GOBIN
./bin/copher --help
```

`bin/` 在 `.gitignore` 里，所以打出来的东西不会误提交。

交叉编译矩阵——整条模块图**没有 cgo**（sqlite 是纯 Go 的 `modernc.org/sqlite`），所以
`CGO_ENABLED=0` 是"让交叉构建可复现"而不是"让它勉强能过"：

```bash
# 目录：仓库根
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o bin/copher-darwin-arm64    ./cmd/copher
CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -o bin/copher-darwin-amd64    ./cmd/copher
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o bin/copher-linux-amd64     ./cmd/copher
CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -o bin/copher-linux-arm64     ./cmd/copher
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/copher-windows-amd64.exe ./cmd/copher
```

**验证强度要如实说**（README 的「已实现与未实现」是权威措辞，这里只是把它们和命令对上）：

- **linux/arm64 是交叉编出来、在真内核上跑过的**：`docs/verification-plan.md` §3 的 Lima 流程就在
  macOS 宿主上做上面那条 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath`，把
  `bin/copher-linux-arm64` 拷进 Ubuntu 24.04 VM 跑完沙箱验收（PASS=23 FAIL=0 SKIP=2）。
  CI 的 amd64 两档（22.04 / 24.04）也各跑一遍。
- **windows 只做到编得过 + `go vet` 得过，未经实机运行**。要交叉核对时配套的是
  `GOOS=windows go vet ./cmd/copher ./internal/shell ./internal/tool`，不是"跑一下"；
  shell/PTY 分支的 `pty_other.go` 同样算"代码级完成"。

服务与容器：

```bash
# 目录：仓库根
export COPHER_TOKEN="$(openssl rand -hex 24)"
./bin/copher serve -addr 127.0.0.1:4096 -dir . -db ./copher.db   # 浏览器打开 http://127.0.0.1:4096/

docker build -f deploy/container/Dockerfile -t copher:latest .    # 整个 copher 进容器
bash deploy/container/run.sh
```

镜像构建也**不碰 Node**：`.dockerignore` 排掉 `web/` 与 `desktop/`（合计约 6.5GB，其中真正需要的
只有签入的 `internal/httpapi/ui`），编译阶段按 BuildKit 的 `TARGETOS/TARGETARCH` 交叉，
运行阶段按目标架构装工具链。国内网络下默认走 `goproxy.cn` 与 `mirrors.aliyun.com`
（`--build-arg GOPROXY=… --build-arg APT_MIRROR=…` 换回官方源，理由与实测数字写在 Dockerfile 头注释里）。

## 2) Web 版

**它不是独立交付物。** `web/` 是 Next.js + React + Tailwind 的**静态导出**
（`next.config.ts` 里 `output: "export"`、`images.unoptimized`、固定 `generateBuildId: "copher"`），
产物同步进 embed 目录后跟着二进制走。

```bash
# 方式 A：目录：仓库根/web
cd web
npm ci
npm run build          # = next build && node scripts/sync.mjs（落 ../internal/httpapi/ui/）
cd ..

# 方式 B：目录：仓库根（等价写法，README 与 desktop/README.md 用的是这套）
npm --prefix web ci
npm --prefix web run build
```

只要动了 `web/`，导出之后**必须重打二进制**，否则跑的还是嵌入的旧界面：

```bash
# 目录：仓库根
go build -o bin/copher ./cmd/copher
```

单独把 `web/out` 扔到别的静态站上跑不起来，不是配置问题而是设计如此：`web/src/lib/api.ts` 的每个请求
（含 SSE 的 `new URL(..., location.origin)`）都走**同源相对路径**，所以它必须与某个 `copher serve`
同一个 origin——或者由反代把两者拼成一个 origin。token 走 `Authorization: Bearer`，
`/?token=…` 是合法入口（会进浏览器历史与代理日志，这条只留给本机端口）。

开发时两个进程分开跑，目录各是各的：

```bash
# 终端 1，目录：仓库根
./bin/copher serve -addr 127.0.0.1:4096 -dir . -db ./copher.db

# 终端 2，目录：仓库根/web
npm run dev            # Next dev server 在 :3000
```

dev server 把 `/api/*` 与 `/healthz` 代理到 `COPHER_API_PROXY`，默认 `http://127.0.0.1:4096`
（`next.config.ts` 的 `rewrites`，只在 dev 生效，export 构建忽略它）。

## 3) 桌面版（Tauri 2 壳 + sidecar）

前置：本机 Rust（`rustc -vV` 的 host triple 决定 sidecar 名字）、Node、**以及 `internal/httpapi/ui/`
已经有真实导出**。所以第一步在仓库根：

```bash
# 目录：仓库根（只有改过前端时才必要，但打上无害）
npm --prefix web ci && npm --prefix web run build
```

之后进 `desktop/`：

```bash
# 目录：仓库根/desktop
npm ci
npm run dev                     # 先 go build sidecar，再 tauri dev
npm run build:mac               # .app + .dmg
npm run build:linux             # .deb
npm run build:win               # nsis 安装包
npm run verify                  # 对产物做冒烟测试（临时 HOME，不碰你的库）
npm run verify:terminal         # 用真 sidecar 走一遍应用内终端协议（需要 Node 22.6+）
npm run icons                   # 改了 web/public/icon.svg 才要跑
```

留在仓库根的等价写法（`desktop/README.md` 用的是这套；CI 不用 `--prefix`，它给每一步单独写
`working-directory: web` / `working-directory: desktop`，落点是同一回事）：

```bash
# 目录：仓库根
npm --prefix desktop ci
npm --prefix desktop run build:mac
npm --prefix desktop run verify
```

产物在 `desktop/src-tauri/target/release/bundle/`；`npm run build` 不带平台后缀时按
`tauri.conf.json` 的 `bundle.targets`（`["app","dmg"]`，Linux/Windows 由
`tauri.linux.conf.json` / `tauri.windows.conf.json` 覆盖）。

`build*` 与 `dev` 都会先跑 `npm run sidecar`，也就是 `scripts/prepare-sidecar.mjs`：它按
`rustc -vV` 的 host triple 反推 `GOOS/GOARCH`（`x86_64→amd64`、`aarch64/arm64→arm64`、`i686→386`），
以 `CGO_ENABLED=0` 在仓库根执行 `go build -o desktop/src-tauri/binaries/copher-<triple>[.exe] ./cmd/copher`，
对应 `bundle.externalBin: ["binaries/copher"]`——声明的是去掉 triple 的名字，Tauri 按当前 target 补上
后缀去找那个文件；本机一台 arm64 Mac 上打出来的就是 `binaries/copher-aarch64-apple-darwin`（该目录本身
在 `.gitignore` 里）。交叉驱动时可用 `TAURI_TARGET_TRIPLE` 显式指定；
猜错的后果是"别人机器的二进制挂上别人的名字"，只有运行时才炸，所以这里宁可反推。

六条会咬人的：

1. **三平台不能在一台机器上打全**。`deb`/`nsis` 的打包器要本机 GTK / WebView2 工具链，交叉打包不在
   范围内。CI（`.github/workflows/desktop.yml`）因此是 `macos-14` / `ubuntu-22.04` /
   `windows-latest` 三个 job（`fail-fast: false`），每一步各自声明 `working-directory`，顺序都是：
   web 构建 → `npm ci`（desktop）→ `npm run sidecar` → `npx tauri build --bundles app,dmg|deb|nsis` →
   `npm run verify` → `npm run verify:terminal` → 上传产物。
2. **`verify` 之前先确认没有别的 Copher 实例活着**。单实例插件会把这次启动变成"聚焦已有实例"，
   脚本连的那个地址随旧实例一起没了，报出来的是 `ECONNREFUSED`，而打包其实没问题——这是一次真假红。
   `verify` 用临时 `HOME`，所以不碰开发机的偏好、窗口状态或真库；它查的是"装上去能不能用"：dmg 能挂载
   且里面有 `Copher.app`、sidecar 真的进了 bundle、`/healthz` 免 token 返回版本号、`/api/*` 无 token
   是 401、只有一个进程在监听、sidecar 命令行里确实带 `-terminals`、token 没写进日志、窗口标题是
   Copher、`SIGTERM` 之后没有残留进程且端口已释放。
   顺带一条本机才会遇到的：手敲 `./bin/copher serve` 会读你的用户配置，若里面某个 provider 的
   apiKey 是用另一把 master key 密封的，那条 provider 会以「未配置」起来并在启动时警告一句
   （`copher secrets status` 说是哪一条）——这不是打包问题，
   `verify` 用临时 `HOME` 所以绕得过，自己试跑也照样带上一个空 `HOME`。
3. **签名**。本机要出可分发的 macOS 包需要 `APPLE_SIGNING_IDENTITY` 与证书相关 secret；CI 在没有
   这些 secret 时照样产出**未签名**包，本机首次打开会被 Gatekeeper 拦一次（右键 → 打开）。
   `verify:terminal` 需要先跑过 `npm run sidecar`；它在 Windows 上整个跳过（`if: runner.os != 'Windows'`，
   理由是那半边的 pty 分支从未在真主机上跑过，红叉只会报平台而不是代码），在 macOS 上是
   `continue-on-error`——所以这条绿灯真正的强度来自 Linux job。它跑的是 `web/src/lib/terminal.ts`
   本文件（拷进临时目录、`--experimental-strip-types` 直接执行），所以那个文件的 `openTerminal`
   签名一变，`desktop/scripts/verify-terminal.mjs` 的调用点必须跟着改：它不在 `web/` 的 tsconfig
   范围里，类型检查不会替你发现，只在跑到 `ev.ready` 时炸一句 `Cannot read properties of undefined`。
4. **自动更新是自制通道**：`internal/update` 读 `https://www.copher.me/update/latest.json`
   （`COPHER_UPDATE_URL` 可覆盖），按 `GOOS-GOARCH` 下载裸二进制、校验 sha256、rename 覆盖自身；
   入口是 `copher update [-check]`、TUI `/update` 与桌面设置页的「检查版本 / 一键更新」。
   没有用 Tauri 的签名 updater，也不需要 GitHub Releases。发布目录结构、清单模板与
   「装完必须重启壳」的原因写在 `desktop/README.md`，本文件不复制一遍——细节（端口粘住的原因、
   `-terminals` 为什么默认关、托盘与登录项、PATH 补偿）也一律以 `desktop/README.md` 为准。
5. **壳的版本号必须是严格 semver**。Tauri 在 `tauri.conf.json > version` 上校验严格 semver，日期式版本号里 patch 段的前导零就足以让 `tauri build` 连编译都不开始（`failed to parse config: ... must be a semver string`），所以历史上 `2026.11.08` 这种写法在桌面四处（`tauri.conf.json`、`package.json`、`package-lock.json`、`Cargo.toml` 与 `Cargo.lock` 里那条 `copher-desktop`）要另写成 `2026.11.8`，Go 侧 `internal/version` 则留 `2026.11.08`，同一次发布两种写法。当前版本 `2026.11.10` 的 patch 段没有前导零，本身就是合法 semver，于是 Go 侧与桌面四处统一写 `2026.11.10` 一种写法即可——`.dmg` 文件名、`CFBundleShortVersionString` 与 `/healthz` 报的是同一个串（`verify-packaged.mjs` 仍只断言"有个版本号"，不比对两处相等）。改发布版本时两套位置都要动，漏掉桌面那套不会报错，只会打出一个写着旧版本的窗口；若哪天又回到带前导零的 patch（如 `2026.12.01`），桌面那套必须重新去掉前导零才编得过。

6. **在 macOS 上交叉打 Windows 安装包有两个与代码无关的坑**（`make-latest-json.sh` 已经处理，
   手敲命令时会踩）：
   - **brew 的 `makensis` 3.13 在 macOS 上会崩**：它把 `"wchar_t"` 交给 libiconv，而 macOS 的
     libiconv 认 UCS-2（2 字节），NSIS 自己的 `wchar_t` 是 4 字节；脚本一长，
     `WCToUTF16LEHlpr::Create` 失败，`ExeHeadStringList::add` 抛 `std::bad_alloc`（NSIS bug
     #1333），报错里没有任何上下文。`scripts/install-makensis-macos.sh` 会下 3.13 源码，把
     `Source/util.cpp` 与 `Source/utf.cpp` 里的 `"wchar_t"` 换成 `"UTF-32LE"`，编到
     `~/.local/share/copher-nsis/share/nsis/bin/makensis`；数据目录（`Stubs`/`Include`/`Plugins`）
     仍借 brew 的，目录里只放指向它的链接。
   - **tauri 调 makensis 前会 `env_remove("NSISDIR")`**，所以导出的 `NSISDIR` 对它无效；没有
     `NSISDIR` 时 makensis 取「可执行文件所在目录的上一级」当数据目录。二进制放在
     `<数据目录>/bin/makensis` 正是为了这一步——放在 `copher-nsis/makensis` 时上一级是
     `~/.local/share`，于是报 `reading stub "…/.local/share/Stubs/zlib-x86-unicode"` /
     `error setting default stub`。移动二进制后记得让 `share/nsis` 里保有指向 brew 的
     `Stubs`/`Include`/`Plugins` 链接。
   - **tauri 会校验 NSIS 工具集再去 GitHub 下载**：它检查
     `~/Library/Caches/tauri/NSIS/NSIS.exe` 的 SHA1（`6D45D4E8…`），不符就清空整个 toolset
     重下 `Plugins/x86-unicode/additional/nsis_tauri_utils.dll`；GitHub 不通时表现为
     `failed to bundle project: timeout: global`。brew 的 `NSIS.exe` 哈希正好符合，可以放进去
     跳过 NSIS.exe 的下载；dll 无法本地生成，缺失时按脚本提示从镜像取回并校验
     SHA1 `75197FEE…`。
   另外 crates 下载被 `Cargo.lock` 钉在官方索引上，`CARGO_REGISTRIES_*` 之类的环境变量改不了，
   要换源只能写 `~/.cargo/config.toml` 的 `[source.crates-io] replace-with`。



| 路线 | 工作目录 | 命令 | 产物 | 前置 |
| --- | --- | --- | --- | --- |
| 二进制（本机） | 仓库根 | `go build -o bin/copher ./cmd/copher` | `bin/copher` | Go 1.24+ |
| 二进制（全局） | 仓库根 | `go install ./cmd/copher` | `$GOBIN/copher` | Go 1.24+ |
| 二进制（交叉） | 仓库根 | `CGO_ENABLED=0 GOOS=… GOARCH=… go build -trimpath -o bin/… ./cmd/copher` | `bin/copher-<os>-<arch>[.exe]` | 无 cgo，故无需工具链 |
| 容器镜像 | 仓库根 | `docker build -f deploy/container/Dockerfile -t copher:latest .` | `copher:latest` | Docker/BuildKit |
| Web 导出 | `web/`（或仓库根 `--prefix web`） | `npm ci && npm run build` | `web/out/` → 覆盖 `internal/httpapi/ui/` | Node |
| Web 开发 | `web/` + 另一个终端的仓库根 | `npm run dev` / `./bin/copher serve` | :3000 界面连 :4096 | Node |
| 桌面（mac） | `desktop/` | `npm ci && npm run build:mac` | `src-tauri/target/release/bundle/`（.app + .dmg） | Rust + `internal/httpapi/ui` 非占位 |
| 桌面（linux） | `desktop/` | `npm ci && npm run build:linux` | 同上（.deb） | 同上 + GTK 依赖 |
| 桌面（win） | `desktop/` | `npm ci && npm run build:win` | 同上（nsis） | 同上 + WebView2 |
| 桌面冒烟 | `desktop/` | `npm run verify`（先 `run sidecar`） | 退出码 0 | 无其他 Copher 实例在跑 |
| 终端协议冒烟 | `desktop/` | `npm run verify:terminal` | 退出码 0 | Node 22.6+，已跑过 `run sidecar` |
