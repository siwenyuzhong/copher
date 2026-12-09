#!/bin/bash
# 清理 @watch-task 递归失控留下的子会话。
#
# 背景：fresh line 深度归零让 @watch-task 自我派生无限递归，每层都把整份技能
# 正文复制进提示词。一天产生 1000+ 子会话、4.4 GB 重复正文。
#
# 安全边界：
#   - 只删 parent_id 非空的子会话（root 是你自己的对话历史，不动）
#   - 只删携带后台执行线提示词的（普通委派的子会话不在此列）
#   - 先备份整个库文件，失败可整库恢复
set -euo pipefail

DB="$HOME/Library/Application Support/copher/copher.db"
STAMP=$(date +%Y%m%d-%H%M%S)
BACKUP="$HOME/Library/Application Support/copher/copher.db.bak-$STAMP"

if [ ! -f "$DB" ]; then
  echo "找不到数据库：$DB" >&2
  exit 1
fi

echo "=== 清理前 ==="
ls -lh "$DB" | awk '{print "库文件: "$5}'
sqlite3 "$DB" "SELECT COUNT(*) || ' 条会话' FROM sessions;" 2>/dev/null

echo
echo "=== 备份到 $BACKUP ==="
# 用 VACUUM INTO 而非 cp：库正在被 copher 进程使用，直接 cp 可能拿到写了一半的页。
if ! sqlite3 "$DB" "VACUUM INTO '$BACKUP';" 2>/dev/null; then
  echo "VACUUM INTO 失败，改用 cp" >&2
  cp "$DB" "$BACKUP"
fi
ls -lh "$BACKUP" | awk '{print "备份大小: "$5}'

# 目标集合：子会话 + 携带后台执行线提示词
TARGETS=$(sqlite3 "$DB" "
SELECT DISTINCT s.id FROM sessions s
JOIN messages m ON m.session_id = s.id
WHERE s.parent_id != ''
  AND m.data LIKE '%本会话是技能 watch-task 的后台执行线%';" 2>/dev/null)
COUNT=$(echo "$TARGETS" | grep -c . || true)

echo
echo "=== 待删除子会话：$COUNT 条 ==="
if [ "$COUNT" -eq 0 ]; then
  echo "没有要删的，退出。"
  exit 0
fi

echo "$TARGETS" > /tmp/copher-reap-targets.txt
echo "清单已写入 /tmp/copher-reap-targets.txt"

echo
echo "=== 执行删除 ==="
sqlite3 "$DB" <<'SQL'
BEGIN;
CREATE TEMP TABLE reap(id TEXT PRIMARY KEY);
INSERT INTO reap(id)
  SELECT DISTINCT s.id FROM sessions s
  JOIN messages m ON m.session_id = s.id
  WHERE s.parent_id != ''
    AND m.data LIKE '%本会话是技能 watch-task 的后台执行线%';
DELETE FROM events        WHERE session_id IN (SELECT id FROM reap);
DELETE FROM messages      WHERE session_id IN (SELECT id FROM reap);
DELETE FROM undo_files    WHERE session_id IN (SELECT id FROM reap);
DELETE FROM undo_meta     WHERE session_id IN (SELECT id FROM reap);
DELETE FROM session_views WHERE session_id IN (SELECT id FROM reap);
DELETE FROM session_owners WHERE session_id IN (SELECT id FROM reap);
DELETE FROM sessions      WHERE id IN (SELECT id FROM reap);
COMMIT;
SQL

echo
echo "=== 回收磁盘空间（VACUUM）==="
sqlite3 "$DB" "VACUUM;" 2>/dev/null || echo "VACUUM 跳过（可能有其他连接）"

echo
echo "=== 清理后 ==="
ls -lh "$DB" | awk '{print "库文件: "$5}'
sqlite3 "$DB" "SELECT COUNT(*) || ' 条会话' FROM sessions;" 2>/dev/null
sqlite3 "$DB" "SELECT COUNT(*) || ' 条残留僵尸' FROM sessions WHERE status='running' AND parent_id!='';" 2>/dev/null
echo
echo "备份保留在：$BACKUP"
