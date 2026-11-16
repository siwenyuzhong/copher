# syntax=docker/dockerfile:1
# copher 整体进容器（阶段一）。
#
# 这个镜像里跑的是**完整的 copher**：HTTP 服务、TUI、工具、shell、Code Mode 全在里面，
# 工作目录以同一路径 bind 进来。它同时兼任阶段二（只把模型生成的命令放进容器）的工具链
# 镜像：那半边要的是「有一个能用的 sh、有 timeout、有本项目用得上的编译器」。
#
#   docker build -f deploy/container/Dockerfile -t copher:latest .
#   bash deploy/container/run.sh
#
# 两个源都可以换（见下面的 ARG），默认已经是国内镜像，因为官方源在这类网络上构建不完；
# 要官方源就写回来：
#   --build-arg GOPROXY=https://proxy.golang.org,direct --build-arg APT_MIRROR=deb.debian.org
#
# 编译阶段跨架构（GOARCH 由 BuildKit 给），运行阶段按目标架构装工具链，所以 arm64 机器
# 上构建出来的 amd64 镜像里 `go build` 不会拿到一个错架构的编译器。

ARG GOVERSION=1.24.2
ARG RUNTIME_BASE=debian:bookworm-slim
# 模块代理与 Debian 源。默认取国内镜像，这是量出来的而不是猜的：在同一台机器上，
# `go mod download` 走默认的 proxy.golang.org 是 159 秒后失败（HTTP/2 stream
# INTERNAL_ERROR 与 storage.googleapis.com 的 EOF），走 goproxy.cn 是 23 秒成功；
# deb.debian.org 的索引要五分钟以上，mirrors.aliyun.com 的 Release 是 0.1 秒。一个请求
# 断掉整个 RUN 就红，所以「能通但不稳」在这一步等于「构建不完」。
# 要回到官方源，两个都显式写出来即可：
#   --build-arg GOPROXY=https://proxy.golang.org,direct --build-arg APT_MIRROR=deb.debian.org
# 传空的 GOPROXY 等于关掉代理直连（比慢更糟），所以 run.sh 只在被指定时才覆盖。
ARG GOPROXY=https://goproxy.cn,direct

# ---------- 编译 ----------
FROM --platform=${BUILDPLATFORM:-linux/amd64} golang:${GOVERSION}-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
ARG GOPROXY
ENV GOPROXY=${GOPROXY}
WORKDIR /src
# 依赖先解一次：改一行业务代码不该让 go mod download 重来。
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# 静态：modernc.org/sqlite 是纯 Go，不需要 cgo，也不要求运行镜像里有 gcompat。
# 前端产物是签入在 internal/httpapi/ui 里的（由 ui_embed.go 的 //go:embed 嵌入），所以
# 裸 go build 就能出完整二进制，镜像不需要碰 web/ 那个 node 工程——见 .dockerignore。
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -o /out/copher ./cmd/copher

# ---------- Go 工具链（只取编译器）----------
# 项目的 go.mod 说 1.24，运行镜像里 apt 装的 golang-go 是 1.19：模型在容器里跑
# `go build`/`gofmt`/`go test` 时，版本对不上是「装了不能用」，而这一层正是为了让它对得上。
# 不写 --platform：BuildKit 默认就按目标平台取这一层，写了反而是一条警告。
FROM golang:${GOVERSION}-bookworm AS gotoolchain

# ---------- 沙箱内的 shell 工具链 ----------
# 这一层是阶段二命令真正落地的地方，也是阶段一的运行层。装的都是「agent 会自己想到要用」
# 的东西：git、ripgrep、编译器、三种主流运行时。刻意不装 docker：容器里再套一层容器要有
# 宿主 socket，那不是本镜像的主张。
FROM ${RUNTIME_BASE} AS sandbox
# APT_MIRROR 只换主机名，路径 /debian 与 /debian-security 保持原样，所以一个镜像地址
# 同时服务两个 suite；默认是国内镜像，留空（或写 deb.debian.org）就是官方源。
# 基础镜像用的是 deb822 的 /etc/apt/sources.list.d/debian.sources（Debian 12 起就是这个
# 形状），改的是它。
ARG APT_MIRROR=mirrors.aliyun.com
RUN if [ -n "$APT_MIRROR" ]; then \
        sed -i "s|http://deb.debian.org|http://$APT_MIRROR|g" /etc/apt/sources.list.d/debian.sources; \
    fi \
    && apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates curl wget git openssh-client \
        unzip tar gzip xz-utils zip \
        build-essential cmake pkg-config \
        ripgrep fd-find jq file tree less vim-tiny \
        procps psmisc time \
        python3 python3-pip python3-venv \
        nodejs npm \
    && rm -rf /var/lib/apt/lists/* \
    # Debian 的 fd 叫 fdfind，agent 找的是 fd：留一个同名入口，省掉一次「命令不存在」。
    && ln -s "$(command -v fdfind)" /usr/local/bin/fd
# coreutils 的 timeout 在基础镜像里就有，阶段二用它给容器内的命令兜一个 deadline。
RUN command -v sh >/dev/null && command -v sleep >/dev/null && command -v timeout >/dev/null
COPY --from=gotoolchain /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:/usr/local/bin:${PATH} \
    GOTOOLCHAIN=local \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

# ---------- 运行（阶段一）----------
FROM sandbox AS runtime
COPY --from=build /out/copher /usr/local/bin/copher
# 非 root：bind 进来的工作目录里新建的文件属于跑 copher 的人，不属于 root。
# uid 1000 是绝大多数单用户 Linux 桌面的第一个账号；不一致时用 run.sh 的
# --user 覆盖（见 deploy/container/README.md）。
RUN useradd --create-home --uid 1000 --shell /bin/bash copher \
    && mkdir -p /home/copher/.local/share/copher /home/copher/.config/copher \
    && chown -R 1000:1000 /home/copher
USER 1000:1000
# 会话库、blob、密封的密钥都在 XDG_DATA_HOME 下的 copher/ 里，配置在 XDG_CONFIG_HOME 下的
# copher/ 里；两者都该挂在命名卷上，否则容器一删，历史会话和 provider 密钥一起没了。
ENV HOME=/home/copher \
    XDG_DATA_HOME=/home/copher/.local/share \
    XDG_CONFIG_HOME=/home/copher/.config
# COPHER_TOKEN 是给服务鉴权用的，由 run.sh 注入；镜像里不留任何默认值。
WORKDIR /workspace
EXPOSE 4096
ENTRYPOINT ["/usr/local/bin/copher"]
CMD ["serve", "-addr", "0.0.0.0:4096"]
