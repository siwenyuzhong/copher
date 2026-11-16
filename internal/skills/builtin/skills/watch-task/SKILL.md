---
description: "Use when asked how a running task, subagent, or scheduled job is going: read its live state, name what it is blocked on, and report as one markdown table."
metadata:
  tools: "shell, read"
  run: "background"
---

# Watch a task

Delegated work is invisible by construction. `subagent`, `parallel`, `workflow` and a scheduled job
each run in a session of their own, while the session that delegated holds its own turn until the
child comes back. So a card still reading `待执行` and a spinner at `执行工具中 · 11m35s` cover two
situations that look identical from here:

- the child is working, and will answer;
- the child is parked on a question nobody is looking at, and will stay there until answered.

Telling those apart is the whole job. Read the state, do not guess it, and stop at the first route
that answers.

## 0. 静默执行（本技能在后台子会话里跑）

`@watch-task` 派生的是这条独立的执行线：它有自己的转录，父对话既不进它的过程、也不收它的垃圾
——只有 §3 那份报告以通知形式回去。因此：

- 命令原文、`curl`/`sqlite3` 的原始输出、路线切换的调试过程，都留在本会话转录，**不要抄进报告**；
- 按 §1 → §2 顺序静默尝试，第一条能回答的路线就停；读不到就按 §3 的规则直说，不要展开失败叙事；
- 全程只读：不碰 §1 列出的任何写路由（它们出现在这里，是为了让报告能给出人自己可执行的下一步）、
  不 interrupt、不替人批准。

## 1. The API, when a server is answering

`copher serve` and `copher daemon --serve` answer HTTP on `server.addr` — `127.0.0.1:4096` unless the
config says otherwise (`copher.jsonc` or `.copher/config.jsonc` beside the project,
`~/.config/copher/copher.jsonc` for the user). Probe once; a refused connection is itself the answer,
and route 2 follows:

    curl -s http://127.0.0.1:4096/healthz

If `server.token` is set, add `-H "Authorization: Bearer <token>"` to every call below. Only these
two commands open a socket at all — a plain `copher` in a terminal listens on nothing, which is what
route 2 is for.

| Call | What it settles |
|---|---|
| `GET /api/pending` | `{"waiting":[{sessionID,title,permissions,forms,watching,asking}]}` — every session parked on a person, with the first open question quoted in `asking`. `watching:false` means nobody is even looking at it. |
| `GET /api/sessions?limit=50` | `{"sessions":[…],"next":…}` — `id`, `title`, `agent`, `parentID`, `status` (`running`/`waiting`/`idle`/`error`), `updatedAt`. A delegated child carries its `parentID`, and a child's title is `subagent: <agent>`. |
| `GET /api/sessions/{id}/tasks` | `{"tasks":[…]}`: the plan, `subject` and `status` per row. done/total is the progress number a person is really asking for. |
| `GET /api/sessions/{id}/permissions` | the parked approvals verbatim: `id`, `action`, `resources`, `title`, `createdAt`. |
| `GET /api/sessions/{id}/forms` | the parked question forms: `id`, `questions`, `createdAt`. |
| `GET /api/sessions/{id}/events?limit=20` | `{"events":[{seq,type,time,data}],"lastSeq":N}` — the durable record: `turn.started`, `message.updated`, `permission.requested`, `task.updated`, `steer.forced`. |
| `GET /api/config` | the live limits, `limits.steerForceAfter` among them: how long an 插话 sits unread before the turn is made to read it. |

Answering for somebody is not watching. An approval is their decision, so report the session and
request ids and let them answer — `/sessions <id>` opens the child in the TUI, the sidebar does it in
a browser. The routes that write are there for the person:

    POST /api/sessions/{child}/permissions/{requestID}   {"decision":"approve"|"always"|"reject"}
    POST /api/sessions/{child}/forms/{formID}            {"answers":{"<questionID>":…}}
    POST /api/sessions/{id}/interrupt                    # end the turn
    POST /api/sessions/{id}/tools/{callID}/interrupt     # end one call, keep the turn

Interrupt nothing the person did not ask you to interrupt.

## 2. The database, when there is no server

A plain `copher` in a terminal is one process with nothing listening, so route 1 cannot answer at
all. The same state is on disk, and a WAL database is readable while the turn writes it.

    # Where the database is: COPHER_DB (or a server's --db) wins over everything, then
    # $XDG_DATA_HOME/copher, then the OS config dir — on macOS
    # ~/Library/Application Support/copher — then ~/.copher. When it is not obvious,
    # take the file that was written to most recently:
    DB="${COPHER_DB:-$(ls -t "$HOME/.copher/copher.db" \
      "$HOME/Library/Application Support/copher/copher.db" \
      "${XDG_DATA_HOME:-$HOME/.local/share}/copher/copher.db" 2>/dev/null | head -1)}"
    sqlite3 -readonly "$DB" \
      "select id, json_extract(data,'$.title') as title, json_extract(data,'$.agent') as agent,
              parent_id, status, datetime(updated_at/1000000000,'unixepoch','localtime') as at
       from sessions order by updated_at desc limit 15;"

- The children of this session: add `where parent_id='<this id>'`. When the parent id is not
  discoverable, take the recent rows with `parent_id<>''` and name the ids in the report so the
  person can confirm which one is theirs.
- What a child has been doing:
  `select seq,type,datetime(created_at/1000000000,'unixepoch','localtime') as at,
          substr(json_extract(data,'$.data'),1,120) from events where session_id='<child>'
          and type<>'session.updated' order by seq desc limit 20;`
  The envelope's inner `data` is the payload — the column starts with `seq`/`type`/`time` noise.
  `message.updated` density is the progress signal; `turn.finished` carries `durationMs`, and a
  `permission.requested` row names the `id`, `action` and `resources` it is parked on.
- Its plan: `select subject,status from tasks where session_id='<child>' order by position;`
- Scheduled and fanned-out work: `select id, cron, enabled,
  datetime(next_run/1000000000,'unixepoch','localtime') as next from jobs;` and `select id, name,
  status, started_at from workflow_runs order by started_at desc limit 5;`

Two readings that are easy to get wrong. Timestamps are **Unix nanoseconds**: divide by 1e9, or every
row lands in year 25935 and "已耗时" becomes nonsense. And streaming is not persisted —
`message.part.delta`, `tool.delta` and `subagent.delta` are live-only, so an `events` tail with no new
row for two minutes does not mean the model stopped talking; it means the step is inside one long
answer or one long call. Check `status` and whether a `message.updated` landed.

Always `-readonly`. Another process is writing that file, and a read that takes a lock is how
watching becomes the thing that broke the task.

## 3. Report one table, nothing else

Same shape whichever route read it, ids spelled out so the next action needs no guessing. The
report is a markdown table — the TUI and the browser both render it — and it is the *only* thing
you output: no preamble, no summary afterwards, no route narration inside it.

```
**任务健康报告**

| 项 | 结论 |
|---|---|
| 谁在跑 | **plan 子智能体** · 会话 `<id>`（设计体检清单）· 已跑 `11m35s` |
| 进度 | 计划 **3/7** · 最近动作 `grep ✓ → read ✓ → shell（执行中 2m40s）` |
| 卡在哪 | **在等你批准 `git push`**（请求 `<id>`），且无人查看该会话 |
| 下一步 | `/sessions <id>` 打开回答；不要这一轮就 `/interrupt` |
```

- 多个对象各占一列格：同一行格里用 `<br>` 分行，或按对象复制一列——行名保持四个不变。
- 一切正常时 `卡在哪` 写 **无阻塞**，并在新问题出现前引用最新的 durable 事件；不要把健康说成有事。
- 两条路线都读不到时，报告只剩一行：`读不到状态` 加最后一句失败原因——这是一份报告，猜测不是。

## 4. What watching cannot do

- It cannot keep a child's turn going, feed it, or hurry it. That turn ends when it ends, or when the
  person interrupts it.
- It cannot see a child's live tokens from outside. Anything not in `events`, `/messages` or `/tasks`
  did not happen: never paraphrase a progress bar that was not measured.
- A second 插话 does not reach a child that is mid-stream. `limits.steerForceAfter` is what ends the
  step so it is read, and a forced adoption leaves a `steer.forced` event with the `waitedMS` — read
  it before saying an interjection was ignored.
- The child's own session is where the answer goes: `/sessions <id>` in this TUI, `alt+n` for a new
  tab, the sidebar in a browser. This session can look, and can say what it saw.
