#!/usr/bin/env bash
# Linux systemd 常驻服务冒烟（README「daemon install」一节在 Linux 侧的主张逐条落地）。
#
#   COPHER_BIN=./copher bash scripts/daemon_systemd_smoke.sh
#
# ⚠️ 会真的往 ~/.config/systemd/user/copher.service 写文件并起进程——脚本结尾无条件
# stop + uninstall。只想看单元文件长什么样：./copher daemon install --print-only
#
# 硬主张（失败即 FAIL）：默认不写盘；写盘内容不含 COPHER_TOKEN；`--print-only` 打印的
# 就是 `--yes` 写出的那份；`Restart=on-failure` 在真机上兑现（kill -9 后被拉起）；
# uninstall 删得干净、且不动没有标记行的外来同名文件。
#
# 与 launchd 那份脚本共享的两个前提，这里同样成立：
#   - 数据库必须待在真正的状态目录里（换目录 = 换 master key = daemon 解不开 provider 秒退）
#   - 崩溃后重新拉起有服务管理器自己的节流，所以轮询到 25 秒并把真实延迟报出来
set -u
BIN="${COPHER_BIN:-./copher}"
UNIT="$HOME/.config/systemd/user/copher.service"
SVC="copher"
PASS=0; FAIL=0; NOTES=""
ok(){ PASS=$((PASS+1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
no(){ FAIL=$((FAIL+1)); printf '  \033[31mFAIL\033[0m %s\n' "$1"; }
note(){ NOTES="${NOTES}\n  - $1"; printf '  \033[36mNOTE\033[0m %s\n' "$1"; }
hr(){ printf '\n\033[1m== %s\033[0m\n' "$*"; }

[ "$(uname -s)" = "Linux" ] || { echo "systemd 冒烟只在 Linux 上跑（macOS 用 scripts/daemon_launchd_smoke.sh）"; exit 0; }
[ -x "$BIN" ] || { echo "找不到 $BIN"; exit 2; }
command -v systemctl >/dev/null || { echo "这台机器没有 systemctl——容器里跑不了本脚本"; exit 2; }
if ! systemctl --user is-system-running >/dev/null 2>&1; then
  echo "连不上用户级 systemd bus（XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-未设置}）。"
  echo "先登录一个有 PAM 会话的终端，或：loginctl enable-linger $USER && export XDG_RUNTIME_DIR=/run/user/$(id -u)"
  exit 2
fi
[ -e "$UNIT" ] && { echo "已存在 $UNIT —— 先手工确认它不是别的实验留下的，再删掉重跑"; exit 2; }

WORK="$(mktemp -d)"
# 状态目录问二进制要，不在脚本里硬写平台路径（详见 launchd 脚本里同一条注释）。
STATE="$("$BIN" daemon status | sed -n 's|.*pid file \(.*\)/copher-daemon\.pid.*|\1|p' | head -1)"
[ -n "$STATE" ] || { echo "读不到状态目录（copher daemon status 的输出格式变了？）"; exit 2; }
export COPHER_DB="$STATE/systemd-smoke.db"
# 故意给一个显眼的 token：如果它出现在单元文件里，就是泄露实锤
export COPHER_TOKEN="SHOULD-NOT-APPEAR-IN-UNIT-$$"
cleanup(){
  systemctl --user stop "$SVC" >/dev/null 2>&1
  "$BIN" daemon uninstall --target user --yes >/dev/null 2>&1
  systemctl --user daemon-reload >/dev/null 2>&1
  rm -rf "$WORK"
  rm -f "$STATE/systemd-smoke.db" "$STATE/systemd-smoke.db-wal" "$STATE/systemd-smoke.db-shm"
}
trap cleanup EXIT

hr "1) --print-only：只打印，一个字都不写盘"
"$BIN" daemon install --target user --print-only > "$WORK/print.txt" 2> "$WORK/print.err" \
  && ok "install --print-only 退出 0" || no "install --print-only 失败"
if [ -e "$UNIT" ]; then no "--print-only 之后单元文件竟然存在（README 承诺默认不写盘）"; else ok "--print-only 未写盘"; fi
grep -qi "systemd/user" "$WORK/print.err" && ok "输出说明了落点" || note "print-only 输出里没看到目标路径说明"
grep -q "^Restart=on-failure" "$WORK/print.txt" && ok "生成的单元带 Restart=on-failure" || no "单元文件没有 Restart= —— 崩了躺平的常驻不是常驻"
grep -q "^RestartSec=" "$WORK/print.txt" && ok "并且写明了重启间隔（$(grep -m1 '^RestartSec=' "$WORK/print.txt")）"

hr "2) --yes：真装；token 绝不进单元文件；打印的=写盘的"
"$BIN" daemon install --target user --yes >/dev/null 2>&1
if [ -e "$UNIT" ]; then ok "单元已写入 ~/.config/systemd/user/"; else no "--yes 之后单元文件不存在"; exit 1; fi
if grep -q "SHOULD-NOT-APPEAR-IN-UNIT" "$UNIT"; then
  no "!!! COPHER_TOKEN 泄进了单元文件（README 声称它被排除在白名单外）"
else
  ok "单元里没有 COPHER_TOKEN"
fi
# 白名单之外的键一个都不许出现在 Environment= 行里，否则任何 env 都可能被带进常驻进程。
BAD_ENV="$(grep '^Environment=' "$UNIT" | grep -vE 'COPHER_DB|COPHER_MODEL|COPHER_ADDR|XDG_DATA_HOME|XDG_CONFIG_HOME' || true)"
[ -z "$BAD_ENV" ] && ok "Environment= 只含白名单键" || no "单元里出现了白名单外的环境变量: $BAD_ENV"
# 打印的那份与写盘的那份必须逐字相同，否则"--print-only 先看再装"是个假承诺。
if diff "$WORK/print.txt" "$UNIT" >/dev/null 2>&1; then
  ok "--print-only 打印的就是写进盘的那份（逐字相同）"
else
  no "--print-only 与 --yes 的内容不一致：$(diff "$WORK/print.txt" "$UNIT" | head -4 | tr '\n' ' ')"
fi
note "status 输出: $("$BIN" daemon status | head -1 | tr '\n' ' ')"

hr "3) systemd 拉起 + 崩溃观察"
systemctl --user daemon-reload
systemctl --user start "$SVC"
sleep 3
if [ "$(systemctl --user is-active "$SVC" 2>/dev/null)" = "active" ]; then
  PID_BEFORE="$(systemctl --user show "$SVC" -p MainPID --value)"
  ok "systemd 已拉起进程 (pid=$PID_BEFORE, 单元类型 $(systemctl --user show "$SVC" -p Type --value))"
  kill -9 "$PID_BEFORE" 2>/dev/null
  PID_AFTER=""; WAITED=0
  while [ "$WAITED" -lt 25 ]; do
    sleep 2; WAITED=$((WAITED+2))
    if [ "$(systemctl --user is-active "$SVC" 2>/dev/null)" = "active" ]; then
      PID_AFTER="$(systemctl --user show "$SVC" -p MainPID --value)"
      [ "$PID_AFTER" != "0" ] && [ "$PID_AFTER" != "$PID_BEFORE" ] && break
    fi
  done
  if [ "${PID_AFTER:-0}" != "0" ] && [ "${PID_AFTER:-}" != "$PID_BEFORE" ]; then
    ok "崩溃观察: kill -9 后被重新拉起 (pid $PID_BEFORE → $PID_AFTER，${WAITED}s) —— Restart=on-failure 兑现"
    note "systemd 计的重启次数: $(systemctl --user show "$SVC" -p NRestarts --value)；ExecMainStatus: $(systemctl --user show "$SVC" -p ExecMainStatus --value)"
  else
    no "崩溃观察: 25s 内未被重新拉起 (MainPID=${PID_AFTER:-0}) —— 单元写了 Restart=on-failure 却没生效，README 的承诺是假的"
  fi
  # `daemon status` 是 copher 自己的眼睛，它读的是 pid 文件而不是服务管理器的状态，
  # 所以"常驻由 systemd 带着跑"这一条必须在 copher 侧也看得见，否则用户按 README 排查时
  # 会以为没起。
  STATUS1="$("$BIN" daemon status | head -2 | tr '\n' ' ')"
  SELF_PID="$(printf '%s' "$STATUS1" | sed -n 's/.*pid  *\([0-9][0-9]*\).*/\1/p' | head -1)"
  if echo "$STATUS1" | grep -qi "running"; then
    if [ "$SELF_PID" = "$PID_AFTER" ]; then
      ok "copher 自己也知道它在跑（daemon status=running，pid=$SELF_PID 与 systemd 的 MainPID 一致）"
    else
      no "systemd 的 MainPID=$PID_AFTER，copher daemon status 报的 pid=${SELF_PID:-无} —— 两套状态各说各话：$STATUS1"
    fi
  else
    no "systemd 说 active，copher daemon status 却说：$STATUS1 —— 两套状态各说各话"
  fi
else
  no "systemctl --user start 之后不是 active（状态: $(systemctl --user is-active "$SVC" 2>&1)）。用户日志末尾: $(journalctl --user -u "$SVC" -n 3 --no-pager 2>/dev/null | tr '\n' ' ')"
fi

hr "3b) enable：单元的 [Install] 段是真的（登录后自启这件事有落点）"
WANTS="$HOME/.config/systemd/user/default.target.wants"
systemctl --user enable "$SVC" >/dev/null 2>&1 && ok "systemctl --user enable 成功" || no "enable 失败（单元的 [Install]/WantedBy 是假的）"
if [ "$(systemctl --user is-enabled "$SVC" 2>/dev/null)" = "enabled" ]; then
  ok "is-enabled=enabled，链接指向单元文件: $(ls -l "$WANTS/$SVC.service" 2>/dev/null | sed 's|.* -> |→ |')"
else
  no "enable 之后 is-enabled 说「$(systemctl --user is-enabled "$SVC" 2>&1)」"
fi
systemctl --user disable "$SVC" >/dev/null 2>&1
[ ! -e "$WANTS/$SVC.service" ] && ok "disable 把符号链接收干净了" || no "disable 之后 $WANTS/$SVC.service 还在"

hr "4) uninstall：只删自己写的那份，并说清还要 disable"
systemctl --user stop "$SVC" >/dev/null 2>&1
UNINSTALL_OUT="$("$BIN" daemon uninstall --target user --yes 2>&1)"
printf '%s\n' "$UNINSTALL_OUT" | grep -q 'disable' && ok "uninstall 提示了还要跑 systemctl --user disable（删文件不等于停用）" || no "uninstall 只删文件却不告诉用户单元还挂着"
[ -e "$UNIT" ] && no "uninstall 之后单元文件还在" || ok "单元已删除"
if echo "not ours" > "$UNIT"; then
  "$BIN" daemon uninstall --target user --yes >/dev/null 2>&1
  if grep -q "not ours" "$UNIT"; then ok "外来同名文件不被误删（标记行判定生效）"; else no "uninstall 删了不是自己写的文件！"; fi
  rm -f "$UNIT"
fi

hr "结论"
printf 'PASS=%d FAIL=%d\n观察项:%b\n' "$PASS" "$FAIL" "$NOTES"
[ "$FAIL" -eq 0 ] || printf '上面这些 FAIL 是 systemd 这一面还没兑现的主张。\n'
[ "$FAIL" -eq 0 ]
