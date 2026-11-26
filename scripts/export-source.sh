#!/usr/bin/env bash
# 生成不含制品的纯代码副本（默认输出到 ~/Desktop/copher-source）。
#
#   bash scripts/export-source.sh                  # 复制到 ~/Desktop/copher-source
#   bash scripts/export-source.sh /path/to/out     # 指定输出目录
#   bash scripts/export-source.sh --zip            # 复制后再打一个同名 .zip
#
# 排除：编译产物（bin/dist/target/.next/out）、依赖（node_modules）、
# Tauri sidecar 二进制与生成目录、git 历史、IDE/运行时本地状态。
# 保留 internal/httpapi/ui（go:embed 必需，git 跟踪）与各类 dotfile 配置。
set -euo pipefail

SRC="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NAME="$(basename "$SRC")-source"
DEST="$HOME/Desktop/$NAME"
ZIP=0

for arg in "$@"; do
  case "$arg" in
    --zip) ZIP=1 ;;
    -h|--help) grep '^#' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) DEST="$arg" ;;
  esac
done

# 输出目录不能位于源码树内，否则 rsync 会自吞
case "$(cd "$(dirname "$DEST")" && pwd)/$(basename "$DEST")" in
  "$SRC"/*) echo "错误：输出目录不能在源码树内：$DEST" >&2; exit 1 ;;
esac

# rsync --delete 会清空目标目录里的多余文件：只允许空目录或上次导出的副本
if [ -d "$DEST" ] && [ -n "$(ls -A "$DEST")" ] && [ ! -f "$DEST/go.mod" ]; then
  echo "错误：$DEST 非空且不像上次导出的副本（缺 go.mod），拒绝覆盖" >&2
  exit 1
fi

mkdir -p "$DEST"
rsync -a --delete \
  --exclude='.git' \
  --exclude='.DS_Store' \
  --exclude='.idea' \
  --exclude='.copher' \
  --exclude='/bin/' \
  --exclude='/dist/' \
  --exclude='node_modules' \
  --exclude='/desktop/src-tauri/target/' \
  --exclude='/desktop/src-tauri/binaries/' \
  --exclude='/desktop/src-tauri/gen/' \
  --exclude='/web/.next/' \
  --exclude='/web/out/' \
  --exclude='*.tsbuildinfo' \
  "$SRC/" "$DEST/"

FILES=$(find "$DEST" -type f | wc -l | tr -d ' ')
SIZE=$(du -sh "$DEST" | cut -f1)
echo "纯代码副本：${DEST}（${FILES} 个文件，${SIZE}）"

if [ "$ZIP" -eq 1 ]; then
  (cd "$(dirname "$DEST")" && zip -qry "$NAME.zip" "$(basename "$DEST")")
  echo "压缩包：$(dirname "$DEST")/$NAME.zip（$(du -sh "$(dirname "$DEST")/$NAME.zip" | cut -f1)）"
fi