#!/usr/bin/env bash
# Build the MyGo desktop shell for copher.
#
# This is the sibling of desktop/package.json's Tauri scripts. It lives here
# so the two desktop builds are completely independent: this script never
# touches desktop/src-tauri, and the Tauri scripts never touch this directory.
#
# copher itself is shipped as an auxiliary executable under resources/<platform>/
# bin/copher, which mygo copies into the app bundle and signs (required on
# Apple silicon). At runtime the shell finds it with App.Path(PathResources).
#
# Usage:
#   ./build-mygo.sh dev                       # prepare sidecar + mygo dev
#   ./build-mygo.sh build [platform ...]      # prepare sidecars + mygo build
#   ./build-mygo.sh sidecar [platform ...]    # just build sidecar binaries
#
# Platform tokens are GOOS/GOARCH, e.g. darwin/arm64 darwin/amd64 windows/amd64
# linux/arm64. Default: the host platform.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"

# The user's Go toolchain (via `g`) is what mygo needs. Fall back to `go` on
# PATH when it is already the right version.
GO_BIN="${GO_BIN:-}"
if [ -z "$GO_BIN" ]; then
  if [ -x "$HOME/.g/go/bin/go" ]; then
    GO_BIN="$HOME/.g/go/bin/go"
  else
    GO_BIN="go"
  fi
fi
echo "[mygo] using $("$GO_BIN" version)"

host_platform() {
  local os arch
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  [ "$os" = "darwin" ] || os="linux"
  case "$(uname -m)" in
    arm64|aarch64) arch="arm64" ;;
    *) arch="amd64" ;;
  esac
  echo "$os/$arch"
}

# Build the copher sidecar for one GOOS/GOARCH into resources/<platform>/bin/.
build_sidecar() {
  local platform="$1" goos="${1%/*}" goarch="${1#*/}"
  # mygo platform resource dirs use a hyphen, e.g. darwin-arm64 (not
  # darwin/arm64). mygo strips that dir when copying into the bundle, so
  # resources/darwin-arm64/bin/copher lands at Contents/Resources/bin/copher.
  local platdir="${platform//\//-}"
  local dir="$HERE/resources/$platdir/bin"
  local name="copher"
  echo "[mygo] building copher sidecar for $platform ..."
  if [ ! -f "$ROOT/internal/httpapi/ui/index.html" ]; then
    echo "[mygo] 缺少 internal/httpapi/ui/index.html，请先构建 web 前端：" >&2
    echo "       npm --prefix web ci && npm --prefix web run build" >&2
    exit 1
  fi
  mkdir -p "$dir"
  (cd "$ROOT" && GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0 "$GO_BIN" build -o "$dir/$name" ./cmd/copher)
  echo "[mygo] sidecar ready: $dir/$name"
}

prepare_icon() {
  if [ ! -f "$HERE/resources/icon.png" ]; then
    mkdir -p "$HERE/resources"
    cp "$ROOT/desktop/icon-source.png" "$HERE/resources/icon.png"
    echo "[mygo] copied icon -> resources/icon.png"
  fi
}

cmd="${1:-build}"
shift || true
platforms=("$@")
[ "${#platforms[@]}" -gt 0 ] || platforms=("$(host_platform)")

for p in "${platforms[@]}"; do
  build_sidecar "$p"
done
prepare_icon

case "$cmd" in
  dev)
    # dev only supports the host platform; point the shell at that sidecar.
    local host_platdir
    host_platdir="$(host_platform)"
    host_platdir="${host_platdir//\//-}"
    export COPHER_SIDECAR="$HERE/resources/$host_platdir/bin/copher"
    echo "[mygo] running mygo dev..."
    exec "$GO_BIN" tool mygo dev
    ;;
  build)
    echo "[mygo] running mygo build for: ${platforms[*]}"
    args=()
    for p in "${platforms[@]}"; do args+=("$p"); done
    exec "$GO_BIN" tool mygo build -platform "$(IFS=,; echo "${args[*]}")"
    ;;
  sidecar)
    echo "[mygo] sidecar(s) only, done."
    ;;
  *)
    echo "usage: $0 {dev|build|sidecar} [platform ...]" >&2
    exit 2
    ;;
esac
