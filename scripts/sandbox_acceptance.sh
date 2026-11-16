#!/usr/bin/env bash
# Linux 沙箱（Landlock + rlimit + netns）真机验收脚本。
#
#   COPHER_BIN=./bin/copher bash scripts/sandbox_acceptance.sh
#
# 三种内核都要给出结论，而不是"跑不了就红"：
#   - <5.13 无 Landlock      → 只验一条主张：必须硬拒绝，且拒绝时一个字节都不许执行
#   - 5.13 ~ 6.6（ABI 1..3） → workspace 全量；strict 的网络闸门走 netns（userns 可用时），
#                              不可用则硬拒绝
#   - >=6.7（ABI 4）         → workspace + strict 全量，且 strict 走 Landlock 的 TCP 规则，
#                              连回环一起拒
#
# 最后一段与内核档位无关：点名的闸门（--net-gate landlock|namespace）要么按点名生效、
# 要么拒绝且不执行，拼错的名称必须被点出来——静默换成另一条腿是最坏的那种"通过"。
#
# 退出码：有 FAIL 则 1。SKIP 不算失败，但汇总会点名——换内核更高的机器再跑才算全量。
set -u
BIN="${COPHER_BIN:-./bin/copher}"
PASS=0; FAIL=0; SKIP=0; FAILED_NAMES=""

pass(){ PASS=$((PASS+1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
fail(){ FAIL=$((FAIL+1)); FAILED_NAMES="${FAILED_NAMES}\n  - $1"; printf '  \033[31mFAIL\033[0m %s\n' "$1"; }
skip(){ SKIP=$((SKIP+1)); printf '  \033[33mSKIP\033[0m %s (%s)\n' "$1" "${2:-}"; }
hr(){ printf '\n\033[1m== %s\033[0m\n' "$*"; }

# expect_run   NAME FLAGS... —— 期望退出码 0
# expect_block NAME FLAGS... —— 期望退出码非 0（被挡住）
expect_run(){ local n="$1"; shift; if sb "$@" >/dev/null 2>&1; then pass "$n"; else fail "$n —— 期望成功却失败了"; fi; }
expect_block(){ local n="$1"; shift; if sb "$@" >/dev/null 2>&1; then fail "$n —— 期望被拦却成功了"; else pass "$n"; fi; }
# expect_refuse NAME SENTINEL FLAGS... —— 期望沙箱拒绝启动：非 0 退出，且哨兵文件不存在（命令根本没跑）
expect_refuse(){ local n="$1" sentinel="$2"; shift 2
  sb "$@" >/dev/null 2>&1; local rc=$?
  if [ "$rc" -eq 0 ];        then fail "$n —— 期望拒绝，退出码却是 0"
  elif [ -e "$sentinel" ];   then fail "$n —— 拒绝了，但命令照样跑了（哨兵存在 = 静默放行）"
  else pass "$n"; fi; }

[ "$(uname -s)" = "Linux" ] || { echo "只在 Linux 真机/VM 上跑（macOS 的 sandbox-exec 分支走 shell 工具路径，不在本脚本范围）"; exit 0; }
[ -x "$BIN" ] || { echo "找不到可执行文件 $BIN —— 先 go build -o bin/copher ./cmd/copher"; exit 2; }

hr "probe：这台内核能给出什么"
PROBE="$("$BIN" sandbox --probe 2>/dev/null)" || { echo "  probe 失败"; exit 2; }
echo "$PROBE" | sed 's/^/  /'
LK=false; UTS=false
echo "$PROBE" | grep -q '"landlock": *true' && LK=true
echo "$PROBE" | grep -q '"userNamespaces": *true' && UTS=true
ABI_NUM="$(echo "$PROBE" | sed -n 's/.*"landlockAbi": *\([0-9]*\).*/\1/p')"; ABI_NUM="${ABI_NUM:-0}"

# 目录约定：WS 是工作区；OUT 与 WS 同在 $HOME 下但在工作区外（放 /tmp 会假绿——沙箱本来就放行临时目录）
ROOT="$HOME/.copher-acceptance.$$"
WS="$ROOT/ws"; OUT="$ROOT/outside"; EX="$ROOT/extra"
mkdir -p "$WS" "$OUT" "$EX"
trap 'rm -rf "$ROOT"' EXIT
sb(){ "$BIN" sandbox --workspace "$WS" "$@"; }

hr "硬拒绝语义（任何内核都必须成立）"
if [ "$LK" = false ]; then
  expect_refuse "无Landlock: workspace 拒绝且未执行" "$WS/RAN_WS" --mode workspace -- sh -c "touch $WS/RAN_WS"
  expect_refuse "无Landlock: strict 拒绝且未执行"    "$WS/RAN_ST" --mode strict   -- sh -c "touch $WS/RAN_ST"
  hr "结论"
  printf '内核 %s 没有 Landlock：已验证的是「拒绝」这一半；fs/net 正向矩阵需要在 5.13+ 上再跑\n' "$(uname -r)"
  printf 'PASS=%d FAIL=%d SKIP=%d\n' "$PASS" "$FAIL" "$((SKIP+8))"
  [ "$FAIL" -eq 0 ] && exit 0 || exit 1
fi

hr "workspace：文件系统边界（Landlock ABI=${ABI_NUM}）"
expect_run    "ws: 工作区内可写"                  --mode workspace -- sh -c "echo ok > $WS/in.txt"
expect_block  "ws: 工作区外（同盘 $HOME 下）不可写" --mode workspace -- sh -c "echo bad > $OUT/escape.txt"
expect_run    "ws: TMPDIR 可写"                   --mode workspace -- sh -c "echo ok > \"${TMPDIR:-/tmp}/copher-acc-tmp.$$\""
expect_run    "ws: --allow-write 追加目录可写"    --mode workspace --allow-write "$EX" -- sh -c "echo ok > $EX/extra.txt"
expect_run    "ws: 工作区外可读（设计如此，不装虚拟机）" --mode workspace -- cat /etc/hostname
expect_run    "ws: exec 位没被挡（还能跑 sh）"    --mode workspace -- sh -c "echo ok"

hr "rlimit：资源上限"
expect_block  "FSIZE: 超限写大文件被 SIGXFSZ 掐死" --file-size 10000 -- sh -c "head -c 200000 /dev/zero > $WS/big.bin"
if command -v timeout >/dev/null; then
  t0=$(date +%s)
  timeout 60 sb --mode workspace --cpu 5 --procs 120 -- sh -c 'echo start; :(){ :|:& };:' >/dev/null 2>&1
  rc=$?; el=$(( $(date +%s) - t0 ))
  if [ "$rc" -ne 0 ] && [ "$el" -lt 55 ]; then pass "NPROC+CPU: fork 炸弹被掐死 (rc=$rc, ${el}s)"
  elif [ "$rc" -eq 0 ]; then fail "fork 炸弹正常退出 rc=0（闸门没起作用）"
  else fail "fork 炸弹靠 timeout 兜底才收场 (rc=$rc, ${el}s) —— 内核闸门没拦住"; fi
else
  skip "fork 炸弹" "没有 timeout 命令，不敢裸跑"
fi
bash -c "ulimit -u 300 2>/dev/null || exit 77; '$BIN' sandbox --workspace '$WS' --procs 4096 -- true" >/dev/null 2>&1
rc=$?
if [ "$rc" -eq 0 ]; then pass "夹取: 软限300 下请求 --procs 4096 → 夹住后照常启动"
elif [ "$rc" -eq 77 ]; then skip "夹取" "ulimit -u 降不下去"
else fail "夹取: 请求被已有软限压住反而挡住了命令 (rc=$rc)"; fi
if command -v python3 >/dev/null; then
  expect_run   "AS: 小分配在 256MiB 限内可跑"      --address-space 268435456 -- python3 -c "sum(range(100))"
  expect_block "AS: 2GiB 分配被 RLIMIT_AS 拒掉"    --address-space 268435456 -- python3 -c "bytearray(2*1024*1024*1024)"
else
  skip "AS 测试" "没有 python3"
fi

hr "seccomp：过滤器确实挂在了被 exec 的那个程序上"
# 这台机器上 unshare 这类被拒调用可能本来就不可用（Ubuntu 24.04 的 AppArmor userns profile），
# 那就没有"照出影子"的对照物。/proc/self/status 里的 Seccomp 字段不需要任何特权调用，
# 它是内核对"你这个进程身上挂了什么"的直接回答。
if echo "$PROBE" | grep -q '"seccomp": *true'; then
  expect_run "被约束的程序处于 seccomp filter 模式 (=2)" \
    --mode workspace -- sh -c "grep '^Seccomp:' /proc/self/status | grep -q '2'"
  expect_run "--no-seccomp 确实把这一层摘掉 (=0)，其余闸门照旧" \
    --mode workspace --no-seccomp -- sh -c "grep '^Seccomp:' /proc/self/status | grep -q '^Seccomp:.*0'"
  expect_block "--no-seccomp 不放过文件系统边界（Landlock 还在）" \
    --mode workspace --no-seccomp -- sh -c "echo bad > $OUT/no_seccomp_escape.txt"
  # -U 是 user namespace；util-linux 的 -u 是 UTS——那个在无特权下本来就 EPERM，
  # 拿它当对照等于把内核自己的权限检查记成 seccomp 的功劳（这两个 SKIP 一度就是这么来的）。
  # 不带 -r：那个会写 /proc/self/uid_map，Landlock 就可能掺进来，拒的就说不清是谁的墙。
  if command -v unshare >/dev/null && unshare -U true >/dev/null 2>&1; then
    expect_block "seccomp: 无约束时 unshare -U 可用（基线成立），受约束时被拒" \
      --mode workspace -- unshare -U true
    expect_run "seccomp: --no-seccomp 把这一调用还原成无约束行为（只关它自己那一层）" \
      --mode workspace --no-seccomp -- unshare -U true
  else
    skip "seccomp 的被拒调用对照" "这台机器无约束时 unshare -U 也用不了（内核策略本来就拦着），拿别人的墙当自己的证据不算通过"
  fi
else
  skip "seccomp 全部" "这台内核没有 CONFIG_SECCOMP（probe 报 seccomp:false），这一层设计上就是跳过"
fi

hr "strict：网络闸门（ABI=$ABI_NUM, userns=${UTS}）"
NET_OK=false
curl -sS --max-time 5 -o /dev/null https://example.com 2>/dev/null && NET_OK=true
if [ "$ABI_NUM" -ge 4 ] || [ "$UTS" = true ]; then
  if [ "$NET_OK" = true ]; then
    expect_block "strict: 外连被拒（基线：本机本来出得去网）" --mode strict -- curl -sS --max-time 5 https://example.com
    expect_run   "strict+--net: 显式放行网络" --mode strict --net -- curl -sS --max-time 5 -o /dev/null https://example.com
  else
    skip "strict 外连拒/放" "本机没有出网基线，拦下一条无法与'本来就不通'区分"
  fi
  # 两条腿的边界本来就不一样，断言也不能共用一条：Landlock 的 TCP 规则绑的是进程，回环
  # 一起拒；netns 只是把外面的网络拿走，回环必须留着，否则本地数据库和 dev server 全废。
  if [ "$ABI_NUM" -ge 4 ]; then
    expect_block "strict(Landlock 这条腿): 回环 bind 也被拒——没有回环例外" \
      --mode strict -- python3 -c 'import socket; socket.socket().bind(("127.0.0.1", 0)); print("BOUND")' 2>/dev/null
    skip "netns 这条腿" "ABI≥4 时代码不走 netns（Landlock 已经拦得更紧）；要验 netns 得换 ABI 1..3 且允许 userns 的内核，如 Ubuntu 22.04 / Debian 12"
  elif [ "$UTS" = true ] && command -v python3 >/dev/null; then
    expect_run "strict(netns 这条腿): 新 netns 里 lo 已拉起（127.0.0.1 能 bind+connect）" \
      --mode strict -- bash -c 'python3 -m http.server 8137 --bind 127.0.0.1 >/dev/null 2>&1 & p=$!; sleep 1; exec 3<>/dev/tcp/127.0.0.1/8137; rc=$?; kill $p 2>/dev/null; exit $rc'
  else
    skip "lo 检查" "需要 ABI 1..3、可用 userns、以及 bash + python3"
  fi
else
  expect_refuse "strict(ABI=$ABI_NUM, 无userns): 两条腿都没有 → 必须拒绝且未执行" "$WS/RAN" --mode strict -- sh -c "touch $WS/RAN"
  skip "strict 正向矩阵" "需要 Landlock ABI>=4 或可用 userns（Ubuntu 24.04 默认收紧了 userns——它落在这里是预期，不是坏事）"
fi

hr "点名的闸门：选中要兑现、给不了要拒绝、拼错要报设置名"
# auto 由内核替你做决定；点名之后，行为就是配置写下的承诺，验收只验这一条：
# 要么按点名的那条腿成立，要么拒绝且一个字节都不执行。绝不允许"换成另一条腿跑成功"。
GATE="$WS/gate_typo_sentinel"
rm -f "$GATE"
GERR="$(sb --mode strict --net-gate namespac -- sh -c "touch $GATE" 2>&1)"; RC=$?
if [ "$RC" -ne 0 ] && [ ! -e "$GATE" ] && printf '%s' "$GERR" | grep -q "sandboxNetGate"; then
  pass "拼错的闸门名 → 拒绝、未执行、且点出配置项的名字"
else
  fail "拼错的闸门名没有被点名拒绝 (rc=$RC)：$(printf '%s' "$GERR" | head -1 | cut -c1-90)"
fi

if [ "$ABI_NUM" -ge 4 ]; then
  if [ "$NET_OK" = true ]; then
    expect_block "--net-gate landlock: 外连被拒" --mode strict --net-gate landlock -- curl -sS --max-time 5 https://example.com
  fi
  if command -v python3 >/dev/null; then
    # 点名 landlock 在 ABI≥4 上必须和 auto 拿到同一堵墙。上面的 curl 验的是"确实拦了"，
    # 这条验的是"点名生效"——两者都要，因为把 landlock 当成"未知值忽略掉"也能过 curl。
    expect_block "--net-gate landlock: 点名之后连回环 bind 也拒" \
      --mode strict --net-gate landlock -- python3 -c 'import socket; socket.socket().bind(("127.0.0.1", 0)); print("BOUND")'
    expect_run "--net-gate landlock 不是拒绝一切的挡箭牌（普通命令照常跑）" \
      --mode strict --net-gate landlock -- sh -c "echo hi"
  fi
else
  rm -f "$GATE"
  expect_refuse "--net-gate landlock（ABI=${ABI_NUM} 给不了）→ 拒绝且未执行" "$GATE" \
    --mode strict --net-gate landlock -- sh -c "touch $GATE"
  if [ "$ABI_NUM" -ge 1 ]; then
    GERR2="$(sb --mode strict --net-gate landlock -- true 2>&1)"
    if printf '%s' "$GERR2" | grep -q '6.7'; then
      pass "拒绝的措辞点出了缺的东西（内核 6.7+ 的 TCP 规则）"
    else
      fail "拒绝只报了个退出码，没说缺什么：$(printf '%s' "$GERR2" | head -1 | cut -c1-90)"
    fi
  fi
fi

# namespace 那条腿：任何允许 userns 的内核都能点名走它——这正是它存在的意义（留出回环）。
# 但"允许建 userns"与"建起来之后还给了拉起 lo 的权利"在 Ubuntu 24.04 上是两回事
# （AppArmor 的 unprivileged_userns profile）。所以先用一条无害命令探这台机器走哪边，
# 再验对应那一边；两种错误结局（拒绝却执行了 / 静默换腿）都是 FAIL。
if [ "$UTS" = true ] && command -v python3 >/dev/null; then
  GATE2="$WS/gate_ns_sentinel"
  rm -f "$GATE2"
  GERR3="$(sb --mode strict --net-gate namespace -- sh -c "touch $GATE2" 2>&1)"; RC=$?
  if [ "$RC" -ne 0 ]; then
    if [ -e "$GATE2" ]; then
      fail "--net-gate namespace: 拒绝了却把命令跑了（静默放行）"
    else
      skip "--net-gate namespace 的正向断言" "这台内核的策略不让 namespace 里的进程拉起 lo：$(printf '%s' "$GERR3" | tail -1 | cut -c1-100)；拒绝且未执行本身是对的"
    fi
  else
    pass "--net-gate namespace: 父进程 clone 出的 namespace 在 ABI=${ABI_NUM} 上被显式走到"
    expect_run "--net-gate namespace: 回环 bind+listen 照常（点它就是为了这个）" \
      --mode strict --net-gate namespace -- bash -c 'python3 -m http.server 8138 --bind 127.0.0.1 >/dev/null 2>&1 & p=$!; sleep 1; exec 3<>/dev/tcp/127.0.0.1/8138; rc=$?; kill $p 2>/dev/null; exit $rc'
    if [ "$NET_OK" = true ]; then
      expect_block "--net-gate namespace: 外面的网仍然断（放行回环不等于放行网络）" \
        --mode strict --net-gate namespace -- curl -sS --max-time 5 https://example.com
    fi
    # 点名 namespace 之后 Landlock 必须*不*再管 TCP（netHandled=0），但**文件**边界
    # 不能跟着一起被关掉——回环那条断言证明墙开了该开的口，这条证明没开不该开的。
    expect_block "--net-gate namespace 不拆文件墙（工作区外写入照旧被拒）" \
      --mode strict --net-gate namespace -- sh -c "echo bad > $OUT/escape.txt"
  fi
else
  skip "--net-gate namespace" "需要可用 userns 与 python3（22.04 / Debian 12 那档机器负责把这段跑绿）"
fi

hr "结论"
printf 'PASS=%d FAIL=%d SKIP=%d (内核 %s, Landlock ABI=%s, userns=%s)\n' "$PASS" "$FAIL" "$SKIP" "$(uname -r)" "$ABI_NUM" "$UTS"
if [ "$FAIL" -gt 0 ]; then printf '失败项:%b\n' "$FAILED_NAMES"; exit 1; fi
[ "$SKIP" -gt 0 ] && printf '\n注意：有 %d 项被跳过。换一台内核更高/能力更全的机器再跑一次，才算 README 那三条实现全部落地。\n' "$SKIP"
exit 0
