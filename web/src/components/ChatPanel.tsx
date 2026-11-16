"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowDown, CheckCircle2, ChevronDown, Circle, Loader, ListTodo, MessageSquarePlus, MessagesSquare, SkipForward } from "lucide-react";
import { TurnBlock, UserRow } from "./MessageItem";
import { PermissionStack } from "./Approvals";
import { Composer } from "./Composer";
import { UsageBar } from "./UsageBar";
import { cn } from "./ui";
import { groupBlocks } from "@/lib/turns";
import type { Key } from "@/lib/i18n";
import { useStore, inflightList } from "@/store/useStore";
import { liveTool } from "@/lib/stream";
import type { TaskItem, ToolPartState } from "@/lib/types";

const TASK_ICON: Record<string, React.ReactNode> = {
  pending: <Circle size={12} className="text-faint" />,
  in_progress: <Loader size={12} className="anim-spin text-accent" />,
  done: <CheckCircle2 size={12} className="text-ok" />,
  skipped: <SkipForward size={12} className="text-faint" />,
};

export function ChatPanel({ ready }: { ready: boolean }) {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const currentID = useStore((s) => s.currentID);
  const messages = useStore((s) => s.messages);
  const tasks = useStore((s) => s.tasks);
  const drafting = useStore((s) => s.drafting);
  const beginDraft = useStore((s) => s.beginDraft);
  const hold = useStore((s) => s.scrollHold);
  const setHold = useStore((s) => s.setScrollHold);

  const [pinned, setPinned] = useState(true);
  const scrollerRef = useRef<HTMLDivElement>(null);

  const running = current?.status === "running" || current?.status === "waiting";

  // 服务端一个模型步骤一条消息，所以这里得先把回合攒回来，否则一次多工具调用
  // 会画成好几条"机器人连回三条"
  const blocks = useMemo(() => groupBlocks(messages), [messages]);

  // 只有用户停在底部时才跟随滚动，翻历史的时候不被打断
  useEffect(() => {
    const el = scrollerRef.current;
    if (!el) return;
    const onScroll = () => {
      const gap = el.scrollHeight - el.scrollTop - el.clientHeight;
      setPinned(gap < 80);
      // 回到外层底部也算"不再读历史"：这时把人拉回跟随，不然上一回合在思考框里
      // 留下的 hold 会一直按住这一列，连 ↓ 都点不出来（按钮只在 !pinned 时画）
      if (gap < 80) useStore.getState().setScrollHold(false);
    };
    el.addEventListener("scroll", onScroll, { passive: true });
    return () => el.removeEventListener("scroll", onScroll);
  }, []);

  useEffect(() => {
    const el = scrollerRef.current;
    if (!el || !pinned || hold) return;
    el.scrollTop = el.scrollHeight;
  }, [messages, pinned, hold]);

  useEffect(() => {
    const el = scrollerRef.current;
    if (el) el.scrollTop = el.scrollHeight;
    setPinned(true);
    setHold(false);
  }, [currentID, setHold]);

  // 草稿态要渲染正常的会话列（里面就是那个输入框），所以只有"既没打开会话、也不在草稿里"
  // 才轮到这块引导性的空态。
  if (!currentID && !drafting) {
    // 数据还没齐（首帧，或壳刚换好工作目录正在重新取）时先给一片空列：这块引导卡片写着
    // "还没有会话"，可在会话到之前谁也不知道是不是真的没有，画出来就是一句假话闪一下。
    if (!ready) return <div className="min-w-0 flex-1" />;
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-4 px-6 text-center">
        <div className="flex h-14 w-14 items-center justify-center rounded-2xl border border-line bg-surface">
          <MessagesSquare size={24} className="text-accent" />
        </div>
        <div>
          <div className="text-[15px] font-medium">{t("session.empty")}</div>
          <p className="mt-1 max-w-[420px] text-[12.5px] leading-relaxed text-muted">
            {t("common.workdir")}: <span className="font-mono">{useStore.getState().workdir}</span>
          </p>
        </div>
        <button
          onClick={beginDraft}
          className="flex h-8 items-center gap-1.5 rounded-lg border border-line bg-raised px-3.5 text-[12.5px] font-medium text-fg transition-all hover:border-line-strong hover:bg-sunken active:scale-[0.99]"
        >
          <MessageSquarePlus size={14} className="text-accent" />
          {t("session.new")}
        </button>
      </div>
    );
  }

  return (
    <section className="flex min-w-0 flex-1 flex-col">
      <div className="flex h-10 shrink-0 items-center gap-2 border-b border-line px-3.5">
        <span className="truncate text-[13px] font-medium">{current?.title || t("session.untitled")}</span>
        {/* 草稿还没落成会话，报一个"空闲"状态是假信息 */}
        {drafting ? null : (
          <span
            className={cn(
              "flex shrink-0 items-center gap-1 rounded-md border px-1.5 py-0.5 font-mono text-[10px]",
              running ? "border-accent/40 bg-accent-soft text-accent" : "border-line text-faint",
            )}
          >
            {/* 进行中的回合给一个转起来的方向盘，静态文字看不出"还活着" */}
            {current?.status === "running" ? <Loader size={10} className="anim-spin" /> : null}
            {t(("status." + (current?.status || "idle")) as Key)}
          </span>
        )}
        {current?.parentID ? (
          <span className="shrink-0 font-mono text-[10px] text-faint" title={current.parentID}>
            ⑂ fork
          </span>
        ) : null}
      </div>

      {tasks.length ? <TaskStrip tasks={tasks} running={running} /> : null}

      {/* 消息列不再居中收窄：你/机器人的气泡本来就该贴着各自的左右边，收窄到 860 会让两边
          各空出一条谁也用不上的走廊。只留一个很宽的上限，免得超宽屏上一行拉到读不动 */}
      <div ref={scrollerRef} className="relative min-h-0 flex-1 overflow-y-auto px-3 py-2 sm:px-4">
        <div className="mx-auto max-w-[1600px]">
          {blocks.map((b, i) =>
            b.kind === "user" ? (
              <UserRow key={b.key} msg={b.msg} />
            ) : (
              <TurnBlock key={b.key} block={b} running={running} isLast={i === blocks.length - 1} />
            ),
          )}
          {/* 从按下发送到第一条 assistant 消息落地之间还有一段路（排队、组装上下文、
              连上模型）。这一段里回答的位置什么都不画，读起来就像没发出去 —— 先立一个
              转环占位，消息一落地它就换成真的回合，不会叠着出现两个"活着"的标志。 */}
          {running && blocks.length && blocks[blocks.length - 1].kind === "user" ? <TurnPending /> : null}
          <div className="h-6" />
        </div>

        {!pinned ? (
          <button
            onClick={() => {
              const el = scrollerRef.current;
              if (el) el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
              setPinned(true);
              setHold(false);
            }}
            className="anim-fade sticky bottom-3 left-1/2 z-10 flex h-8 w-8 -translate-x-1/2 items-center justify-center rounded-full border border-line bg-surface text-muted shadow-pop transition-colors hover:text-fg"
            title="↓"
          >
            <ArrowDown size={14} />
          </button>
        ) : null}
      </div>

      <PermissionStack />
      {running ? <RunningHint /> : null}
      <Composer />
      <UsageBar />
    </section>
  );
}

// RunningHint 是回合跑动时钉在输入框上方的引导条：脉冲点 + 当前在做什么 + 已用时。
// 工具执行常常几十秒没有任何新字，没有它就像界面死了；现在哪怕卡在"等待模型响应"
// 也有一行在呼吸，任务没有终止一眼可见。
// TurnPending 是那条占位：头像 + 转圈，摆在新回合该出现的位置，和真回合同一个版式，
// 换成真内容时不跳位。那颗圈与侧栏会话历史里"这条正在跑"用的是同一只 Loader ——
// 发出去之后和任务进行时，看到的是同一种"活着"。
function TurnPending() {
  return (
    <div className="anim-fade my-4 flex gap-2.5">
      <div className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-[6px]">
        <img src="/icon.svg" alt="Copher" className="h-full w-full" />
      </div>
      {/* 圈要落在头像的正中间：那一格和头像同高（24px，连同 mt-0.5 的起笔），
          内容居中 —— 之前裸贴在格子顶上，读起来是浮在头像上方 */}
      <div className="mt-0.5 flex h-6 min-w-0 flex-1 items-center">
        <Loader size={12} className="anim-spin shrink-0 text-accent" />
      </div>
    </div>
  );
}

function RunningHint() {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const messages = useStore((s) => s.messages);
  const subagents = useStore((s) => s.subagents);
  const openSession = useStore((s) => s.openSession);
  const [now, setNow] = useState(() => Date.now());
  // 委派条默认展开:回合在跑、孩子在跑,藏起来就等于没做——这行的全部意义是
  // 让用户看见"模型自己选了谁来干活",不用点任何东西。
  const [agentsOpen, setAgentsOpen] = useState(true);

  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);

  let started = 0;
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i].role === "user") {
      started = Date.parse(messages[i].createdAt);
      break;
    }
  }

  let label = t("run.waiting");
  let activity = false;
  outer: for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m.role !== "assistant") continue;
    const parts = m.parts || [];
    // 同一批并发的调用在这一条消息里是相邻的几个 part。取第一个就 break 的话，
    // 屏幕上永远只有一行标签——"好几个在同时跑"在数据里是分开的，只在读取时丢了。
    const live = parts
      .map((p) => (p && p.type === "tool" && p.tool && liveTool(p.tool.state) ? p.tool : null))
      .filter((tool): tool is ToolPartState => !!tool);
    if (live.length) {
      const head = live[live.length - 1];
      if (live.length > 1) {
        // 多于一个时改说"几个并行、几个在跑"：工具名换成计数更诚实，一行标签
        // 写不下 N 个名字，而"N 个"正是用户要确认的那件事。
        const run = live.filter((tool) => tool.state === "running").length;
        const wait = live.length - run;
        label = wait
          ? t("run.parallelQueued", { n: live.length, m: run, q: wait })
          : t("run.parallel", { n: live.length, m: run });
      } else if (head.state === "streaming") {
        label = t("run.args", { tool: head.name || "tool" });
      } else if (head.state === "queued") {
        // 排在独占调用后面的那一条：它没有在干活，别说它在执行。
        label = t("run.queued", { tool: head.name || "tool" });
      } else {
        label = t("run.tool", { tool: head.name || "tool" });
      }
      activity = true;
      break outer;
    }
    for (let j = parts.length - 1; j >= 0; j--) {
      const p = parts[j];
      if (!p || p.type === "tool") continue;
      if (p.state === "streaming") {
        label = p.type === "reasoning" ? t("run.thinking") : t("run.generating");
        activity = true;
        break outer;
      }
    }
  }
  if (!activity && current?.status === "waiting") label = t("run.approval");

  // 委派条的数据:父消息里每一个 subagent 工具调用带着归属 callID;足迹按 callID
  // 找回去。上一回合留下的已收尾调用不能混进这一回合——done 的只认最后一条
  // assistant 消息,还活着的(streaming/queued/running)本来就不可能属于旧回合。
  let lastAssistantID = "";
  for (let i = messages.length - 1; i >= 0; i--) {
    if (messages[i].role === "assistant") {
      lastAssistantID = messages[i].id;
      break;
    }
  }
  const calls = new Map<string, { state: string; current: boolean }>();
  for (const m of messages) {
    if (m.role !== "assistant") continue;
    for (const p of m.parts || []) {
      if (p?.type === "tool" && p.tool?.name === "subagent" && p.tool.callID) {
        calls.set(p.tool.callID, { state: p.tool.state, current: m.id === lastAssistantID });
      }
    }
  }
  // queued 也算"还活着"：孩子排在自己的波前面时，那一格既没结束也没开始，
  // 少了它会低估同时在跑的子代理数（委派条上的计数就是这么来的）。
  const isLive = liveTool;
  // 复核智能体不是一个工具调用:父消息里没有它的 part,但它的足迹带着 "review:" 前缀的
  // 合成 callID 过来 —— 每回合一个新 id,所以这条 feed 在的时候就是这一回合正在复核。
  // RunningHint 只在回合跑动时渲染,回合收束这条就跟着消失,不会留下过期的"正在跑"。
  const deleg = Object.values(subagents)
    .map((f) => ({
      feed: f,
      call: f.rootCallID
        ? calls.get(f.rootCallID) ||
          (f.rootCallID.startsWith("review:") ? { state: f.finished ? "done" : "running", current: true } : undefined)
        : undefined,
    }))
    .filter((r) => !!r.call && (isLive(r.call.state) || r.call.current));
  const runningN = deleg.filter((r) => r.call && isLive(r.call.state)).length;

  // 有一个孩子在等人回答，这一行说的就得是这件事："执行工具中"读起来像还在干活，
  // 而实际是没有人按那个键它就不动了 —— 这一句是本端最容易漏报的等待。
  const parked = deleg.find((r) => r.feed.waiting)?.feed;
  if (parked?.waiting) {
    label = t(parked.waiting.kind === "permission" ? "run.childApproval" : "run.childQuestion", {
      agent: parked.agent,
    });
    activity = true;
  }

  // 复核那一轮没有跑动中的工具卡，标签会落到"等待模型响应"——可模型并没有在等，
  // 是复核员在干活，那一行于是读起来像卡死。还有未收尾的复核 feed 时，直说是谁。
  if (
    !activity &&
    current?.status !== "waiting" &&
    deleg.some((r) => (r.feed.rootCallID || "").startsWith("review:") && !r.feed.finished)
  ) {
    label = t("run.reviewing");
    activity = true;
  }

  const elapsed = started && now > started ? Math.floor((now - started) / 1000) : 0;
  const dur = elapsed < 60 ? `${elapsed}s` : `${Math.floor(elapsed / 60)}m${String(elapsed % 60).padStart(2, "0")}s`;

  return (
    <div className="anim-fade overflow-hidden border-t border-line/70 bg-accent-soft/60 px-3.5 py-1.5">
      <div className="flex items-center gap-2 text-[11.5px] text-muted">
        {/* 与会话标题那颗同款的方向盘：脉冲点是"呼吸"，转起来才是"这一轮还在走" */}
        <Loader size={12} className="anim-spin shrink-0 text-accent" />
        <span className="min-w-0 truncate">{label}</span>
        {elapsed > 1 ? <span className="ml-auto shrink-0 font-mono text-[10.5px] text-faint">{dur}</span> : null}
      </div>

      {deleg.length ? (
        <div className="mt-1 border-t border-line/50 pt-1">
          <button
            onClick={() => setAgentsOpen((v) => !v)}
            title={t(agentsOpen ? "agents.collapse" : "agents.expand")}
            className="flex items-center gap-1.5 text-[11px] text-muted transition-colors hover:text-fg"
          >
            <span className="shrink-0 font-mono">≡</span>
            <span>{t("agents.header", { n: deleg.length, m: runningN })}</span>
            <ChevronDown size={11} className={cn("shrink-0 transition-transform", agentsOpen && "rotate-180")} />
          </button>
          {agentsOpen ? (
            <div className="mt-1 space-y-0.5">
              {deleg.map(({ feed, call }) => {
                const live = !!call && isLive(call.state);
                // 每个子代理仍是一行（行高预算沿用过去的取舍），但行里报的是它
                // 同一批里几个调用：最新那条 + "还有 N 条"。孩子在并发三个 grep 时
                // 只显一个名字，读起来就还是"一次一个"。
                const inflight = inflightList(feed);
                const head = inflight[inflight.length - 1];
                const running = inflight.filter((c) => c.state === "running").length;
                // 等人回答排在最前：孩子在等，这一行说别的都是次要的。
                const detail = feed.waiting
                  ? `${t(feed.waiting.kind === "permission" ? "agents.waitApproval" : "agents.waitQuestion")}${
                      feed.waiting.summary ? ` · ${feed.waiting.summary.slice(0, 60)}` : ""
                    }`
                  : head
                    ? `${head.tool}${head.args ? ` ${head.args.replace(/\s+/g, " ").slice(0, 70)}` : ""}${
                        inflight.length > 1 ? ` · ${t("agents.more", { n: inflight.length - 1, m: running })}` : ""
                      }…`
                    : feed.trail.length
                      ? feed.trail[feed.trail.length - 1]
                      : live
                        ? t("agents.working")
                        : "";
                const cls = cn(
                  "flex items-baseline gap-1.5 font-mono text-[10.5px]",
                  feed.waiting ? "text-warn" : live ? "text-muted" : "text-faint",
                );
                const row = (
                  <>
                    <span className={cn("shrink-0", feed.waiting ? "text-warn" : live ? "text-accent" : "text-ok")}>
                      {feed.waiting ? "⚠" : "◎"}
                    </span>
                    <span className="shrink-0 font-medium">{feed.agent}</span>
                    {detail ? <span className="min-w-0 truncate">· {detail}</span> : null}
                  </>
                );
                // 停在等人上的那一行是可以点过去的：回答的入口在孩子那个会话里，
                // 而在这里把它接上，比让用户自己去侧栏找那一条要快。
                if (feed.waiting) {
                  return (
                    <button
                      key={feed.sessionID}
                      onClick={() => openSession(feed.sessionID)}
                      title={t("agents.gotoAnswer")}
                      className={cn(cls, "w-full cursor-pointer text-left transition-colors hover:text-fg")}
                    >
                      {row}
                    </button>
                  );
                }
                return (
                  <div key={feed.sessionID} className={cls}>
                    {row}
                  </div>
                );
              })}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function TaskStrip({ tasks, running }: { tasks: TaskItem[]; running: boolean }) {
  const t = useStore((s) => s.t);
  const [open, setOpen] = useState(true);
  const done = tasks.filter((x) => x.status === "done").length;
  const settled = new Set(tasks.filter((x) => x.status === "done" || x.status === "skipped").map((x) => x.id));
  // A step that says "in progress" inside a session that is not running is a
  // relic of the turn that ended — an interrupt, a killed process, a gateway
  // refusal. Spinning on it would promise work nobody is doing, so the icon
  // falls back to the pending circle while the session is idle.
  const icon = (s: string) => (s === "in_progress" && !running ? TASK_ICON.pending : TASK_ICON[s] || TASK_ICON.pending);
  return (
    <div className="border-b border-line bg-surface/50 px-3.5 py-1.5">
      <button onClick={() => setOpen((v) => !v)} className="flex w-full items-center gap-1.5 text-[11.5px] text-muted">
        <ListTodo size={12} className="text-accent" />
        <span className="font-medium">{t("task.title")}</span>
        <span className="font-mono text-faint">
          {done}/{tasks.length}
        </span>
      </button>
      {open ? (
        // 默认只占 5 行高：计划再长也在框里滚动看，而不是把会话内容挤成一条缝。
        // 行高 ≈ 17px + 2px 行距，5 行正好 ~100px。
        <ul className="mt-1 max-h-[100px] space-y-0.5 overflow-y-auto pr-1">
          {tasks.map((x) => {
            const waiting = (x.blockedBy || []).filter((id) => !settled.has(id)).length;
            return (
              <li key={x.id} className="flex items-center gap-1.5 text-[11.5px]">
                {icon(x.status)}
                <span className={cn("truncate", x.status === "done" ? "text-faint line-through" : x.status === "in_progress" ? "text-fg" : "text-muted")}>
                  {x.subject}
                </span>
                {x.status !== "done" && waiting > 0 ? (
                  <span className="shrink-0 font-mono text-[10.5px] text-faint">{t("task.blocked", { n: waiting })}</span>
                ) : null}
              </li>
            );
          })}
        </ul>
      ) : null}
    </div>
  );
}
