# 容器化运行（Docker 使用手册）

这份文档写的是**怎么真的把容器这条路跑起来、跑不动时怎么看**。分成两块：先用前面的档位表决定
要不要用 docker，再按阶段一或阶段二各走一节。

当前发行形态**默认不走 docker**：用户不该为了跑 copher 去装 Docker Desktop，也不该自己去
`docker build`。所以这一整套是「你（或愿意折腾的用户）主动要求容器边界」时的操作手册，
配置默认值是关的。

---

## 0. 先决定要不要 docker

| 档位 | 怎么开 | 依赖 docker | 命令跑在哪 | 买到什么 |
|---|---|---|---|---|
| **默认** | 什么都不配 | ❌ | 宿主，你的用户权限 | 什么都没有。`shell.sandbox` 的默认值就是 `off` |
| **进程沙箱** | `"shell": {"sandbox": "workspace" \| "strict"}` | ❌ | 宿主，但被 `sandbox-exec`（macOS）或 Landlock+rlimit+netns（Linux）关住 | 能写哪儿、能不能连网、能占多少资源；**不约束能读什么**，也不是虚拟机级隔离 |
| **阶段二** | `"container": {"enabled": true}` 或 `COPHER_CONTAINER=1` | ✅ **强依赖** | harness 在宿主，**模型生成的命令**在容器里 | 另一套文件系统、进程表、网络命名空间；宿主环境与 API key 不透传 |
| **阶段一** | `bash deploy/container/run.sh` | ✅ **强依赖** | 整个 copher 在容器里 | 这台机器上不该装 copher 用的东西（工具链、运行时、会话库） |

两条不可商量的语义，代码里就写成这样：

- **要求了却给不出 = 启动即失败**。docker 不在 PATH、daemon 不应答、镜像起不来、Windows 宿主
  ——都在 `app.New` 报错退出，绝不退化成「那就在宿主上跑」（`internal/sandbox/manager.go:47-74`）。
- **`sandbox != off` 而平台给不出约束能力，也是硬拒绝**，不会「配上 rlimit 也算沙箱」。

---

## 1. 前置条件与自检

| 条件 | 为什么要 | 怎么确认 |
|---|---|---|
| docker CLI 在 PATH **且 daemon 应答** | 代码用 `docker version` 探 daemon，15 秒超时 | `docker version`（Client 与 Server 两段都要有输出） |
| 磁盘够 | 本镜像 **992 MB**（未压缩），构建期还要 Go 模块缓存 | `docker system df`；不够就 `docker system prune` |
| macOS：工作区在 File sharing 列表里 | 阶段一/二都要以**同一路径** bind 进去 | Docker Desktop → Settings → Resources → File sharing（`/Users/…` 默认就在） |
| Linux：当前用户能访问 daemon | 否则每条 `docker` 命令都要 `sudo`，而 copher 不会替你 sudo | `docker run --rm alpine:3.20 true && echo ok`；失败就 `usermod -aG docker $USER` 后重登 |
| 架构对得上 | 镜像按构建时的目标架构装工具链，跨架构跑（arm64 宿主跑 amd64 镜像）会走模拟层，慢且某些服务不稳 | `docker info --format '{{.Architecture}}'` 与 `uname -m` 对照 |
| **Windows：阶段二不可用** | 工作区要以同一路径挂进去，而容器里的 `/C:/…` 不是宿主的 `C:\…`；代码直接拒绝，不做「换个约定」也不退回宿主 | Windows 上只有阶段一（WSL2 里跑 copher），或走进程沙箱之外的隔离 |

自检五条，跑完就知道该不该往下走：

```bash
docker version --format '{{.Server.Version}}'   # daemon 应答
docker info --format '{{.OperatingSystem}} / {{.Architecture}}'
docker image inspect copher-sandbox:latest --format '{{.Size}}' 2>/dev/null || echo "镜像还没构建"
docker run --rm --network none --entrypoint /bin/sh alpine:3.20 -c 'echo 边界可用'   # 这一条要打印「边界可用」并且没有 Error
df -h "$(docker info --format '{{.DockerRootDir}}')" 2>/dev/null | tail -1
```

rootless daemon 是**未验证**的配置（见第 8 节）：它对 `/proc` 的挂载方式（`hidepid=`）会影响
容器内的 kill，最坏是杀不到，不会杀错别人。

---

## 2. 构建镜像

镜像是**一个 Dockerfile、四个阶段、两个标签**：

| 阶段 | 内容 |
|---|---|
| `build` | Go 编译 copher（跨架构，`CGO_ENABLED=0` 静态；前端产物已 `go:embed` 进二进制，不需要 node 工程） |
| `gotoolchain` | 只取和 `go.mod` 同版本的 Go 编译器搬进运行层（apt 里的 `golang-go` 是 1.19，模型在容器里 `go build` 会撞上版本不符——「装了不能用」） |
| `sandbox` | 工具链层：`git ripgrep fd(→fdfind 软链) jq file tree less vim-tiny procps psmisc time build-essential cmake pkg-config python3+pip+venv nodejs+npm curl wget openssh-client unzip/tar/gzip/xz/zip` |
| `runtime` | 阶段一的运行层：`/usr/local/bin/copher` + 非 root 的 `copher`（uid 1000）账号 + `HOME`/`XDG_*` 指向卷 |

```bash
# 一条命令，两个标签
docker build -f deploy/container/Dockerfile -t copher:latest -t copher-sandbox:latest .
```

**两个标签都要打**。阶段二 `container.image` 的默认值是 `copher-sandbox:latest`；只打
`copher:latest` 的人照着本文开 `container.enabled`，会拿到「镜像不存在」——那是启动即失败、
不退回宿主的那一条，症状像配置错了，其实是构建少打一个标签。`run.sh` 自己构建时就打两个。

### 2.1 构建期的可选项（`--build-arg`）

| ARG | 默认 | 说明 |
|---|---|---|
| `GOPROXY` | `https://goproxy.cn,direct` | 模块代理。**写空等于关掉代理直连**（`GOPROXY=""` 是「不用代理」），那比慢更糟，所以 `run.sh` 只在被显式指定时才传 |
| `APT_MIRROR` | `mirrors.aliyun.com` | 只填**主机名**：`/debian` 与 `/debian-security` 两条路径由基础镜像的 `/etc/apt/sources.list.d/debian.sources` 提供，换主机名同时覆盖两个 suite |
| `GOVERSION` | `1.24.2` | 与 `go.mod` 对齐；换版本要同时确认 `gotoolchain` 那层搬进去的编译器和二进制期望的一致 |
| `RUNTIME_BASE` | `debian:bookworm-slim` | 换基础发行版时，`sandbox` 层的包名与 `fdfind→fd` 软链那步要跟着核 |

默认是国内镜像，因为官方源在这类网络上**构建不完**：同一台机器实测 `go mod download` 走
`proxy.golang.org` 是 159 秒后失败（HTTP/2 `stream error: INTERNAL_ERROR`、
`storage.googleapis.com` 的 `EOF`），走 `goproxy.cn` 是 23 秒成功；`deb.debian.org` 抓索引五分钟
以上，`mirrors.aliyun.com` 的 `Release` 是 0.1 秒。一个请求断掉整个 `RUN` 就红，所以「能通但不稳」
在这一层等于「构建不完」。

这两条通道拉的是**要装进镜像、要进容器执行的代码**，换第三方镜像是供应链上的取舍，所以官方源
写成可显式回到的一项，而不是删掉：

```bash
# 回到官方源
docker build -f deploy/container/Dockerfile \
  --build-arg GOPROXY=https://proxy.golang.org,direct --build-arg APT_MIRROR=deb.debian.org \
  -t copher:latest -t copher-sandbox:latest .

# 经 run.sh 构建时（它只在变量被设置时才传）
COPHER_GOPROXY=https://proxy.golang.org,direct COPHER_APT_MIRROR=deb.debian.org \
  bash deploy/container/run.sh
```

要给别的机器/别的架构分发，用 buildx 出多架构（用户机两种架构都有，单架构镜像在另一边的表现
是「拉到了但跑不动」）：

```bash
docker buildx build --platform linux/amd64,linux/arm64 \
  -f deploy/container/Dockerfile -t <registry>/copher-sandbox:<版本> --push .
```

### 2.2 构建完先确认镜像里有什么

```bash
docker run --rm --entrypoint /bin/sh copher-sandbox:latest -c '
for c in sh sleep timeout git rg node npm python3 pip3 go gcc jq; do
  printf "%-8s %s\n" "$c" "$(command -v $c || echo "缺失")"
done; go version; node --version'
```

`sh`/`sleep`/`timeout` 三项在 Dockerfile 里是**构建失败条件**（有一条 `RUN command -v …`），其余
少了不会报错，只会在使用时缺——`timeout` 缺了容器内的 deadline 兜底就没了（启动时 warn 一条），
`node` 缺了 Code Mode 直接不可用。

### 2.3 能不能换一个现成镜像

可以，`container.image` 就是 `docker run` 的镜像名。硬要求只有三条（阶段二的容器是用
`--entrypoint /bin/sh` + `sleep 3600` 起成一个「机器」的）：

- 有 `/bin/sh`、有 `sleep`
- 有你的项目要用的编译器/运行时（镜像里没有的工具，模型调用就会 `command not found`）
- 镜像内**没有** docker：这一层刻意不装，容器里再套容器要挂宿主 socket，那不是本项目的边界主张

可选：`timeout`（coreutils，容器内 deadline 兜底）、`node`（Code Mode）。集成测试用的就是
`alpine:3.20`（busybox 的 `sh`/`ps`/`kill` 形状都跑过），说明最小镜像完全可用。

### 2.4 构建失败怎么读

| 报错样子 | 原因 | 动作 |
|---|---|---|
| `failed to do request … http: server gave HTTP response to HTTPS client` | 自建 registry 没上 TLS | 配 `/etc/docker/daemon.json` 的 `insecure-registries`，或别用这条路 |
| `Get https://proxy.golang.org/…: dial tcp …` / `stream error: INTERNAL_ERROR` | 模块代理不可达 | 用默认 `goproxy.cn`，或换你网络里通的代理 |
| `E: Unable to fetch some archives` | apt 索引拉不全 | 换 `APT_MIRROR` 主机名 |
| `multiple platforms feature is currently not supported for docker driver` | 要 buildx 多架构但没 builder 实例 | `docker buildx create --use` 或直接 `docker pull` 官方多架构镜像 |
| `ERROR: failed to solve: … not found` | 基础镜像拉不到 | 先单独 `docker pull golang:1.24.2-bookworm`、`debian:bookworm-slim` 确认网络 |
| 构建卡很久没输出 | 首次要装三种运行时的工具链 | 正常；`docker build --progress=plain …` 看细节 |

---

## 3. 阶段一：整个 copher 进容器

`run.sh` 是这一档的入口：探 daemon → 需要时构建 → 改卷属主 → `docker run` 起 copher。

```bash
bash deploy/container/run.sh                              # 当前目录当工作区，起 HTTP 服务
bash deploy/container/run.sh -d ~/code/repo -p 5000       # 指定工作区与宿主端口
bash deploy/container/run.sh -- run -yolo "列出这个仓库的包"   # 一次性命令
bash deploy/container/run.sh -- tui                       # 容器里的全屏 TUI
bash deploy/container/run.sh -- sessions                  # 列会话（库在卷里，跨重启还在）
bash deploy/container/run.sh -h                           # 用法
```

### 3.1 `run.sh` 的全部参数与环境变量

| 命令行 | 环境变量 | 默认 | 作用 |
|---|---|---|---|
| `-d/--dir` | | `$PWD` | 工作区（会转成绝对路径；路径含逗号直接拒绝——`--mount` 用逗号分隔字段，没有转义可言） |
| `-p/--port` | | `4096` | 宿主端口，只绑 `127.0.0.1` |
| `--image` | `COPHER_IMAGE` | `copher:latest` | 镜像标签 |
| `--user` | `COPHER_USER` | 宿主 `id -u:id -g` | `--user`；改成别的 uid 时 bind 挂载里新建的文件就不是你的 |
| `--no-build` | `COPHER_NO_BUILD=1` | 不存在才构建 | 跳过构建；镜像不存在则报错退出 |
| `-- <copher 子命令>` | | `serve` | 传给容器里的 copher；`tui` 会额外给 `-t` |
| | `COPHER_MEMORY` | `8g` | 容器内存上限 |
| | `COPHER_CPUS` | `4` | CPU 上限 |
| | `COPHER_STATE_VOL` | `copher-state` | 状态卷名 |
| | `COPHER_CONFIG_VOL` | `copher-config` | 配置卷名 |
| | `COPHER_EXTRA_ARGS` | | 追加给 `docker run` 的参数，**按空格拆词**，所以只放不含空格的参数 |
| | `COPHER_GOPROXY` / `COPHER_APT_MIRROR` | | 构建期源，见 2.1 |
| | `OPENAI_API_KEY` `ANTHROPIC_API_KEY` `GEMINI_API_KEY` `COPHER_MODEL` | | 只在宿主 shell **已经有**时按变量名透传（传名字不传值，值会留在命令行与 `ps` 里） |
| | `COPHER_TOKEN` | 现场生成 | 服务鉴权 token |

### 3.2 它实际执行的那条 `docker run`

```
docker run --rm -i [-t]
  --label copher.managed=1 --hostname copher
  --network bridge                 # 阶段一是「换台机器跑」，不是「断网跑」：要能访问模型 API
  --cap-drop ALL --security-opt no-new-privileges --pids-limit 1024
  --memory 8g --cpus 4 --user <宿主 uid:gid>
  --mount type=bind,source=$WORKSPACE,target=$WORKSPACE   # 同一路径
  --workdir $WORKSPACE
  --mount type=volume,source=copher-state,target=/home/copher/.local/share
  --mount type=volume,source=copher-config,target=/home/copher/.config
  [--env OPENAI_API_KEY …] [--env COPHER_TOKEN] [--publish 127.0.0.1:PORT:4096]
  copher:latest serve -addr 0.0.0.0:4096
```

服务模式下打印的 URL 带着 token：`http://127.0.0.1:<端口>/?token=…`，值只出现在这一次进程环境里，
不写文件、不进命令行；`/` 返回 200 是给浏览器加载前端用的（`publicAsset`），**所有 `/api/*` 在无
token 时一律 401**——这是实测过的，不是推测。

### 3.3 数据在卷里：备份、迁移、删除

| 位置（容器内 = 卷） | 内容 |
|---|---|
| `/home/copher/.local/share/copher/` ← `copher-state` | `copher.db`（会话库）、`blobs/`、`master.key`（0600，密封 provider 密钥用的主密钥） |
| `/home/copher/.config/copher/` ← `copher-config` | `copher.json*`、`agents/`、skills |

```bash
docker volume ls --filter name=copher
# 备份（打包到宿主当前目录）
docker run --rm -v copher-state:/v -v "$PWD":/out alpine:3.20 tar -czf /out/copher-state.tgz -C /v .
# 迁移到新机器/新卷名
docker volume create new-state && docker run --rm -v copher-state:/src -v new-state:/dst alpine:3.20 sh -c 'cd /src && tar -cf - . | (cd /dst && tar -xf -)'
# 删掉才是清库（--rm 删容器不动卷）
docker volume rm copher-state copher-config
```

卷**不区分工作区**：换 `-d` 还是同一份库，所以历史会话跟着走（会话本身记录的绝对路径属于原来的
工作区，工作区不在了那些路径就读不到）。

`run.sh` 每次启动都会把两个卷**递归** `chown` 成容器 uid 并 `chmod 700`，改完自己 `stat` 复验。
这一步不是洁癖：命名卷第一次挂上时继承镜像里那个目录的属主（1000:1000），而默认以宿主 uid 跑
（macOS 上是 501），对不上的话服务起的第一个动作（建 SQLite 库）就失败，报回来的是
`unable to open database file: out of memory (14)`——措辞把人往内存上引，真正的原因在属主上。
只看卷顶层也不够，`.config/copher/` 是上一轮跑出来的，属主还是 1000。

### 3.4 密钥的三条路，以及一条实话

| 路 | 怎么做 | 后果 |
|---|---|---|
| 透传环境变量 | 宿主 `export OPENAI_API_KEY=…` 再跑 `run.sh` | 只在容器进程环境里，不落盘；`COPHER_EXTRA_ARGS="--env DEEPSEEK_API_KEY"` 可以带别的名字 |
| 容器里配一次 | 容器内设置界面（`/connect`）或 `~/.config/copher/copher.json` | 保存的 key 密封进 `copher-state`，主密钥是容器自己的 `master.key`；重启还在 |
| 从宿主搬配置 | 见下面的 recipe | **只能搬明文 key** |

**从宿主搬进去的那份 key 必须是明文或 `apiKeyEnv`**。宿主上被 `/connect` 保存过的 `apiKey` 是以
`secret:v1:` 开头的密文，主密钥在你的登录钥匙串里；Linux 容器里没有钥匙串、它自己那把
`master.key` 又是另一把，于是那条 provider 会被当成**没配 key** 起来，并在启动时警告一句：

```
WARN a sealed secret cannot be unlocked with this machine's key; it is treated as not configured \
  problem="provider \"deepseek\" apiKey: secret: cannot unlock that value: cipher: message authentication failed"
```

不拒绝启动是为了让你能看见是哪一条（`copher secrets status` 逐条列出来，不打印明文），但结果一样：
那条 provider 在容器里不能用，模型点到它才报缺 key。搬法：

```bash
# 只把明文 key 的 provider 写进卷；密封的那条留在宿主
python3 - <<'PY'
import json, os
d = json.load(open(os.path.expanduser("~/.config/copher/copher.json")))
ok = {k: v for k, v in d["providers"].items()
      if not v.get("apiKey", "").startswith("secret:v1:")}
print("可搬:", sorted(ok) or "没有——全都被密封了，请用下面 apiKeyEnv 那条路")
json.dump({"providers": ok, "model": d["model"]},
          open("/tmp/copher-seed.json", "w"), ensure_ascii=False, indent=2)
PY
docker run --rm -v copher-config:/cfg -v /tmp:/tmp:ro alpine:3.20 sh -c \
  'mkdir -p /cfg/copher && cp /tmp/copher-seed.json /cfg/copher/copher.json && chmod 600 /cfg/copher/copher.json'
rm -f /tmp/copher-seed.json
```

每条 key 都被密封过（在 macOS 上用过设置界面就会这样）就走 `apiKeyEnv`：容器里的配置写
`{"providers": {"…": {"apiKeyEnv": "DEEPSEEK_API_KEY"}}}`，然后让变量真进得去——`run.sh` 按名字
透传的只有 `OPENAI_API_KEY`/`ANTHROPIC_API_KEY`/`GEMINI_API_KEY`/`COPHER_MODEL` 四个，所以要么把
`apiKeyEnv` 写成这四个之一（`DEEPSEEK_API_KEY=… OPENAI_API_KEY=$DEEPSEEK_API_KEY bash run.sh …`），
要么 `COPHER_EXTRA_ARGS="-e DEEPSEEK_API_KEY"` 自己加一条。

一句实话：**阶段一里密钥对模型写的命令是可见的**。整个 copher 与它执行的命令同处一个容器，
`shell` 工具和终端用的是 `os.Environ()`（父进程有什么就继承什么），所以容器里一句 `env` 就能打印
出透传进去的 key，配置文件里那条也读得到。实测（假 key）：`shell` 里 `env | grep -c OPENAI_API_KEY`
答 `1`，Code Mode 里 `process.env.OPENAI_API_KEY` 答 `undefined`——**只有 Code Mode 走白名单**。
阶段一买的是「这台机器上不该装 copher 用的东西」，不是「模型看不到密钥」；要后者必须叠阶段二。

### 3.5 阶段一里面不要再开 `container.enabled`

容器里没有 docker socket，那一配置在启动时会硬失败（这正是它该有的行为）。要双层就挂 socket，
但那等于把宿主执行权交回容器，本目录不提供这种做法的支持。

### 3.6 升级、停止、清理

```bash
# 升级：重建镜像即可，卷不动（历史会话与密钥留下）
docker build -f deploy/container/Dockerfile -t copher:latest -t copher-sandbox:latest .
# 停止：Ctrl-C（--rm 会把容器删掉，卷留着）；托管容器数应该回到 0
docker ps -aq --filter label=copher.managed=1 | wc -l
# 崩溃残留的手工清理
docker rm -f $(docker ps -aq --filter label=copher.managed=1) 2>/dev/null
```

### 3.7 git 在容器里会说「dubious ownership」（macOS 上实测必现）

见 4.11，同一修法（`safe.directory`），阶段一用 `COPHER_EXTRA_ARGS` 传那三个变量。

---

## 4. 阶段二：只把模型生成的命令搬进容器

harness 还在宿主上——文件读写、权限审批、SQLite、provider 调用、模型密钥都照旧——只有真正执行
代码的那一步换了地方。这也是「密钥不进容器」这一条能成立的原因。

### 4.1 开在哪：三个层级，后者覆盖前者

| 层级 | 位置 | 说明 |
|---|---|---|
| 全局 | `~/.config/copher/copher.json` 或 `copher.jsonc`（设了 `XDG_CONFIG_HOME` 就在那里） | 对所有项目生效 |
| 按项目 | 项目根到当前目录逐层的 `copher.jsonc` / `copher.json` / `.copher/config.jsonc` / `.copher/config.json` | `configPaths()` 排在用户配置之后合并，所以**项目覆盖全局** |
| 一次性 | `COPHER_CONTAINER=1`、`COPHER_CONTAINER_IMAGE=…` | 在文件合并之后才应用，**压过配置文件** |

没有命令行 flag，也没有 HTTP 接口/前端开关能改这一项——它是策略，不是会话状态。

### 4.2 字段全表

```jsonc
{
  "container": {
    "enabled": true,
    "image": "copher-sandbox:latest", // 默认值；第 2 节那条 build 同时打了这个标签
    "docker": "",                    // docker 可执行文件，留空用 PATH 上的
    "network": "none",               // 默认 none：连不上宿主也连不上外网
    "memory": "4g", "cpus": 2, "pidsLimit": 512,
    "user": "",                      // 留空 = 宿主当前 uid:gid
    "readOnly": false,               // true 时根文件系统只读，/tmp 与 /var/tmp 是 tmpfs，工作区仍可写
    "env": ["PIP_CACHE_DIR=/tmp/pip-cache"],
    "extraArgs": ["--ulimit", "fsize=1048576"]
  }
}
```

| 字段 | 默认 | 什么时候改 | 改了会怎样 |
|---|---|---|---|
| `image` | `copher-sandbox:latest` | 项目要别的工具链 | 换镜像 = 换可用命令集；本地 tag **不会被自动 pull**（`docker run` 只会去 registry 拉带 registry 地址的 tag），所以自定义 image 要先 `docker build` 或 `docker pull` 出来 |
| `network` | `none` | 要 `pip/npm/go mod download` | `bridge` 让容器能出宿主（daemon 侧走 NAT）；`none` 是**唯一**保证连不上宿主与外网的值，自定义网络名照传给 `--network` |
| `memory`/`cpus`/`pidsLimit` | `4g`/`2`/`512` | 见 4.9 | 超内存是容器内 OOM kill（`Killed`），超 pids 是 `Cannot fork`（原文见排查表） |
| `user` | 宿主 `uid:gid` | 想让文件属主变成别的账号 | 改了这个，bind 挂载里新建的文件就不是你的账号了（默认值正是为此而设） |
| `readOnly` | `false` | 想让模型不能改镜像里的东西 | `--read-only` + `/tmp`、`/var/tmp` 两块 tmpfs；装东西到系统路径、写 `~`（`HOME=/tmp`，所以还好）之外的位置都会失败 |
| `env` | 空 | 要给命令配置值 | 容器存活期都有效的 `-e KEY=VALUE`；这是**唯一**的注入口，宿主环境不透传 |
| `extraArgs` | 空 | 本结构没建模的东西：seccomp 档案、设备、额外挂载 | 追加在镜像名之前，原样传 |
| `docker` | PATH 上的 `docker` | podman/colima 的 socket 想要别的 CLI 或需要 `DOCKER_HOST` | daemon 的连接信息在**宿主环境**里（`DOCKER_HOST` 等），copher 起 docker 客户端时给的是宿主环境，所以这些照常生效 |

`enabled` 时这几条先校验，配错就是启动失败（「半个沙箱比没有更糟，而一个拼错的字段不该悄悄把
命令留在宿主上」）：`image` 不能为空、`cpus` 不能为负、`pidsLimit` 不能为负、宿主不能是 Windows。

### 4.3 什么进容器、什么不进

| 进容器 | 形态 |
|---|---|
| `shell` 工具 | 一次性命令，以及 `background: true` 的脱离命令 |
| `shell_session` 工具 | 持久 shell（`cd`、导出的变量、装的东西都留在同一个容器里） |
| `terminal` 工具 | 伪终端里的长驻程序（`-it` 进去，vim/less/top 认得出终端） |
| 浏览器终端 | `server.terminals` 开着时的网页标签，与会话共享同一个容器 |
| `execute`（Code Mode） | 脚本写在容器的 `/tmp`，node 在容器里找、在容器里跑；`WriteFile`/`TempDir`/`RemoveAll`/`LookPath` 也落在容器里 |

**不进**：文件读写与搜索（宿主上可信的 Go 代码）、LSP 与保存时格式化（`internal/lsp` 在宿主起
语言服务器）、stdio MCP server、插件子进程、`copher sandbox` 子命令本身、TUI 里人自己敲的 `!`。
要连这些一起隔离就用阶段一。

### 4.4 容器是怎么起成的，以及它的生命周期

第一条命令时才建容器（`Machine()` 按需创建，同一把锁下创建，两个并发的「第一条命令」不会跑出
两个容器）：

```
docker run -d --rm --init
  --name copher-<session 与 workspace 的 FNV-1a 十六进制>
  --label copher.managed=1 --label copher.session=<id> --label copher.workspace=<绝对路径>
  --network none --pids-limit 512 --memory 4g --cpus 2
  --cap-drop ALL --security-opt no-new-privileges
  --workdir <工作区> --mount type=bind,source=<工作区>,target=<工作区>
  --env HOME=/tmp --env TMPDIR=/tmp --env LANG=C.UTF-8 --env LC_ALL=C.UTF-8 [--user uid:gid]
  --entrypoint /bin/sh <image> -c "while :; do sleep 3600; done"
```

- `--init` 让容器里有个真正的 1 号进程收孤儿；`--rm` 让删除即消失。
- **一个会话 × 一个工作区 = 一个容器**：被委托的会话在自己的私有 worktree 里干活时拿到的是**另一个**
  容器（它的可写根是那个 worktree）。同一会话的第二个 worktree 不会串到第一个的容器里——容器名的
  哈希吃的是完整的 `sessionID + "\0" + 绝对路径`，不是前缀。
- 起完立刻 `docker inspect -f '{{.State.Running}}'` 问一次：镜像里没有 `/bin/sh`、没有 `sleep`、
  `--user` 给错，都会让容器「`run -d` 成功但马上退出」，那时把 `docker logs --tail 40` 附进错误里。
- 然后探测镜像里有没有 `timeout`（有则每条命令再兜一层 deadline；没有只 warn 一条）。
- 回收：会话删除 → `docker stop -t 2` + `docker rm -f`；服务退出 → 回收该进程拥有的全部容器。
  容器活不过它所屬的会话，也没有「手工留着」这条路。

### 4.5 容器内的环境

白名单（`sandbox.CommandEnv`）：`HOME=/tmp`、`TMPDIR=/tmp`、`LANG`/`LC_ALL=C.UTF-8`、`TERM`、
`COPHER_SANDBOX=1`、`COPHER_SESSION=<会话 id>`。

**宿主的 `PATH` 与 provider 密钥都不透传**——copher 服务的环境里就装着模型 API key，那正是模型
写的命令想要打印的东西。要给命令的配置值写进 `container.env`。

白名单之外只多一个变量：`COPHER_EXEC_T=<容器 id>:<16 位随机>`。它是 harness 贴在自己进程上的标签，
用来待会儿在另一侧找得到它（见 4.8），不属于「命令被配置成能看到什么」，所以它走 `docker exec` 的
`-e` 参数而不写在 `CommandEnv` 里。

`LANG/LC_ALL` 是在起容器时设一次而不是每条命令带：没有 locale 的 C 语言容器里，coreutils 会把每个
非 ASCII 文件名变成问号，而模型会把那串问号当成真名字读回去。

### 4.6 四条会撞上的事实

- **容器与进程沙箱是二选一，不是叠加**。`container.enabled = true` 时 `shell.sandbox` 被忽略：
  那份 profile 会画在通往 daemon 的 docker 客户端身上（正好挡住它要用的 unix socket），而容器里的
  边界由容器自己画。
- **命令的工作目录必须在挂载里**。工具返回的路径天然满足（同一路径挂载就是为此）；把 `cwd` 指到
  挂载之外会被拒绝执行并说明原因（`… is outside the container's workspace …`），而不是悄悄跑到
  宿主上——那种回退正是这份配置存在的意义所要防止的。
- **持久 shell 不能往「正在运行的命令」里打字**。`docker exec` 只把 0/1/2 三条流送进去，第四个
  描述符过不去，于是容器里的 shell 放弃了 fd-3 那套技巧，`shell_session` 的 `write` 直接回答
  `this shell cannot type into a running command`。要输入的节目写成一条命令
  （`printf 'y\n' | rm -i …`）、用 `terminal` 工具，或关掉容器。
- **默认 `network: none`**，所以 `pip install`、`npm i`、`go mod download` 都会失败。要装东西：
  临时 `network: "bridge"`，或者把依赖装进镜像（长期正确的那条）。

### 4.7 deadline

镜像带 coreutils `timeout` 时，容器侧再兜一层（`timeout -k 5s N`），一条吞掉宿主取消的命令也照样
到期。镜像没有 `timeout` 只在启动时 warn 一条，边界本身不因此变松：宿主侧取消除了杀客户端，还会
到对侧杀那一组（下一条），容器也随会话一起回收。写在这里的理由是：`timeout` 只要内核配合，而跨边界
的 kill 要 daemon 配合——**请求不等于保证**。

### 4.8 kill 两侧都杀

在宿主上杀掉 `docker exec` 客户端**并不会**杀掉容器里那条命令——那是 Docker 自己的行为，不是
这里的 bug。以前工具说「已把它和它起的东西都停掉了」，实测里面是 `51 timeout … /bin/sh -c sleep 300`、
`58 sleep 300` 还在跑：这条承诺对着另一张进程表就是假的，成本、`pids-limit` 额度、以及「我已经停掉
了它」的信任都是它付。

现在每条命令带 `COPHER_EXEC_T`，`background` 的 `op=kill`、`terminal` 的 `op=kill` 与关标签、
`shell_session` 的 kill、会话回收、Code Mode 的 deadline，都会再发一次 `docker exec`，在对侧按这个
标记在 `/proc/*/environ` 里找到进程**连整个进程组**一起 `kill -9`。组 id 取自 `/proc/<pid>/stat`
而不是那个 pid：组长经常先被 Docker 收走，只剩还在旧组里的孤儿，按 pid 杀就杀不干净（这条是真
daemon 上跑出来的）。脚本只用 POSIX sh 加 `/proc`，busybox 镜像里也跑得动（那里没有
`pkill`/`pgrep`/`setsid`）；它扫的是环境变量而不是命令行，所以别的命令、别的会话不会被牵连——同容器
里另一条 `sleep` 照样活着。拒杀组 0 与 1，扫三轮防边杀边 fork。

这条 kill 自己也是靠真 daemon 才写对的：第一版收尾时把 `Run` 写成了 `Wait`，而 `Wait` 不配
`Start` 什么都不会做，返回的错误又按计划被丢掉——于是每条 kill 都报成功，容器里一个进程都没死，
argv 层面的测试却全绿，因为参数本来就是对的，错的是它到底有没有被执行。

够不到的只剩一类：自己 `setsid` 换了组、又把环境变量清空、又不是任何被找到进程的子孙的程序。
容器已经不在了就没有什么可杀：命令要么随容器一起没了，要么根本没起来过。

### 4.9 限额怎么定，超了是什么症状

```bash
docker stats --no-stream $(docker ps -q --filter label=copher.managed=1)
docker exec -it <容器> sh          # 想进去看看模型在里面对仓库做了什么
```

| 症状 | 大概是哪个额度 |
|---|---|
| `Killed` 且没有别的解释、编译大项目时出现 | `memory`（容器内 OOM kill） |
| `/bin/sh: 0: Cannot fork`（实测原文；bash 下是 `fork: retry: Resource temporarily unavailable`） | `pidsLimit`（进程数，常见于并发构建或没被杀干净的后台） |
| 命令明显比宿主慢但没报错 | `cpus` |
| `Timeout exceeded` 之类 | 回合/命令的 deadline（`limits`、`shell.timeout`），与容器限额无关 |

`pidsLimit` 与 4.8 那条 kill 是同一件事的两端：kill 打不到对侧时，泄漏的进程占的就是这个额度。

### 4.10 成本（这台机器上量的）

- **每条命令一次 `docker exec` 往返 ≈ 0.07–0.08 秒**（Docker Desktop，宿主→VM 边界；宿主直接跑
  `/bin/true` 是 0.00）。模型连发几十条命令时这是可感知的，但不是主导成本——真正花时间的是命令本身。
- **bind 挂载的文件操作 ≈ 容器内 `/tmp` 的 1.1–1.2 倍**（300 次 `stat`：0.422s vs 0.362s）。也就是说
  「同一路径挂载」这条设计的代价在这台机器上不到 20%，可以接受；macOS 上 Docker Desktop 是一台 VM，
  具体比例换机器要重量。
- 起容器只有一次，实测这台机器 `docker run -d` 连跑三次都在 0.1 秒内返回；代码给这一步的上限是 3 分钟
  （锁在这一步上，所以一个不应答的 daemon 不能把别的会话的第一条命令一起拖住）。

### 4.11 容器里 `git` 会报 `dubious ownership`（重要）

现象：命令在容器里，`git status`/`git log` 一律

```
fatal: detected dubious ownership in repository at '/Users/you/repo'
```

原因是 git 的安全检查（2.35.2 起）：仓库目录的属主必须是当前 uid，而**bind 挂载的顶层目录在容器里
是 root 属主**——macOS 上 Docker Desktop 把挂载点本身映射成 `0:0`，里面的文件和子目录才映射成宿主
uid。阶段二默认 `user` 是你的 uid（例：`501:20`），于是：

```
drwxr-xr-x 4   0  0   /tmp/ws        ← 挂载点：root
drwxr-xr-x 9 501 20   /tmp/ws/.git   ← 里面的东西：你的 uid
-rw-r--r-- 1 501 20   /tmp/ws/hostfile
```

所以踩中的正是最常见的那种布局：**仓库就是工作区本身**。仓库在工作区的子目录里则没事（实测
`git status` 退出 0）。

修法两条，选一个：

```jsonc
// A. 配置里加三行（推荐：不改镜像、只对 copher 起的容器生效）
"container": { "env": [
  "GIT_CONFIG_COUNT=1",
  "GIT_CONFIG_KEY_0=safe.directory",
  "GIT_CONFIG_VALUE_0=*"
] }
```

```dockerfile
# B. 在镜像里一次性解决（对所有使用这个镜像的人生效）
RUN git config --system --add safe.directory '*'
```

A 这条路是真跑通的：加上那三个变量后 `git status` 正常输出，`git commit` 真的落了盘，宿主上同一个
仓库能看到那条提交。B 验到的是写入那一步（`--user 0:0` 下执行会落到 `/etc/gitconfig`，形状是
`[safe]` / `directory = *`），改完要重建镜像才对已存在的容器生效。`safe.directory=*` 的意思不是
「关掉安全检查」，而是「这个容器里所有仓库都是我自己的」——容器本来就是单账号环境，这条检查在这里
没有意义。阶段一用
`COPHER_EXTRA_ARGS="--env GIT_CONFIG_COUNT=1 --env GIT_CONFIG_KEY_0=safe.directory --env GIT_CONFIG_VALUE_0=*"`
传同三行。

顺带两条 git 相关的事实：`HOME=/tmp` 意味着**容器里写的 git 全局配置是临时的**（会话结束随容器没），
`user.name`/`user.email` 请写成每条命令的 `-c` 参数，或者放进 `container.env`
（`GIT_AUTHOR_NAME=…`/`GIT_COMMITTER_EMAIL=…` 这类）；宿主上 `.gitconfig` 里的凭据助手、钩子、
`includeIf` 在容器里**都不生效**，那是宿主的 HOME。

### 4.12 跑一次就知道边界在不在

```bash
COPHER_CONTAINER=1 ./bin/copher serve        # 横幅：container: commands run in <image>, not on this machine
docker ps --filter label=copher.managed=1    # 会话里跑过一条命令之后应该出现一个容器
```

会话里让模型跑这几条，期望值都在括号里：

```bash
sh -c 'echo sandbox=$COPHER_SANDBOX; ls -a / | head -3; hostname'   # 1、.dockerenv、容器 id
env | grep -ci api_key                                               # 0 ——宿主环境进不去
ls /Users 2>/dev/null || ls /home                                    # 只有挂载的那条路径，宿主的家目录看不见
touch ./container-wrote-me && pwd                                    # 宿主上同路径能看到这个文件
test -t 1                                                            # 终端里是 0（成功）；shell 工具里非 0
command -v go node python3                                           # 取决于镜像；本镜像三个都有
```

再问 daemon 侧三条：

```bash
CID=$(docker ps -q --filter label=copher.managed=1 | head -1)
docker inspect -f '{{.HostConfig.NetworkMode}} {{json .HostConfig.CapDrop}} {{json .HostConfig.SecurityOpt}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}}' "$CID"
# 实测输出：none ["ALL"] ["no-new-privileges"] 4294967296 512
docker inspect -f '{{json .Mounts}}' "$CID"   # source 与 target 必须是同一条路径
```

---

## 5. 排查手册

| 症状 | 原因 | 动作 |
|---|---|---|
| `container.enabled is true but "docker" is not on PATH` | 没装 CLI，或 CLI 不在服务进程的路径里（GUI 应用启动的进程 PATH ≠ 你的 shell PATH） | 装 Docker Desktop/CLI，或把 `container.docker` 写成绝对路径 |
| `container.enabled is true but the Docker daemon did not answer: …` | daemon 没起、`DOCKER_HOST` 指错、用户没权限访问 socket | `docker version` 先让它应答；Linux 上把用户加进 `docker` 组 |
| `container.image: required when container.enabled is true` / `container.cpus: cannot be negative` | 配置拼错 | 按 4.2 补；这些校验故意排在默认值填充**之前**，不然默认值会盖住错处 |
| `container.enabled is true, but a container cannot mount a Windows workspace at its own path` | Windows 宿主 | 阶段一走 WSL2；阶段二在 Windows 上没有可用形态 |
| `container start failed: … Error response from daemon: No such image: …` | 镜像不存在（本地 tag **不会自动 pull**） | `docker build`（第 2 节，两个标签都要打），或把 `container.image` 指到能 pull 的 registry tag |
| `container <id> exited immediately: …` | 镜像里没有 `/bin/sh` 或没有 `sleep`，或 `--user` 给错 | 换一个有 sh 的镜像；错误里已附 `docker logs --tail 40` |
| `OCI runtime exec failed: … exec: "sh": executable file not found in $PATH: unknown` 或 `stat …: no such file or directory` | 镜像里没有那个解释器（`shell.interpreter` 指到镜像里没有的程序，或基础镜像真的没有 sh） | 确认镜像里有解释器；实测原文就是这个形状 |
| `unable to open database file: out of memory (14)` | **不是内存问题**：卷属主对不上（阶段一） | 用 `run.sh` 起（它会 chown -R 并复验）；手工 `docker run` 的话自己 `chown` |
| `permission denied` 写工作区里的文件 | 容器 uid 与文件属主不同；或 macOS 的 File sharing 没包含这条路径 | 别改 `container.user`（默认就是你的 uid）；把路径加进 File sharing |
| `git: detected dubious ownership` | 挂载点是 root 属主（4.11） | 那三行 `container.env`，或镜像里 `--system safe.directory` |
| `pip install` / `npm i` / `go mod download` 连不上 | `network: none` | 临时 `bridge`，或装进镜像 |
| `this shell cannot type into a running command` | `docker exec` 过不去第四个描述符（4.6） | 用管道写成一条命令、或用 `terminal` 工具，或关容器 |
| `… is outside the container's workspace …` | 命令的 `cwd` 在挂载之外 | 把 `cwd` 指回工作区；这条拒绝是设计而不是故障 |
| `codemode: node is not in the container image` | 镜像里没有 node | 换镜像，或在镜像里装 node |
| 启动时 warn `container image has no timeout command` | 镜像没 coreutils `timeout` | 只是少了容器侧的 deadline 兜底，边界不松；要就装 coreutils |
| kill 说成功了但容器里还有那条进程 | 目标自己 `setsid` 换了组并清空了环境变量（4.8 的够不到那一类） | 让它随会话回收；或 `docker rm -f` 那个容器 |
| 托管容器越攒越多 | 会话没结束（长驻服务 + 大量会话），或进程被 `kill -9` 没走到回收 | `docker ps --filter label=copher.managed=1`；结束会话或重启服务；手工 `docker rm -f` 无害（数据都在卷里） |
| 起不来新进程（见 4.9 的两种原文） | `pidsLimit` 到顶，或对侧 kill 漏下的进程占着 | 先 `docker exec <容器> ps -eo pid,ppid,pgid,args` 看是谁占着，再决定升额度还是回收容器 |
| 磁盘被吃满 | 镜像 + 构建缓存 + 层 | `docker system df` → `docker system prune`（**不要**加 `-a --volumes`，那会删掉卷） |

---

## 6. 常用命令速查

```bash
docker ps -a --filter label=copher.managed=1 --format '{{.ID}} {{.Status}} {{.Names}}'
docker exec -it <容器> sh                    # 进去看：模型在里面对仓库做了什么
docker logs <容器>                            # 阶段一的 copher 日志（阶段二的机器只有一条 sleep 循环）
docker inspect -f '{{json .Config.Labels}}' <容器>   # copher.session / copher.workspace
docker stats --no-stream <容器>
docker rm -f <容器>                                   # 手工回收：数据在卷里，容器本身没有状态
docker volume ls; docker volume inspect copher-state
```

---

## 7. 这道边界挡住什么、不挡什么

**挡得住**：模型写的命令改宿主文件系统（只有工作区那一条路径挂进去，且是同一路径）、
读宿主上的 provider 密钥与环境、无限制地占内存/CPU/进程数、默认情况下的对外联网与访问宿主端口、
容器内提权（`--cap-drop ALL` + `no-new-privileges`，实测 `docker inspect` 的 `CapDrop=["ALL"]`）、
以及「杀掉了客户端却没杀掉命令」这条假承诺。

**挡不住**：文件工具与 LSP 与 stdio MCP 与插件子进程（它们仍在宿主上跑，那是可信的 Go 代码，但
如果模型能诱导 harness 写某个位置，容器边界不会替你拦下这一步——拦它的是权限规则）；工作区里
本来就能读到的东西（挂载进去的就是你的仓库）；`network: bridge` 之后的联网（改了这一档就要重新
算威胁）；宿主内核的漏洞（容器不是虚拟机）；阶段一里模型看不到密钥这件事（见 3.4）。

---

## 8. 验证状态

**已经在真 daemon 上跑过**（开发机 macOS/arm64，Docker Desktop 4.21.1 / engine 24.0.2，容器是
linux/arm64）：

```bash
COPHER_TEST_DOCKER=1 go test -count=1 -run TestContainer ./internal/sandbox # 挂载、环境白名单、容器内文件与进程、随会话回收
COPHER_TEST_DOCKER=1 go test -count=1 -run TestDaemon  ./internal/shell     # 持久 shell 保住状态、只看得见挂载点、终端确实是伪终端、三条 kill 打到对侧
COPHER_TEST_DOCKER=1 go test -count=1 -run TestDaemon  ./internal/codemode  # Code Mode 三条流跨边界（要镜像里有 node，默认用 copher-sandbox:latest）
```

这三组（连同 `container_test.go`）只在 unix 宿主上编译：容器模式本来就拒绝 Windows 宿主，标记协议
与脚本用的是 POSIX sh。除单测外还跑过：阶段一的 `run.sh` 起 `serve`（无 token 的 `/api/*` 一律 401、
一次完整回合落库、换端口重启后卷里的会话和消息还在、`--rm` 之后托管容器数为 0）；阶段二用宿主二进制
+ `container.enabled` 逐条跑过 `shell`/`shell_session`/`terminal`/`background`/Code Mode/浏览器终端，
`docker inspect` 实测 `CapDrop=["ALL"]`、`no-new-privileges`、`NetworkMode=none`、标签齐全，容器里写的
文件落在宿主上同一个路径；硬失败逐条撞过三种（daemon 不应答、docker 不在 PATH、镜像不存在），没有一种
悄悄回到宿主上跑。**真 provider 的完整回合两边都跑过**：阶段二由真模型自己点 `shell` 工具，回答里带着
`.dockerenv`、容器 id 当主机名、`COPHER_SANDBOX=1`，而容器里的 `env` 数不到任何密钥；阶段一经
`run.sh -- run -yolo`，`hostname` 答 `copher`、`HOME=/home/copher`、镜像里的 `node` 被找得到。

实机才答得出的问题问出了三个，都已修/已写：`run.sh` 改属主那步曾在默认值之前用 `$USER_SPEC`，于是
`chown -R ""` 失败而容器照样退出 0（症状是 SQLite `out of memory (14)`）；对侧 kill 的第一版把 `Run`
写成 `Wait`（什么都不执行，argv 单测却全绿）；密封进钥匙串的 provider key 在容器里解不开（见 3.4）。

**没跑过的**：Linux 宿主上的容器路径。macOS 上 Docker Desktop 是一台 VM，cgroup、挂载与 `/proc` 的行为
和原生 daemon 不完全一样，而对侧的 kill 恰好要靠 `/proc/<pid>/{environ,stat}` 可读——rootless 或
`hidepid=` 的配置下要再验一次（那种情况下最坏是杀不到，仍然不会杀错别人：扫的是环境变量，命中的只有
带这条命令标记的进程）。第 4.11 那条 `dubious ownership` 是在这台 macOS 上量的，Linux 原生 bind 挂载
的属主映射不同，可能不出现，也可能因为 idmap 出现成别的样子——**到 Linux 上要重新量这一条**（以及 4.10
的两个数字）。

没有 daemon 的机器上仍然跑到了一半（CI 跑的就是这一半）：一个假的 docker CLI 把每次 `docker run`/`exec`
的 argv 逐词记下来（`fakedocker_test.go`：网络、capability、挂载、限额、用户、标签、`timeout` 探测、
容器复用与按会话回收），并把「容器」换成「在同一条 argv 上就地跑」，于是 shell 的标记协议、终端的
`-it`、持久 shell 缺第四条流时的 `ErrNoStdin`、Code Mode 的三条流都是真进程验出来的；kill 用的那个标记
也验了它能从 argv 上原样读回来（读不回来的话，对侧就连该杀谁都不知道了）。
