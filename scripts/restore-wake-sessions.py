#!/usr/bin/env python3
"""恢复唤醒模式会话历史。

背景：唤醒任务的结果保存在 ~/Library/Application Support/copher/ambient/state.json，
会话正文保存在 copher.db。数据库经历过替换后，旧唤醒任务的会话行不见了，于是
任务中心「全部」能看到几十条历史，桌面主窗口的会话列表却只剩一两条。

本脚本做两件事（都只补「当前库里没有」的会话，绝不覆盖现有数据）：
  1. 从 copher.db.backup-20261128 整行拷回仍然完整的唤醒会话（session/message/event）；
  2. 对备份里也没有的会话，按 state.json 的 input/result 重建一问一答的最小会话，
     让对话历史至少能看到原来的问题和答案（工具过程已不可恢复）。

安全约束：
  - 必须先退出 Copher 桌面应用（sidecar 停掉），否则 WAL 正在写，恢复会冲突；
  - 运行前把当前 copher.db 复制成 .before-wake-restore-<时间戳>；
  - 所有写入在一个事务里，出错全部回滚；
  - 可重复运行：已恢复过的会话会被跳过。

用法：
    python3 scripts/restore-wake-sessions.py            # 预演，只打印将要做什么
    python3 scripts/restore-wake-sessions.py --apply    # 真正写入
"""

import argparse
import json
import os
import sqlite3
import sys
import time
from datetime import datetime, timezone

HOME = os.path.expanduser("~")
APP = os.path.join(HOME, "Library", "Application Support", "copher")
DB = os.path.join(APP, "copher.db")
BACKUP = os.path.join(APP, "copher.db.backup-20261128")
STATE = os.path.join(APP, "ambient", "state.json")
MARKER_PREFIX = "copher-restore-wake-"


def fail(msg):
    print("ERROR: " + msg, file=sys.stderr)
    sys.exit(1)


def sidecar_running(db_path=DB):
    """判断是否有进程正拿着这个库，避免动活跃库。

    只看进程名不够：桌面版把 serve 的进程名叫 freetokens，别名的进程名不可枚举，
    所以再用 lsof 看谁以可写方式打开了库文件（含 -wal/-shm）。
    """
    import subprocess
    try:
        out = subprocess.check_output(["ps", "-axo", "command="], text=True)
    except Exception:
        # 不确定时宁可不写：警告调用方自己确认
        return True
    for line in out.splitlines():
        name = line.strip()
        if "copher-desktop" in name or "Copher.app/" in name:
            return True
        if name.endswith("copher serve") or "/copher serve" in name:
            return True
        if name.endswith(" serve") and "freetokens" in name:
            return True
    try:
        files = [db_path, db_path + "-wal", db_path + "-shm"]
        got = subprocess.run(
            ["lsof", "-w", "-F", "p"] + files,
            capture_output=True, text=True, timeout=10,
        ).stdout
    except Exception:
        return True
    return bool(got.strip())


def parse_ts(iso):
    if not iso:
        return time.time()
    try:
        return datetime.fromisoformat(iso.replace("Z", "+00:00")).timestamp()
    except Exception:
        return time.time()


def b36(n):
    alpha = "0123456789abcdefghijklmnopqrstuvwxyz"
    s = ""
    n = int(n)
    while n > 0:
        s = alpha[n % 36] + s
        n //= 36
    return s or "0"


def new_id(prefix, when_ts):
    import secrets
    return "%s_%s%s" % (prefix, b36(int(when_ts * 1000)), secrets.token_hex(6))


def iso(ts):
    return datetime.fromtimestamp(ts, timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def load_state():
    with open(STATE, "r", encoding="utf-8") as f:
        data = json.load(f)
    tasks = [t for t in data.get("tasks", []) if t.get("mode") == "wake"]
    return tasks


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--apply", action="store_true", help="真正写入（默认只预演）")
    ap.add_argument("--db", default=DB, help="目标数据库路径（默认当前库；测试时可指向副本）")
    args = ap.parse_args()
    target_db = args.db

    for p in (target_db, BACKUP, STATE):
        if not os.path.exists(p):
            fail("找不到 " + p)

    if args.apply and target_db == DB and sidecar_running(DB):
        fail("Copher 仍在运行。请先完全退出桌面应用（含菜单栏图标），再重跑。")

    tasks = load_state()
    if not tasks:
        fail("state.json 里没有唤醒任务")

    # 只读打开备份库。不能用 immutable=1：那会让 SQLite 忽略可能存在的 WAL，
    # 读到未 checkpoint 的旧页。mode=ro 会按正常规则合并 WAL。
    bak = sqlite3.connect("file:%s?mode=ro" % BACKUP, uri=True)
    bak.row_factory = sqlite3.Row

    # 从备份里的唤醒会话 data 里取 projectID（sessions 表没有 location 列），
    # 让恢复出来的会话和备份里那批完整会话归到同一组。
    wake_project = None
    for (data,) in bak.execute("SELECT data FROM sessions"):
        try:
            meta = json.loads(bytes(data).decode("utf-8"))
        except Exception:
            continue
        if "ambient" in (meta.get("location") or ""):
            wake_project = meta.get("projectID")
            break
    if not wake_project:
        fail("备份库里找不到唤醒会话，无法确定 projectID")

    cur = sqlite3.connect(target_db)
    cur.execute("PRAGMA foreign_keys=OFF")
    existing = {r[0] for r in cur.execute("SELECT id FROM sessions")}

    # 分组：备份里能整行恢复的 / 需要按结果重建的 / 已经存在的 / 无结果的
    recoverable, rebuild, present, no_result = [], [], [], []
    for t in tasks:
        sid = t.get("sessionID")
        if not sid:
            continue
        if sid in existing:
            present.append(sid)
            continue
        row = bak.execute("SELECT 1 FROM sessions WHERE id=?", (sid,)).fetchone()
        if row:
            recoverable.append((sid, t))
        elif (t.get("result") or "").strip():
            rebuild.append((sid, t))
        else:
            no_result.append((sid, t))

    print("唤醒任务 %d 个：已存在 %d，备份可恢复 %d，按结果重建 %d，无结果跳过 %d"
          % (len(tasks), len(present), len(recoverable), len(rebuild), len(no_result)))
    print("备份恢复：" + ", ".join(s for s, _ in recoverable[:6]) + (" ..." if len(recoverable) > 6 else ""))
    print("结果重建：" + ", ".join(s for s, _ in rebuild[:6]) + (" ..." if len(rebuild) > 6 else ""))

    if not args.apply:
        print("\n[预演] 未做任何修改。加 --apply 真正写入。")
        cur.close()
        bak.close()
        return

    # 备份当前库（与 WAL 一起拷，保证能单独打开）
    stamp = datetime.now().strftime("%Y%m%d-%H%M%S")
    snap = target_db + ".before-wake-restore-" + stamp
    for suffix in ("", "-wal", "-shm"):
        src = target_db + suffix
        if os.path.exists(src):
            with open(src, "rb") as a, open(snap + suffix, "wb") as b:
                while True:
                    chunk = a.read(1 << 20)
                    if not chunk:
                        break
                    b.write(chunk)
    # 校验快照可读，别把不可用的备份当成安全网
    try:
        check = sqlite3.connect("file:%s?mode=ro" % snap, uri=True)
        check.execute("PRAGMA integrity_check").fetchone()
        check.close()
    except Exception as e:
        fail("备份快照校验失败，停止恢复: %r" % e)
    print("当前库已备份并校验可读: " + snap)

    # 关掉 OR IGNORE 会掩盖冲突的写法前，先按会话确认没有 ID/seq 残留：
    # 恢复的会话此前判定为「当前库不存在」，正常不会有它的消息/事件；
    # 若真有孤儿行， abandon 而不是静默忽略，免得留下一半数据。
    cur.execute("BEGIN IMMEDIATE")
    try:
        def assert_no_orphans(sid):
            # 会话不在库里，正常不该有它的消息/事件。若真有孤儿行，说明库状态
            # 和预判不符，宁可整批回滚也不要留下一半数据。
            for table in ("messages", "events"):
                n = cur.execute("SELECT count(*) FROM %s WHERE session_id=?" % table, (sid,)).fetchone()[0]
                if n:
                    raise RuntimeError("会话 %s 不存在但 %s 里有 %d 行孤儿数据" % (sid, table, n))

        # 1) 从备份整行恢复
        for sid, _ in recoverable:
            assert_no_orphans(sid)
            for table in ("sessions", "messages", "events"):
                cols = {
                    "sessions": "id,project_id,parent_id,status,updated_at,data",
                    "messages": "id,session_id,seq,data",
                    "events": "session_id,seq,type,created_at,data",
                }[table]
                rows = bak.execute("SELECT %s FROM %s WHERE %s=?" % (
                    cols, table, "id" if table == "sessions" else "session_id"), (sid,)).fetchall()
                placeholders = ",".join("?" for _ in cols.split(","))
                cur.executemany("INSERT INTO %s(%s) VALUES(%s)" % (table, cols, placeholders),
                                [tuple(r) for r in rows])

        # 2) 按 state.json 结果重建最小会话：一条 user + 一条 assistant
        for sid, task in rebuild:
            assert_no_orphans(sid)
            created = parse_ts(task.get("createdAt"))
            updated = parse_ts(task.get("updatedAt") or task.get("createdAt"))
            created_iso = iso(created)
            updated_iso = iso(updated)
            loc = os.path.join(APP, "ambient", "唤醒模式")
            project = wake_project  # 与备份里那批完整唤醒会话同一 projectID
            title = "[wake] " + (task.get("input") or sid)[:40]
            meta = {
                "id": sid, "projectID": project, "location": loc, "title": title,
                "agent": "build", "model": "copher/hy4flash-free", "mode": "bypassPermissions",
                "status": "idle", "revision": 2,
                "createdAt": created_iso, "updatedAt": updated_iso,
            }
            meta_bytes = json.dumps(meta, ensure_ascii=False).encode("utf-8")
            cur.execute("INSERT INTO sessions(id,project_id,parent_id,status,updated_at,data) VALUES(?,?,?,?,?,?)",
                        (sid, project, "", "idle", int(updated * 1e9), meta_bytes))

            uid = new_id("msg", created)
            aid = new_id("msg", updated)
            user_msg = {
                "id": uid, "sessionID": sid, "role": "user",
                "parts": [{"id": new_id("prt", created), "type": "text", "text": task.get("input") or "", "state": "done"}],
                "createdAt": created_iso, "completedAt": "0001-01-01T00:00:00Z",
            }
            asst_msg = {
                "id": aid, "sessionID": sid, "role": "assistant", "agent": "build",
                "model": "copher/hy4flash-free",
                "parts": [{"id": new_id("prt", updated), "type": "text", "text": task.get("result") or "", "state": "done"}],
                "createdAt": created_iso, "completedAt": updated_iso,
            }
            cur.execute("INSERT INTO messages(id,session_id,seq,data) VALUES(?,?,?,?)",
                        (uid, sid, 3, json.dumps(user_msg, ensure_ascii=False).encode("utf-8")))
            cur.execute("INSERT INTO messages(id,session_id,seq,data) VALUES(?,?,?,?)",
                        (aid, sid, 5, json.dumps(asst_msg, ensure_ascii=False).encode("utf-8")))

            # 重建最小事件流，让 SSE/游标也能对上。seq 与 message 表的序号对齐，
            # 与 copher 自己写事件时的约定一致（message.updated 的 seq == 消息 seq）。
            ev_created = {"seq": 1, "type": "session.created", "time": created_iso, "data": meta}
            ev_updated = {"seq": 2, "type": "session.updated", "time": created_iso, "data": meta}
            ev_user = {"seq": 3, "type": "message.updated", "time": created_iso, "data": user_msg}
            ev_asst = {"seq": 5, "type": "message.updated", "time": updated_iso, "data": asst_msg}
            for ev in (ev_created, ev_updated, ev_user, ev_asst):
                cur.execute("INSERT INTO events(session_id,seq,type,created_at,data) VALUES(?,?,?,?,?)",
                            (sid, ev["seq"], ev["type"], int(parse_ts(ev["time"]) * 1e9),
                             json.dumps(ev, ensure_ascii=False).encode("utf-8")))

        cur.commit()
    except Exception as e:
        cur.rollback()
        fail("恢复失败，已回滚: %r" % e)

    # 校验
    restored = [sid for sid in [s for s, _ in recoverable] + [s for s, _ in rebuild]
                if cur.execute("SELECT 1 FROM sessions WHERE id=?", (sid,)).fetchone()]
    print("恢复完成：%d 个会话已在库中（%d 完整 + %d 答案重建）"
          % (len(restored), len(recoverable), len(rebuild)))
    print("请重新启动 Copher；如显示仍不刷新，退出重开即可。")
    cur.close()
    bak.close()


if __name__ == "__main__":
    main()
