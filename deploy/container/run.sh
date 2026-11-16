#!/usr/bin/env bash
# copher 阶段一启动器：把整个 copher 跑在容器里，工作目录以**同一路径**挂进去。
#
#   bash deploy/container/run.sh                       # 当前目录当工作区，起 serve
#   bash deploy/container/run.sh -d ~/code/repo        # 指定工作区
#   bash deploy/container/run.sh -p 5000               # 宿主端口（只绑 127.0.0.1）
#   bash deploy/container/run.sh -- run -yolo "列出这个仓库的包"   # 跑一次性命令
#   bash deploy/container/run.sh -- tui                # 容器里的全屏 TUI
#
# 可用环境变量：
#   COPHER_IMAGE      镜像标签，默认 copher:latest
#   COPHER_NO_BUILD=1 不构建，直接用已有的镜像（不存在就报错）
#   COPHER_MEMORY     容器内存上限，默认 8g
#   COPHER_CPUS       容器 CPU 上限，默认 4
#   COPHER_STATE_VOL  状态卷名，默认 copher-state（会话库、blob、密封的密钥）
#   COPHER_CONFIG_VOL 配置卷名，默认 copher-config（copher.jsonc、agents、skills）
#   COPHER_USER       以哪个 user[:group] 跑，默认宿主当前 uid:gid（新建文件才归你）
#   COPHER_EXTRA_ARGS 追加给 docker run 的参数，例如 "--device /dev/fuse"
#   COPHER_GOPROXY     构建时的模块代理，默认已是 goproxy.cn；要官方代理就写
#                      https://proxy.golang.org,direct
#   COPHER_APT_MIRROR  构建时的 Debian 源主机名，默认已是 mirrors.aliyun.com；要官方就写
#                      deb.debian.org
#
# provider 密钥的走法：只把**当前 shell 里已经有**的 OPENAI_API_KEY /
# ANTHROPIC_API_KEY / GEMINI_API_KEY 以变量名透传进容器，不写进任何文件、不打印。
# 也可以什么都不传，改在容器里用设置界面或 ~/.config/copher/copher.jsonc（在配置卷里持久化）。
set -eu

IMAGE="${COPHER_IMAGE:-copher:latest}"
WORKSPACE="$PWD"
PORT=4096
MEMORY="${COPHER_MEMORY:-8g}"
CPUS="${COPHER_CPUS:-4}"
STATE_VOL="${COPHER_STATE_VOL:-copher-state}"
CONFIG_VOL="${COPHER_CONFIG_VOL:-copher-config}"
USER_SPEC="${COPHER_USER:-}"
COMMAND=()
NO_BUILD=0
[[ "${COPHER_NO_BUILD:-}" == "1" ]] && NO_BUILD=1

while [[ $# -gt 0 ]]; do
  case "$1" in
    -d|--dir) WORKSPACE="$2"; shift 2 ;;
    -p|--port) PORT="$2"; shift 2 ;;
    --image) IMAGE="$2"; shift 2 ;;
    --user) USER_SPEC="$2"; shift 2 ;;
    --no-build) NO_BUILD=1; shift ;;
    -h|--help) awk 'NR>1 && /^#/ {print; next} NR>1 {exit}' "$0"; exit 0 ;;
    --) shift; COMMAND=("$@"); break ;;
    *) echo "未知参数：$1（-h 看用法）" >&2; exit 2 ;;
  esac
done

# 路径先变成绝对路径：-v/--mount 两侧写的是同一条字符串，相对路径会在容器里指向别处。
WORKSPACE="$(cd "$WORKSPACE" 2>/dev/null && pwd -P)" || {
  echo "工作目录不存在：$WORKSPACE" >&2; exit 2; }
# --mount 的字段用逗号分隔，路径里有逗号就没有转义可言——挂上去只剩半个挂载点。
if [[ "$WORKSPACE" == *,* ]]; then
  echo "工作目录路径含逗号，docker 的 --mount 无法表示：$WORKSPACE" >&2; exit 2
fi

if ! docker version --format '{{.Server.Version}}' >/dev/null 2>&1; then
  echo "docker 守护进程没有应答：先把 daemon 跑起来。阶段一是「整个 copher 在容器里」，没有 daemon 就没有容器。" >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd -P)"
# 一次构建，两个标签：阶段一的镜像叫 copher:latest，而阶段二 config.container.image 的
# 默认值是 copher-sandbox:latest。只打前一个的话，照着 README 开 container.enabled 的人
# 会拿到「镜像不存在」，而那正是启动即失败、不会退回宿主的那一条。
BUILD=(build -f "$REPO_ROOT/deploy/container/Dockerfile" -t "$IMAGE")
[[ "$IMAGE" == "copher:latest" ]] && BUILD+=(-t copher-sandbox:latest)
# 两个源只在被指定时才传：Dockerfile 里的 ARG 已经有默认值，而传一个空的 GOPROXY 进去
# 等于把模块代理关掉（GOPROXY="" 是「不用代理，直连」），那比慢更糟。
[[ -z "${COPHER_GOPROXY:-}" ]] || BUILD+=(--build-arg "GOPROXY=$COPHER_GOPROXY")
[[ -z "${COPHER_APT_MIRROR:-}" ]] || BUILD+=(--build-arg "APT_MIRROR=$COPHER_APT_MIRROR")
if [[ $NO_BUILD -eq 0 ]]; then
  if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "构建 $IMAGE（首次几分钟，要装三种运行时的工具链）…"
    docker "${BUILD[@]}" "$REPO_ROOT"
  fi
elif ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  echo "--no-build 但镜像 $IMAGE 不存在。" >&2; exit 1
fi

# 以宿主的 uid 跑：bind 挂载里新建的文件（工具写的代码、git 产生的对象）归当前用户，
# 而不是 root。镜像里那个 1000 号账号只是让 HOME 和 XDG 目录先存在。
if [[ -z "$USER_SPEC" ]]; then
  USER_SPEC="$(id -u):$(id -g)"
fi

docker volume create "$STATE_VOL" >/dev/null 2>&1 || true
docker volume create "$CONFIG_VOL" >/dev/null 2>&1 || true

# 卷的属主要在这里改，否则阶段一在 macOS 上根本起不来。命名卷第一次挂上去时继承的是
# 镜像里那个目录的属主（1000:1000，Dockerfile 里 useradd 的那个账号），而下面默认以宿主
# 的 uid:gid 跑——两边对不上时，服务起的第一个动作（建 SQLite 库）就失败，报回来的是
# "unable to open database file: out of memory (14)"：措辞把人往内存上引，真正的原因在
# 属主上。
#
# chown 是递归的、且无条件做：只看卷的顶层会漏掉东西，因为镜像里那些目录已经被 Docker
# 复制成了卷的内容——`.config/copher/` 是上一轮跑出来的，属主还是 1000，顶层改对了它
# 照样写不进去（这就是第一次修完仍然报 permission denied 的原因）。递归一次的成本是几个
# 目录，而漏掉一次的代价是整个阶段一起在别人机器上起不来。
#
# chmod 700 是同一件事的另一半：那里面是会话库和密封后的 provider 密钥，同机上别的账号
# 不该看得见。
STATE_PATH=/home/copher/.local/share
CONFIG_PATH=/home/copher/.config
if ! docker run --rm --user 0:0 --entrypoint /bin/sh \
  -e "TARGET=$USER_SPEC" -e "STATE=$STATE_PATH" -e "CONFIG=$CONFIG_PATH" \
  -v "$STATE_VOL:$STATE_PATH" -v "$CONFIG_VOL:$CONFIG_PATH" "$IMAGE" -c '
    # set -e 是这里的要点，不是装饰：循环里 chmod 排在 chown 之后，没有它的话 chown
    # 失败会被后面成功的 chmod 盖掉，容器退出 0，脚本继续往下跑，然后在服务真正
    # 写库的时候炸出一个和属主毫无关系的笑错误。
    set -e
    for p in "$STATE" "$CONFIG"; do
      chown -R "$TARGET" "$p"
      chmod 700 "$p"
      # 改完自己确认一遍：卷可能被别的容器占着、镜像里可能没有 chown、目标 uid 可能是
      # 个打错的名字。三种都是「脚本说没事，容器说写不进去」。
      for d in "$p" "$p"/*; do
        [ -e "$d" ] || continue
        [ "$(stat -c "%u:%g" "$d")" = "$TARGET" ] || { echo "still not owned by $TARGET: $d" >&2; exit 1; }
      done
    done'; then
  echo "无法把状态卷 $STATE_VOL 与配置卷 $CONFIG_VOL 的属主交给 $USER_SPEC。" >&2
  echo "卷可能正被别的容器占着，或者镜像 $IMAGE 里没有 chown/stat。" >&2
  exit 1
fi

ARGS=(
  run --rm -i
  --label "copher.managed=1"
  # 阶段一是「换台机器跑」，不是「断网跑」：容器里的 copher 要能访问模型 API，所以走 bridge
  # 出网；模型生成的命令那道更紧的闸门是阶段二（container.enabled），默认 --network none。
  --network bridge
  --cap-drop ALL
  --security-opt no-new-privileges
  --pids-limit 1024
  --memory "$MEMORY"
  --cpus "$CPUS"
  --hostname copher
  --user "$USER_SPEC"
  # 同一路径挂载：工具返回的文件路径在容器内外是同一个字符串，历史会话里的路径也不会因为
  # 换了执行位置而全部失效。
  --mount "type=bind,source=$WORKSPACE,target=$WORKSPACE"
  --workdir "$WORKSPACE"
  --mount "type=volume,source=$STATE_VOL,target=$STATE_PATH"
  --mount "type=volume,source=$CONFIG_VOL,target=$CONFIG_PATH"
)
for key in OPENAI_API_KEY ANTHROPIC_API_KEY GEMINI_API_KEY COPHER_MODEL; do
  [[ -n "${!key:-}" ]] && ARGS+=(--env "$key")
done
# 传变量名而不是值：值一旦出现在命令行上，就会留在宿主 shell 历史和 ps 的输出里。
# 追加参数按空格拆词（引号也照拆词后的原样），所以只放不含空格的参数。
[[ -n "${COPHER_EXTRA_ARGS:-}" ]] && eval "ARGS+=($COPHER_EXTRA_ARGS)"

if [[ ${#COMMAND} -gt 0 ]]; then
  # 交互式命令（tui、带审批的 run）要伪终端；一次性命令不需要，给了反而把输出切成一堆带
  # CR 的行。
  [[ "${COMMAND[0]}" == tui ]] && ARGS+=(-t)
  exec docker "${ARGS[@]}" "$IMAGE" "${COMMAND[@]}"
fi

# 服务模式的 token：只出现在这一次 docker run 的父进程环境里，不进命令行、不进镜像。
export COPHER_TOKEN="${COPHER_TOKEN:-$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')}"
[[ -t 1 ]] && ARGS+=(-t)
ARGS+=(--env COPHER_TOKEN --publish "127.0.0.1:${PORT}:4096")
printf '\n  浏览器打开：http://127.0.0.1:%s/?token=%s\n\n' "$PORT" "$COPHER_TOKEN"
exec docker "${ARGS[@]}" "$IMAGE" serve -addr 0.0.0.0:4096
