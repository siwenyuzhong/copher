#!/usr/bin/env bash
# 在 macOS 上构建一个可用的 makensis，产物落在
# ~/.local/share/copher-nsis/share/nsis/bin/makensis。
#
# NSIS 3.13 在 macOS 上会把 "wchar_t" 传给 libiconv，而 macOS 自带的 libiconv 认它为
# UCS-2（2 字节），NSIS 自己的 wchar_t 却是 4 字节。脚本一长（tauri 生成的安装脚本就是）
# WCToUTF16LEHlpr::Create 就会失败，ExeHeadStringList::add 抛 std::bad_alloc，报错只有
# 一句 "std::bad_alloc"，看不到源头（NSIS bug #1333）。修法是把 iconv 的目标编码换成
# 等价的 "UTF-32LE"，所以这里下源码、打补丁、现编一个。
#
# brew 的 nsis 只用来提供 Stubs/Include/Plugins 数据，不借用它那个会崩的 makensis。
#
# 二进制的摆放位置不是随便挑的：tauri 在 macOS 上调用 makensis 前会 env_remove
# NSISDIR，makensis 只好按自己的位置找数据目录——无 NSISDIR 时它取「可执行文件所在
# 目录的上一级」再拼 Stubs/Include/Plugins。放在 <数据目录>/bin/makensis，这个上一级
# 正好是数据目录，所以 tauri 删不删 NSISDIR 都能跑；放在 copher-nsis/makensis 时上一级
# 是 ~/.local/share，于是报 reading stub ".../.local/share/Stubs/zlib-x86-unicode"。
set -euo pipefail

VER=3.13
DEST="$HOME/.local/share/copher-nsis"
DATA="$DEST/share/nsis"
CACHE="$HOME/Library/Caches/copher-nsis"
SRC="$CACHE/nsis-$VER-src"
TARBALL="$SRC.tar.bz2"
URL="https://downloads.sourceforge.net/project/nsis/NSIS%203/$VER/nsis-$VER-src.tar.bz2"

[ "$(uname -s)" = Darwin ] || { echo "错误: 这个脚本只处理 macOS 的 iconv 问题" >&2; exit 1; }

if ! command -v scons >/dev/null 2>&1; then
  echo "==> 安装 scons"
  HOMEBREW_NO_AUTO_UPDATE=1 brew install scons
fi

NSIS_PREFIX="$(brew --prefix makensis 2>/dev/null || true)"
if [ -z "$NSIS_PREFIX" ] || [ ! -d "$NSIS_PREFIX/share/nsis/Stubs" ]; then
  echo "==> 安装 nsis（只为 Stubs/Include/Plugins）"
  HOMEBREW_NO_AUTO_UPDATE=1 brew install nsis
  NSIS_PREFIX="$(brew --prefix makensis)"
fi

if [ ! -s "$TARBALL" ]; then
  echo "==> 下载 NSIS $VER 源码"
  mkdir -p "$CACHE"
  curl -fL --retry 3 -o "$TARBALL.part" "$URL"
  mv "$TARBALL.part" "$TARBALL"
fi

rm -rf "$SRC"
tar -xjf "$TARBALL" -C "$CACHE"
[ -d "$SRC/Source" ] || { echo "错误: 压缩包里没有 $VER/Source" >&2; exit 1; }

echo "==> 打补丁：iconv 的 \"wchar_t\" -> \"UTF-32LE\""
sed -i '' 's/"wchar_t"/"UTF-32LE"/g' "$SRC/Source/util.cpp" "$SRC/Source/utf.cpp"
grep -q '"UTF-32LE"' "$SRC/Source/utf.cpp" || { echo "错误: 补丁没生效" >&2; exit 1; }

echo "==> 编译 makensis（约 1 分钟）"
mkdir -p "$DEST"
(cd "$SRC" && scons -Q SKIPSTUBS=all SKIPPLUGINS=all SKIPUTILS=all SKIPMISC=all \
  NSIS_CONFIG_CONST_DATA_PATH=no PREFIX="$DEST" install-compiler)

# 摆成 NSIS 的默认布局：<数据目录>/bin/makensis，数据目录本身是指向 brew 的链接。
# 这样 makensis 不依赖 NSISDIR 就能找到 Stubs/Include/Plugins（tauri 会删掉该变量）。
echo "==> 安装到 $DATA/bin/makensis"
mkdir -p "$DATA/bin"
mv -f "$DEST/makensis" "$DATA/bin/makensis"
chmod +x "$DATA/bin/makensis"
for entry in "$NSIS_PREFIX/share/nsis"/*; do
  base="$(basename "$entry")"
  [ "$base" = bin ] && continue
  ln -sfn "$entry" "$DATA/$base"
done

echo "==> 冒烟：不设 NSISDIR，打一个空安装包"
printf 'Name "t"\nOutFile "%s/nsistest.exe"\nRequestExecutionLevel user\nSection\nSectionEnd\n' "$CACHE" > "$CACHE/nsistest.nsi"
(cd /tmp && env -u NSISDIR "$DATA/bin/makensis" "$CACHE/nsistest.nsi" >/dev/null) \
  || { echo "错误: 缺少 NSISDIR 时找不到 Stubs，检查 $DATA 的布局" >&2; exit 1; }
rm -f "$CACHE/nsistest.nsi" "$CACHE/nsistest.exe"

echo "==> 完成: $DATA/bin/makensis"
echo "    make-latest-json.sh 会把它放进 PATH；数据目录随二进制布局自动解析"
