#!/usr/bin/env bash
# macOS launchd 常驻服务冒烟（README「daemon install」一节的主张逐条落地）。
#
#   COPHER_BIN=./copher bash scripts/daemon_launchd_smoke.sh
#
# ⚠️ 会真的往 ~/Library/LaunchAgents/dev.copher.daemon.plist 写文件、launchd 起进程——
# 脚本结尾无条件 uninstall。只想看单元文件长什么样，别跑本脚本，直接：
#   ./copher daemon install --print-only
#
# 硬主张（失败即 FAIL）：默认不写盘；写盘内容不含 COPHER_TOKEN；卸载删得干净；
# kill -9 之后 launchd 必须按 plist 里写的 KeepAlive 重新拉起。
set -u
BIN="${COPHER_BIN:-./copher}"
PLIST="$HOME/Library/LaunchAgents/dev.copher.daemon.plist"
LABEL="dev.copher.daemon"
PASS=0; FAIL=0; NOTES=""
ok(){ PASS=$((PASS+1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
no(){ FAIL=$((FAIL+1)); printf '  \033[31mFAIL\033[0m %s\n' "$1"; }
note(){ NOTES="${NOTES}\n  - $1"; printf '  \033[36mNOTE\033[0m %s\n' "$1"; }
hr(){ printf '\n\033[1m== %s\033[0m\n' "$*"; }

[ "$(uname -s)" = "Darwin" ] || { echo "launchd 冒烟只在 macOS 上跑"; exit 0; }
[ -x "$BIN" ] || { echo "找不到 $BIN"; exit 2; }
[ -e "$PLIST" ] && { echo "已存在 $PLIST —— 先手工确认它不是别的实验留下的，再删掉重跑"; exit 2; }

WORK="$(mktemp -d)"
# 数据库必须待在**真正的状态目录**里，不能跟着临时目录走：解锁配置里那些 sealed provider key
# 的密钥是**按状态目录**命名的，换了目录就是换了一把新钥匙，daemon 会在 launchd 还来不及展示
# 任何行为之前，因为解不开自己的 provider 而退出。路径问二进制要，不在脚本里硬写平台路径。
STATE="$("$BIN" daemon status | sed -n 's|.*pid file \(.*\)/copher-daemon\.pid.*|\1|p' | head -1)"
[ -n "$STATE" ] || { echo "读不到状态目录（copher daemon status 的输出格式变了？）"; exit 2; }
export COPHER_DB="$STATE/launchd-smoke.db"
# 故意给一个显眼的 token：如果它出现在单元文件里，就是泄露实锤
export COPHER_TOKEN="SHOULD-NOT-APPEAR-IN-PLIST-$$"
cleanup(){
  launchctl bootout "gui/$(id -u)/$LABEL" >/dev/null 2>&1
  "$BIN" daemon uninstall --yes >/dev/null 2>&1
  rm -rf "$WORK"
  rm -f "$STATE/launchd-smoke.db" "$STATE/launchd-smoke.db-wal" "$STATE/launchd-smoke.db-shm"
}
trap cleanup EXIT

hr "1) --print-only：只打印，一个字都不写盘"
"$BIN" daemon install --print-only > "$WORK/print.txt" 2>&1 && ok "install --print-only 退出 0" || no "install --print-only 失败"
if [ -e "$PLIST" ]; then no "--print-only 之后 plist 竟然存在（README 承诺默认不写盘）"; else ok "--print-only 未写盘"; fi
grep -qi "LaunchAgents" "$WORK/print.txt" && ok "输出说明了落点" || note "print-only 输出里没看到目标路径说明"

hr "2) --yes：真装；token 绝不进单元文件"
"$BIN" daemon install --yes >/dev/null 2>&1
if [ -e "$PLIST" ]; then ok "plist 已写入 ~/Library/LaunchAgents"; else no "--yes 之后 plist 不存在"; exit 1; fi
if grep -q "SHOULD-NOT-APPEAR-IN-PLIST" "$PLIST"; then
  no "!!! COPHER_TOKEN 泄进了 plist（README 声称被排除在白名单外）"
else
  ok "plist 里没有 COPHER_TOKEN"
fi
grep -q "COPHER_DB" "$PLIST" && note "plist 含 COPHER_DB 键（白名单成员，合规）"
"$BIN" daemon status | tee "$WORK/status1.txt" >/dev/null; note "status 输出: $(head -c 120 "$WORK/status1.txt" | tr '\n' ' ')"

hr "3) launchctl 装载 + 崩溃观察"
# The pid comes from `launchctl print` where the machine has it, because `launchctl list`
# drops the row entirely once the job has been booted and exited, and "no row" is exactly
# the case this step is supposed to tell apart from "running".
job_pid(){
  local p=""
  p="$(launchctl print "gui/$(id -u)/$LABEL" 2>/dev/null |
      sed -n 's/^[[:space:]]*\(pid = \)\([0-9][0-9]*\).*/\2/p' | head -1)"
  [ -n "$p" ] || p="$(launchctl list 2>/dev/null | awk -v l="$LABEL" '$3==l {print $1}' | head -1)"
  printf '%s' "$p"
}
# 先 bootout 再 bootstrap：同一个 label 刚被 bootout 过时，launchd 会先回一句
# "Load failed: 5: Input/output error"（本轮实测过），把它当成硬失败就会把脚本变成
# 需要重跑两次的东西。清干净 + 重试一次，才是"装载失败"这个断言真正的判据。
launchctl bootout "gui/$(id -u)/$LABEL" >/dev/null 2>&1
BOOT_ERR="$(launchctl bootstrap "gui/$(id -u)" "$PLIST" 2>&1)"
if [ -n "$BOOT_ERR" ]; then
  sleep 2
  launchctl bootout "gui/$(id -u)/$LABEL" >/dev/null 2>&1
  BOOT_ERR="$(launchctl bootstrap "gui/$(id -u)" "$PLIST" 2>&1)"
fi
[ -n "$BOOT_ERR" ] && note "bootstrap 输出: $(echo "$BOOT_ERR" | head -1)"
sleep 3
PID_BEFORE="$(job_pid)"
ERRLOG="$(dirname "$COPHER_DB")/copher-daemon.err"
if [ "${PID_BEFORE:-}" != "" ] && [ "$PID_BEFORE" != "-" ]; then
  ok "launchd 已拉起进程 (pid=$PID_BEFORE)"
  # plist 里有 RunAtLoad + KeepAlive{SuccessfulExit:false}（--print-only 可见），
  # 所以"被 kill -9 之后要回来"是这台机器该兑现的承诺，不是观察项。
  kill -9 "$PID_BEFORE" 2>/dev/null
  # launchd 有自己的节流（同一 job 快速连续退出时，重新拉起最慢会拖到 10 秒以上，本机实测
  # 出现过），所以"5 秒内没回来"不能直接判死。轮询到 25 秒，把真实延迟报出来。
  PID_AFTER=""; WAITED=0
  while [ "$WAITED" -lt 25 ]; do
    sleep 2; WAITED=$((WAITED+2))
    PID_AFTER="$(job_pid)"
    if [ "${PID_AFTER:-}" != "" ] && [ "$PID_AFTER" != "-" ] && [ "$PID_AFTER" != "$PID_BEFORE" ]; then break; fi
  done
  if [ "${PID_AFTER:-}" != "" ] && [ "$PID_AFTER" != "-" ] && [ "$PID_AFTER" != "$PID_BEFORE" ]; then
    ok "崩溃观察: kill -9 后被重新拉起 (pid $PID_BEFORE → ${PID_AFTER}，${WAITED}s) —— KeepAlive 语义兑现"
  else
    no "崩溃观察: 25s 内未被重新拉起 (pid=${PID_AFTER:--}) —— plist 写了 KeepAlive 却没生效，README 的承诺是假的"
  fi
  LOG="$(dirname "$COPHER_DB")/copher.log"
  note "copher 自己的日志里最后的 daemon started pid: $(grep -o 'msg="daemon started" pid=[0-9]*' "$LOG" 2>/dev/null | tail -3 | sed 's/.*pid=//' | tr '\n' ' ')(本轮 $PID_BEFORE → $PID_AFTER)"
else
  no "launchd 装载后没有活着的 pid —— 常驻这一条根本没验到。$(basename "$ERRLOG") 末尾: $(tail -3 "$ERRLOG" 2>/dev/null | tr '\n' ' ')"
fi

hr "4) uninstall：只删自己写的那份"
"$BIN" daemon uninstall --yes >/dev/null 2>&1
[ -e "$PLIST" ] && no "uninstall 之后 plist 还在" || ok "plist 已删除"
if echo "not ours" > "$PLIST"; then
  "$BIN" daemon uninstall --yes >/dev/null 2>&1
  if grep -q "not ours" "$PLIST"; then ok "外来同名文件不被误删（标记行判定生效）"; else no "uninstall 删了不是自己写的文件！"; fi
  rm -f "$PLIST"
fi

hr "结论"
printf 'PASS=%d FAIL=%d\n观察项:%b\n' "$PASS" "$FAIL" "${NOTES:-  (无)}"
[ "$FAIL" -eq 0 ] || exit 1
exit 0
