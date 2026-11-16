#!/usr/bin/env bash
# 多租户 live e2e：起一个真实 `copher serve`（带两把 scoped key、一把 readOnly、配额），
# 用 curl 逐项验证 README「多租户、审计与配额」一节的全部承诺。
#
#   COPHER_BIN=./bin/copher bash scripts/tenant_e2e.sh
#
# 与 internal/httpapi 的进程内测试的差别：这里测的是装配后的真进程——
# 配置文件真的被读到、路由中间件真的挂上了、限流桶真的在转。
set -u
BIN="${COPHER_BIN:-./bin/copher}"
PORT="${COPHER_E2E_PORT:-14199}"
OWNER="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
KEY_A="tok-tenant-a-$$"; KEY_B="tok-tenant-b-$$"; KEY_RO="tok-readonly-$$"
PASS=0; FAIL=0; FAILED_NAMES=""
pass(){ PASS=$((PASS+1)); printf '  \033[32mPASS\033[0m %s\n' "$1"; }
fail(){ FAIL=$((FAIL+1)); FAILED_NAMES="${FAILED_NAMES}\n  - $1"; printf '  \033[31mFAIL\033[0m %s\n' "$1 (%s) got=%s\n" "$1" "$2" "$3"; }
hr(){ printf '\n\033[1m== %s\033[0m\n' "$*"; }

command -v jq >/dev/null || { echo "需要 jq（apt-get install -y jq / brew install jq）"; exit 2; }
[ -x "$BIN" ] || { echo "找不到 $BIN —— 先 go build -o bin/copher ./cmd/copher"; exit 2; }

WORK="$(mktemp -d /tmp/copher-tenant-e2e.XXXX)"
cleanup(){ [ -n "${SRV:-}" ] && kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; rm -rf "$WORK"; }
trap cleanup EXIT

# ---------- 项目级配置：租户线就从这里来 ----------
cat > "$WORK/copher.jsonc" <<EOF
{
  "model": "fake/echo",
  "server": {
    "ratePerMinute": 250,
    "keys": [
      { "token": "$KEY_A", "project": "proj-a", "label": "A 团队" },
      { "token": "$KEY_B", "project": "proj-b", "label": "B 团队" },
      { "token": "$KEY_RO", "project": "proj-c", "label": "只读", "readOnly": true }
    ]
  }
}
EOF

COPHER_KEYCHAIN=off "$BIN" serve -dir "$WORK" -db "$WORK/copher.db" \
  -addr "127.0.0.1:$PORT" -token "$OWNER" -log-level error &
SRV=$!

hr "等进程起来"
CODE=000
for _ in $(seq 1 50); do
  CODE="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/healthz" 2>/dev/null || echo 000)"
  [ "$CODE" = 200 ] && break
  kill -0 $SRV 2>/dev/null || { echo "serve 进程退出了"; wait $SRV; exit 2; }
  sleep 0.2
done
[ "$CODE" = 200 ] || { echo "healthz 超时"; exit 2; }
BASE="http://127.0.0.1:$PORT"

# req METHOD PATH TOKEN [BODY] → 设置 CODE / BODY（-D 抓头）
HDR="$WORK/hdr.txt"
req(){ local m="$1" p="$2" tok="$3" body="${4:-}"
  local args=(-s -D "$HDR" -o "$WORK/body.json" -X "$m" -w '%{http_code}')
  [ -n "$tok" ] && args+=(-H "Authorization: Bearer $tok")
  [ -n "$body" ] && args+=(-H 'Content-Type: application/json' -d "$body")
  CODE="$(curl "${args[@]}" "$BASE$p")"
  BODY="$(cat "$WORK/body.json" 2>/dev/null || true)"
}
expect(){ local name="$1" want="$2"; if [ "$CODE" = "$want" ]; then pass "$name"; else fail "$name" "want $want" "$CODE"; fi; }
expect_body_absent(){ local name="$1" needle="$2"
  if echo "$BODY" | jq -e '.. | strings | select(. == "'"$needle"'")' >/dev/null 2>&1; then
    fail "$name" "响应里出现了 $needle" "leak"
  else pass "$name"; fi; }

hr "公开面与认证"
req GET /healthz ""        ; expect "healthz 无 token 也 200" 200
req GET / ""               ; expect "UI 壳子无 token 也 200" 200
req GET /api/config ""     ; expect "/api/config 无 token 401" 401
req GET /api/config nope   ; expect "错 token 401" 401
req GET /metrics ""        ; expect "/metrics 无 token 401" 401

hr "scoped key 建会话落进自己的 project"
req POST /api/sessions "$KEY_A" '{"title":"e2e-a"}'
if [ "$CODE" = 200 ] || [ "$CODE" = 201 ]; then pass "A 建会话 (http $CODE)"; else fail "A 建会话" "200/201" "$CODE"; fi
SID_A="$(echo "$BODY" | jq -r '.id // empty')"; PROJ_A="$(echo "$BODY" | jq -r '.projectID // empty')"
req POST /api/sessions "$KEY_B" '{"title":"e2e-b"}'
SID_B="$(echo "$BODY" | jq -r '.id // empty')"
if [ -z "$SID_A" ] || [ -z "$SID_B" ]; then
  echo "  拿不到会话 id，后面的边界测试没法做"; exit 2
fi
if [ "$PROJ_A" = "proj-a" ]; then pass "A 的会话落在 proj-a（项目配置真的被读到）"
else fail "会话 project" "proj-a" "${PROJ_A}（keys 没生效？检查 serve 是否读项目级 copher.jsonc）"; fi

hr "跨租户按 id 访问一律 404（不是 403，也不许 200）"
req GET    "/api/sessions/$SID_A" "$KEY_B"              ; expect "B 读 A 的会话 404" 404
req GET    "/api/sessions/$SID_A/messages" "$KEY_B"     ; expect "B 读 A 的消息 404" 404
req GET    "/api/sessions/$SID_A/events?after=0" "$KEY_B"; expect "B 读 A 的事件分页 404" 404
req GET    "/api/sessions/$SID_A/event?token=$KEY_B" "$KEY_B"; expect "B 订 A 的 SSE 404" 404
req GET    "/api/sessions/$SID_A/permissions" "$KEY_B"  ; expect "B 看 A 的待审批 404" 404
req GET    "/api/sessions/$SID_A/inbox" "$KEY_B"        ; expect "B 看 A 的收件箱 404" 404
req PATCH  "/api/sessions/$SID_A" "$KEY_B" '{"title":"hijack"}'; expect "B 改 A 的会话 404" 404
req POST   "/api/sessions/$SID_A/fork" "$KEY_B" '{"title":"stolen-fork"}'; expect "B 分叉 A 的会话 404" 404
req POST   "/api/sessions/$SID_A/move" "$KEY_B" "{\"location\":\"$WORK\"}"; expect "B 移动 A 的会话 404" 404
req DELETE "/api/sessions/$SID_A" "$KEY_B"              ; expect "B 删 A 的会话 404" 404
req GET    "/api/sessions/$SID_A" "$OWNER"              ; expect "owner 按 id 读任何租户 200" 200

hr "列表边界：默认只看自己，* 只属于 owner"
req GET "/api/sessions" "$KEY_B" ; expect "B 列表 200" 200
expect_body_absent "B 的列表里没有 A 的会话" "$SID_A"
req GET "/api/sessions?projectID=*" "$KEY_B" ; expect "scoped key 要 * 得到 403 而不是被改写" 403
req GET "/api/sessions?projectID=*" "$OWNER" ; expect "owner 要 * 200" 200
if echo "$BODY" | jq -e --arg a "$SID_A" --arg b "$SID_B" '[.sessions[]?.id] | index($a) != null and index($b) != null' >/dev/null 2>&1; then
  pass "owner 的 * 列表同时看到两个租户"
else fail "owner 全量列表" "两个 id 都在" "$(echo "$BODY" | head -c 200)"; fi

hr "readOnly key"
req GET  "/api/agents"      "$KEY_RO" ; expect "readOnly GET 放行" 200
req POST "/api/sessions"    "$KEY_RO" '{"title":"nope"}'; expect "readOnly POST 403" 403

hr "配额：ratePerMinute=250（burst 是一分钟的量），每 project 一桶"
GOT429=0; RETRY_HDR=""
for _ in $(seq 1 320); do
  req GET /api/agents "$KEY_B"
  if [ "$CODE" = 429 ]; then
    GOT429=$((GOT429+1))
    RETRY_HDR="$(grep -i '^retry-after:' "$HDR" | tr -d '\r' | awk '{print $2}')"
    break
  fi
done
[ "$GOT429" -gt 0 ] && pass "打爆预算拿到 429" || fail "限流" "至少一次 429" "320 次全 $CODE"
[ -n "$RETRY_HDR" ] && pass "429 带 Retry-After: $RETRY_HDR" || fail "Retry-After 头" "非空" "缺失"
req GET /api/agents "$KEY_A"; expect "A 桶不受 B 打爆的影响" 200

hr "审计"
req GET "/api/audit" "$OWNER" ; expect "owner 读本租户审计 200" 200
req GET "/api/audit?projectID=*" "$KEY_A"; expect "scoped key 要全量审计 403" 403

hr "分叉继承父会话的 project（README 承诺，需要真回合才能全验——见 verification-plan）"

hr "结论"
printf 'PASS=%d FAIL=%d\n' "$PASS" "$FAIL"
if [ "$FAIL" -gt 0 ]; then printf '失败项:%b\n' "$FAILED_NAMES"; exit 1; fi
exit 0
