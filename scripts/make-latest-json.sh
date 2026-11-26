#!/usr/bin/env bash
# 自动打包 + 生成自动更新清单 latest.json。
#
#   scripts/make-latest-json.sh                    # 版本取 internal/version，全量打包
#   scripts/make-latest-json.sh 1.0.0              # 指定版本（同步 Go 与桌面四处的版本号）
#   scripts/make-latest-json.sh 1.0.0 -f dist/release-notes.txt
#   scripts/make-latest-json.sh --no-build         # 只生成清单（扫描已编好的二进制，旧行为）
#   scripts/make-latest-json.sh --no-desktop       # 只打终端二进制
#   scripts/make-latest-json.sh --mac-only         # 只打 mac：按本机架构出一份终端二进制和一份 dmg，
#                                                  # 跳过 windows 与交叉架构（历史版本一直只发 arm64）
#   scripts/make-latest-json.sh --force            # 忽略已有产物，全部重打
#
# 默认续跑：dist/update 里已存在的产物直接跳过，中断后重跑只补缺的部分。
#
# 平台矩阵（暂时不做 linux）：
#   终端  darwin-arm64 / darwin-amd64 / windows-amd64 裸二进制（自动更新按 GOOS-GOARCH 取这些）
#   桌面  mac arm64 + x64 的 .dmg，windows x64 的 nsis 安装包（下载页条目，键带 -desktop；
#         更新器不会取它们，桌面端升级仍下载对应平台的裸二进制替换 sidecar）
# 桌面 windows 包在 mac 上经 cargo-xwin 交叉打出，缺的工具链（rustup target、
# cargo-xwin、brew 的 llvm/nsis）脚本会自动装，首次较慢。
#
# 产物都落在 dist/update：清单 platforms 只收 copher-<版本>-<GOOS>-<GOARCH>[.exe]，
# dmg/exe 安装包同目录摆放、供官网下载。发布 = 整个目录传到服务器 /update/。
#
# 需要在 macOS 上跑（mac 桌面打包只能在本机）；前端用的是签入的 internal/httpapi/ui，
# 改过 web/ 才需要 --web 重新导出。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$SCRIPT_DIR/.." && pwd)"
DIR="dist/update"
BASE="https://www.copher.me/update"
NOTES=""
OUT=""
VERSION=""
BUILD=1
DESKTOP=1
MACONLY=0
WEB=0
FORCE=0

usage() {
  cat <<'EOF'
用法: make-latest-json.sh [VERSION] [选项]

  VERSION              版本号（默认读 internal/version/version.go），如 1.0.0。
                       与源码不一致时自动同步 Go 与桌面四处（tauri.conf/Cargo/package）。

  -d, --dir DIR        产物目录（默认 dist/update）
  -b, --base URL       下载地址前缀（默认 https://www.copher.me/update）
  -n, --notes TEXT     更新说明；-f 可从文件读
  -f, --notes-file F   从文件读取更新说明
  -o, --out FILE       清单输出路径（默认 DIR/latest.json）
  --no-build           不编译，只对目录里已有的二进制生成清单
  --no-desktop         只打终端二进制，不打桌面包
  --mac-only           只打 mac：按本机架构出一份终端二进制和一份 dmg，跳过 windows 与交叉架构
  --web                先重新导出 web 前端（改过 web/ 才需要）
  --force              已有产物也重打（默认跳过已存在的产物，只补缺的）

示例:
  scripts/make-latest-json.sh 1.0.0 -f dist/release-notes.txt
EOF
}

die() { printf '错误: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    -h|--help) usage; exit 0 ;;
    -d|--dir)  [ $# -ge 2 ] || die "$1 需要一个目录"; DIR="$2"; shift 2 ;;
    -b|--base) [ $# -ge 2 ] || die "$1 需要一个 URL"; BASE="$2"; shift 2 ;;
    -n|--notes) [ $# -ge 2 ] || die "$1 需要一段文字"; NOTES="$2"; shift 2 ;;
    -f|--notes-file) [ $# -ge 2 ] || die "$1 需要一个文件"; [ -r "$2" ] || die "读不到 $2"; NOTES="$(cat "$2")"; shift 2 ;;
    -o|--out)  [ $# -ge 2 ] || die "$1 需要一个文件名"; OUT="$2"; shift 2 ;;
    --no-build) BUILD=0; shift ;;
    --no-desktop) DESKTOP=0; shift ;;
    --mac-only) MACONLY=1; shift ;;
    --web) WEB=1; shift ;;
    --force) FORCE=1; shift ;;
    -*) die "未知选项 $1（--help 看用法）" ;;
    *)
      [ -z "$VERSION" ] || die "一次只能给一个版本号（多出来的是 $1）"
      VERSION="$1"; shift ;;
  esac
done

if [ -z "$VERSION" ]; then
  VERSION="$(sed -n 's/^const Version = "\(.*\)"$/\1/p' "$REPO/internal/version/version.go")"
  [ -n "$VERSION" ] || die "internal/version 里没读到版本号，请直接传入，如 1.0.0"
fi
# 严格三段 semver：桌面壳的 tauri.conf.json 不接受两段或带前导零的写法。
[[ "$VERSION" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] \
  || die "版本号 $VERSION 不是三段 semver（如 1.0.0）——清单按数值逐段比较，tauri 也只收这种"

BASE="${BASE%/}"
[ -n "$OUT" ] || OUT="$DIR/latest.json"
cd "$REPO"
mkdir -p "$DIR"

# ---------------------------------------------------------------- 版本号同步
# 发布版本号有六处落点（Go 一处、桌面五处），漏一处的后果是打出一个写着旧版本
# 的窗口。这里以命令行/版本文件为准，把不一致的全部改齐。
sync_version() {
  python3 - "$VERSION" <<'PY'
import json, re, sys
v = sys.argv[1]
changed = []

def sub_file(path, pattern, repl, count=1):
    with open(path, encoding="utf-8") as f:
        text = f.read()
    # 多行模式：version.go 与 Cargo.toml 的版本行不在文件开头，没有 MULTILINE 时
    # ^ 只匹配整个文本的起点，这两处会被静默跳过（打出的包名是新版本、内含旧版本）。
    new, n = re.subn(pattern, repl, text, count=count, flags=re.MULTILINE)
    if n and new != text:
        with open(path, "w", encoding="utf-8") as f:
            f.write(new)
        changed.append(path)

sub_file("internal/version/version.go", r'^const Version = ".*"$', f'const Version = "{v}"')
sub_file("desktop/src-tauri/tauri.conf.json", r'"version": "[^"]*"', f'"version": "{v}"')
sub_file("desktop/src-tauri/Cargo.toml", r'^version = "[^"]*"', f'version = "{v}"')
sub_file("desktop/src-tauri/Cargo.lock",
         r'(name = "copher-desktop"\nversion = ")[^"]*(")', rf'\g<1>{v}\g<2>')
sub_file("desktop/package.json", r'"version": "[^"]*"', f'"version": "{v}"')

with open("desktop/package-lock.json", encoding="utf-8") as f:
    lock = json.load(f)
if lock.get("version") != v or lock.get("packages", {}).get("", {}).get("version") != v:
    lock["version"] = v
    lock["packages"][""]["version"] = v
    with open("desktop/package-lock.json", "w", encoding="utf-8") as f:
        json.dump(lock, f, indent=2, ensure_ascii=False)
        f.write("\n")
    changed.append("desktop/package-lock.json")

print("版本号已同步: " + (", ".join(changed) if changed else "六处本来就一致"))
PY
}
sync_version

# ---------------------------------------------------------------- 前端（可选）
if [ "$WEB" = 1 ]; then
  echo "==> 导出 web 前端"
  [ -d web/node_modules ] || npm --prefix web ci
  npm --prefix web run build
fi

# ---------------------------------------------------------------- 终端二进制
if [ "$BUILD" = 1 ]; then
  if [ "$MACONLY" = 1 ]; then
    specs="darwin-$(go env GOHOSTARCH)"
  else
    specs="darwin-arm64 darwin-amd64 windows-amd64"
  fi
  for spec in $specs; do
    goos="${spec%-*}"; goarch="${spec#*-}"
    name="copher-$VERSION-$spec"
    [ "$goos" = windows ] && name="$name.exe"
    if [ "$FORCE" = 0 ] && [ -s "$DIR/$name" ]; then
      echo "==> 终端 ${spec}（已有产物，跳过）"
      continue
    fi
    echo "==> 终端 $spec"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -o "$DIR/$name" ./cmd/copher
  done
fi

# ---------------------------------------------------------------- 桌面包
# sidecar 由 prepare-sidecar.mjs 按 TAURI_TARGET_TRIPLE 反推 GOOS/GOARCH 现编，
# 所以每个目标先 sidecar 再 tauri build，产物在 target/<triple>/release/bundle/。
build_desktop() {
  local triple="$1" bundles="$2" runner="${3:-}"
  echo "==> 桌面 $triple ($bundles)"
  rustup target add "$triple"
  TAURI_TARGET_TRIPLE="$triple" npm --prefix desktop run sidecar
  local args=(build --target "$triple" --bundles "$bundles")
  [ -n "$runner" ] && args+=(--runner "$runner")
  (cd desktop && npx tauri "${args[@]}")
}

if [ "$BUILD" = 1 ] && [ "$DESKTOP" = 1 ]; then
  [ -d desktop/node_modules ] || npm --prefix desktop ci

  triples="aarch64-apple-darwin x86_64-apple-darwin"
  if [ "$MACONLY" = 1 ]; then
    case "$(go env GOHOSTARCH)" in
      amd64) triples="x86_64-apple-darwin" ;;
      *)     triples="aarch64-apple-darwin" ;;
    esac
  fi
  for triple in $triples; do
    case "$triple" in aarch64*) suffix=aarch64 ;; *) suffix=x64 ;; esac
    if [ "$FORCE" = 0 ] && [ -s "$DIR/Copher_${VERSION}_${suffix}.dmg" ]; then
      echo "==> 桌面 ${triple}（dmg 已有，跳过）"
      continue
    fi
    build_desktop "$triple" app,dmg
    cp desktop/src-tauri/target/"$triple"/release/bundle/dmg/Copher_"$VERSION"_*.dmg "$DIR/"
  done

  # windows nsis 交叉：cargo-xwin 负责 MSVC 工具链与 Windows SDK/CRT 下载，
  # brew 的 llvm 提供 clang-cl/lld-link/llvm-lib，nsis 提供 makensis。
  if [ "$MACONLY" = 1 ]; then
    echo "==> 桌面 windows（--mac-only 跳过）"
  elif [ "$FORCE" = 0 ] && compgen -G "$DIR/Copher_${VERSION}_*-setup.exe" >/dev/null; then
    echo "==> 桌面 windows（安装包已有，跳过）"
  else
    if ! command -v cargo-xwin >/dev/null 2>&1; then
      echo "==> 安装 cargo-xwin（首次，编译要几分钟）"
      cargo install cargo-xwin --locked
    fi

    # brew 的 makensis 3.13 在 macOS 上会因 iconv 把 wchar_t 当 UCS-2 而抛
    # std::bad_alloc（NSIS #1333），必须先装一份打了 UTF-32LE 补丁的副本。
    # 它装在 <数据目录>/bin/ 下：tauri 调 makensis 前会 env_remove NSISDIR，makensis
    # 便按「可执行文件目录的上一级」找 Stubs/Include/Plugins，这个布局正好指对；
    # 数据目录里只有指向 brew 的链接。别把二进制挪回 copher-nsis/ 根下，否则会去找
    # ~/.local/share/Stubs 并报 reading stub。
    MAKENSIS="$HOME/.local/share/copher-nsis/share/nsis/bin/makensis"
    if [ ! -x "$MAKENSIS" ]; then
      echo "==> 缺少打过补丁的 makensis，开始构建"
      "$SCRIPT_DIR/install-makensis-macos.sh"
    fi
    NSIS_PREFIX="$(brew --prefix makensis 2>/dev/null || true)"
    [ -n "$NSIS_PREFIX" ] || { echo "==> 安装 nsis（只为 Stubs/Include/Plugins）"; HOMEBREW_NO_AUTO_UPDATE=1 brew install nsis; NSIS_PREFIX="$(brew --prefix makensis)"; }
    export PATH="$(dirname "$MAKENSIS"):$PATH"
    # 仅本脚本与手工调试用；tauri 会删掉它，真正生效的是上面说的二进制布局。
    export NSISDIR="$NSIS_PREFIX/share/nsis"

    # tauri 打包前会校验缓存里 NSIS.exe 的 SHA1，缺失或不符就清空 toolset 去 GitHub
    # 重下插件 dll（国内常超时失败）。brew 的 NSIS.exe 哈希正好符合，可直接补位；
    # dll 无法本地生成，缺失时至少把来源和哈希说清楚。
    TAURI_NSIS="$HOME/Library/Caches/tauri/NSIS"
    if [ ! -f "$TAURI_NSIS/NSIS.exe" ] && [ -f "$NSISDIR/NSIS.exe" ]; then
      mkdir -p "$TAURI_NSIS"
      cp "$NSISDIR/NSIS.exe" "$TAURI_NSIS/NSIS.exe"
    fi
    if [ ! -f "$TAURI_NSIS/Plugins/x86-unicode/additional/nsis_tauri_utils.dll" ]; then
      echo "提示: 缺少 nsis_tauri_utils.dll，tauri 会去 GitHub 下载（国内可能超时）。"
      echo "      备用：从镜像下载后校验 SHA1 75197FEE3C6A814FE035788D1C34EAD39349B860，"
      echo "      放进 $TAURI_NSIS/Plugins/x86-unicode/additional/"
    fi
    LLVM_BIN="$(brew --prefix llvm 2>/dev/null)/bin"
    if [ ! -x "$LLVM_BIN/llvm-lib" ]; then
      echo "==> 安装 llvm（首次，下载较大）"
      HOMEBREW_NO_AUTO_UPDATE=1 brew install llvm
      LLVM_BIN="$(brew --prefix llvm)/bin"
    fi
    export PATH="$LLVM_BIN:$PATH"
    # xwin 下载微软 SDK/CRT 需要接受其许可；打包脚本是非交互的，这里显式接受。
    export XWIN_ACCEPT_LICENSE=1
    build_desktop x86_64-pc-windows-msvc nsis cargo-xwin
    cp desktop/src-tauri/target/x86_64-pc-windows-msvc/release/bundle/nsis/Copher_"$VERSION"_*-setup.exe "$DIR/"
  fi
fi

# ---------------------------------------------------------------- 清单
[ -d "$DIR" ] || die "目录不存在: $DIR"

python3 - "$VERSION" "$DIR" "$BASE" "$OUT" "$NOTES" <<'PY'
import datetime, hashlib, json, os, re, sys

version, directory, base, out, notes = sys.argv[1:6]
if not re.fullmatch(r"[0-9]+(\.[0-9]+)*", version):
    sys.exit(f"错误: 版本号 {version!r} 不是点分数字（如 1.0.0）——清单按数值逐段比较")

binary = re.compile(rf"^copher-{re.escape(version)}-([a-z0-9]+)-([a-z0-9]+)(\.exe)?$")

# 桌面安装包也写进 platforms：copher.me/update 那个下载页是逐行渲染这份映射的，
# 不进清单就没有下载入口（文件在服务器上也没人看得到）。键带 -desktop 后缀，
# 更新器只按 GOOS-GOARCH 精确查键，永远不会取到它们；.dmg 也不能用来 rename
# 覆盖正在运行的二进制，所以它们只服务网页下载。
installer = re.compile(rf"^Copher_{re.escape(version)}_(aarch64|x64)(-setup)?\.(dmg|exe)$")
desktop_key = {
    ("aarch64", "dmg"): "darwin-arm64-desktop",
    ("x64", "dmg"): "darwin-amd64-desktop",
    ("x64", "exe"): "windows-amd64-desktop",
}
desktop_order = ["darwin-arm64-desktop", "darwin-amd64-desktop", "windows-amd64-desktop"]


def digest(path):
    h = hashlib.sha256()
    with open(path, "rb") as fp:
        for chunk in iter(lambda: fp.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


platforms, desktop, skipped = {}, {}, []
for name in sorted(os.listdir(directory)):
    path = os.path.join(directory, name)
    if not os.path.isfile(path) or name == "latest.json":
        continue
    if os.path.getsize(path) == 0:
        sys.exit(f"错误: {name} 是空文件")

    m = binary.match(name)
    if m:
        goos, goarch, exe = m.group(1), m.group(2), m.group(3)
        if goos == "linux":  # 暂时只发布 mac/windows，目录里的旧 linux 包不进清单
            skipped.append(name)
            continue
        if exe and goos != "windows":
            skipped.append(name)
            continue
        if not exe and goos == "windows":
            skipped.append(name)
            continue
        platforms[f"{goos}-{goarch}"] = {"url": f"{base}/{name}", "sha256": digest(path)}
        continue

    m = installer.match(name)
    if m:
        key = desktop_key.get((m.group(1), m.group(3)))
        if key:
            desktop[key] = {"url": f"{base}/{name}", "sha256": digest(path)}
            continue

    skipped.append(name)

platforms.update({k: desktop[k] for k in desktop_order if k in desktop})

if not platforms:
    sys.exit(f"错误: {directory} 里没有 copher-{version}-<goos>-<goarch>[.exe] 文件——先编译再生成")

manifest = {
    "version": version,
    "notes": notes.strip(),
    "pub_date": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "platforms": platforms,
}
with open(out, "w", encoding="utf-8") as fp:
    json.dump(manifest, fp, indent=2, ensure_ascii=False)
    fp.write("\n")

print(f"已生成 {out}（版本 {version}，{len(platforms)} 个下载条目）")
for key in sorted(platforms):
    print(f"  {key:<24} {platforms[key]['sha256'][:16]}…  {platforms[key]['url']}")
if not notes.strip():
    print("提示: 没有更新说明，notes 为空——用 -n 或 -f 补一句用户能看懂的话")
if skipped:
    print("未进清单的文件: " + ", ".join(skipped))
PY

echo "==> 完成。发布：把 $DIR 整个目录传到服务器 /update/（清单 + 二进制 + 安装包）"