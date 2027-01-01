"use client";

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { ArrowDown, CheckCircle2, ChevronDown, Circle, Factory, Loader, ListTodo, MessageSquarePlus, MessagesSquare, Minimize2, PanelLeftClose, PanelLeftOpen, SkipForward, X } from "lucide-react";
import { TurnBlock, UserRow } from "./MessageItem";
import { PermissionStack } from "./Approvals";
import { Composer } from "./Composer";
import { GroupSignIn } from "./GroupSignIn";
import { BotBrandIcon } from "./panels/BotBrandIcon";
import { BotChatter } from "./BotChatter";
import { Typewriter } from "./Typewriter";
import { UsageBar } from "./UsageBar";
import { cn, Spin } from "./ui";
import { groupBlocks } from "@/lib/turns";
import { compactionPct, fmtTokens } from "@/lib/format";
import { botForAgent, groupDialogFor, groupSessionIDs } from "@/lib/workgroup";
import type { GroupDialog } from "@/lib/workgroup";
import type { Key } from "@/lib/i18n";
import { useStore, inflightList } from "@/store/useStore";
import { isDesktopLayout, isDesktopNative } from "@/lib/desktop";
import { liveTool } from "@/lib/stream";
import { currentActivity } from "@/lib/activity";
import type { Message, TaskItem, ToolPartState } from "@/lib/types";

const HISTORY_BATCH = 40;
// 向上翻页的"力气"门槛：只有人已经停在顶部还继续用力上翻才累计，滚到顶本身不算。
// 累积够大才接更早的一页，每次补页后清零，必须继续使劲才翻下一页。
const HISTORY_PULL_THRESHOLD = 320;

const TASK_ICON: Record<string, React.ReactNode> = {
  pending: <Circle size={12} className="text-faint" />,
  in_progress: <Spin className="text-accent"><Loader size={12} /></Spin>,
  // 会话空闲时的 in_progress：不转圈（没人在干活），但保留"曾开工、现暂停"的语义，
  // 不退回 pending 的空圈——否则看着像这条任务从没被标记过。
  paused: <Loader size={12} className="text-warn" />,
  done: <CheckCircle2 size={12} className="text-ok" />,
  skipped: <SkipForward size={12} className="text-faint" />,
};

// colRef 让 page.tsx 量到这一列的真实宽度，顶栏里 B 区那颗槽位据此定宽，标题才与
// 对话列的左缘对齐。传的是 section / 空态外层那个 div —— 宽度变化发生在这两层身上。
export function ChatPanel({ ready, colRef }: { ready: boolean; colRef?: React.Ref<HTMLElement> }) {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const currentID = useStore((s) => s.currentID);
  const sessions = useStore((s) => s.sessions);
  const openSession = useStore((s) => s.openSession);
  const messages = useStore((s) => s.messages);
  const sessionLoading = useStore((s) => s.sessionLoading);
  const tasks = useStore((s) => s.tasks);
  const drafting = useStore((s) => s.drafting);
  const beginDraft = useStore((s) => s.beginDraft);
  const hold = useStore((s) => s.scrollHold);
  const setHold = useStore((s) => s.setScrollHold);

  const [pinned, setPinned] = useState(true);
  // 桌面壳判定放在 state 里：服务端预渲染时读不到 __TAURI__，两边首帧不一样会让
  // hydration 对不上。挂载后再定，标题带的去留随之决定。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopLayout()), []);
  const [historyVersion, setHistoryVersion] = useState(0);
  // 输入条是否浮在对话区正中（新建任务的空草稿）。决定这一列要不要为它留出底部高度：
  // 浮着的时候它脱离文档流，对话区才有一整屏可以居中。
  const [composerFloating, setComposerFloating] = useState(false);
  // 浮动态输入条底下的那截（权限卡片、运行提示、压缩提示）：输入条是绝对定位的，
  // 它不占文档流，这几行仍排在列底。锚线得从它们头顶量起，否则卡片会从它们下面冒出来。
  const composerStackRef = useRef<HTMLDivElement>(null);
  const scrollerRef = useRef<HTMLDivElement>(null);
  const lastScrollTopRef = useRef(0);
  const pinnedRef = useRef(true);

  const running = current?.status === "running" || current?.status === "waiting";
  // 回到底部不应只在任务还在跑时出现：用户上翻看历史（任务已结束、甚至只是翻旧消息）
  // 时同样需要一键回到底部。pinned/hold 本身就准确表达了「已离开底部」，不再用
  // running 多卡一道。
  const showLatestJump = messages.length > 0 && (!pinned || hold);
  // 群任务里被派出去的 Bot 要以「谁在说话」的形式落进对话，而不只是 RunningHint
  // 里一行小字。只取本回合的 feed：上一回合的答案已经由父消息落进对话。
  const subagents = useStore((s) => s.subagents);
  const activeBots = useMemo(() => {
    let lastAssistantID = "";
    for (let i = messages.length - 1; i >= 0; i--) {
      if (messages[i].role === "assistant") {
        lastAssistantID = messages[i].id;
        break;
      }
    }
    const currentCalls = new Set<string>();
    for (const m of messages) {
      if (m.id !== lastAssistantID) continue;
      for (const p of m.parts || []) {
        if (p?.type === "tool" && p.tool?.callID) currentCalls.add(p.tool.callID);
      }
    }
    // 本回合的 feed 全部留下，包括已经收尾的：认领时冒头、干完显示「完成」，
    // 这样对话里能看清「谁接了活、交了什么」，而不只是闪过一行进度。
    return Object.values(subagents).filter(
      (f) => !f.rootCallID || currentCalls.has(f.rootCallID) || f.rootCallID.startsWith("review:"),
    );
  }, [messages, subagents]);
  // 浮动态输入条锚在列底往上 --composer-float-bottom 处，但那几行提示还排在列底，
  // 所以实际要让开它们的高度。用 ResizeObserver 而不是只在某几个状态变化时量：
  // 权限卡片和运行提示会自己长高，靠 useEffect 的依赖列表漏一个就会被盖住。
  useEffect(() => {
    if (!composerFloating) {
      document.documentElement.style.removeProperty("--composer-float-stack");
      return;
    }
    const el = composerStackRef.current;
    if (!el) return;
    const report = () => {
      const strip = el.querySelector<HTMLElement>(".composer-strip--float");
      const h = el.offsetHeight - (strip?.offsetHeight ?? 0);
      document.documentElement.style.setProperty("--composer-float-stack", `${Math.max(0, Math.round(h))}px`);
    };
    report();
    const ro = new ResizeObserver(report);
    ro.observe(el);
    return () => {
      ro.disconnect();
      document.documentElement.style.removeProperty("--composer-float-stack");
    };
  }, [composerFloating]);

  // 这一回合的 todo 工具是不是正在被调用，以及它要改的是哪一步：清单转不转圈，
  // 由这里和会话状态一起决定（见 TaskStrip 的 working）。
  const { todoBusy, activeStep } = useMemo(() => activeTodoCall(messages), [messages]);

  // 服务端一个模型步骤一条消息，所以这里得先把回合攒回来，否则一次多工具调用
  // 会画成好几条"机器人连回三条"
  const blocks = useMemo(() => groupBlocks(messages), [messages]);
  // 群任务会话顶部的 Bot 开场卡片。数据由工作群提交时写入 localStorage，
  // 这里只按当前会话 id 取；普通会话没有记录，不渲染。
  const groupDialog = useMemo(() => groupDialogFor(currentID), [currentID]);
  // 是不是一条群任务会话。存档里有、但开场卡片已经被挤出最近 20 条时也认得出来，
  // 空会话的欢迎图标与「我可以为你做点什么？」不该再压在 Bot 报到上面。
  const isGroupSession = useMemo(() => (currentID ? groupSessionIDs().has(currentID) : false), [currentID]);

  // 长会话只挂最新一段历史；上翻到顶时再向前接一批。块数而不是消息数作为窗口单位，
  // 因为一个回合里可能夹着几十条模型步骤，按消息截会把回答和它的过程切开。
  const historyRef = useRef({ sid: currentID, start: Math.max(0, blocks.length - HISTORY_BATCH), total: blocks.length, primed: blocks.length > 0 });
  const prependAnchorRef = useRef<{ height: number; top: number } | null>(null);
  // 服务端补更早一页时的锚点：等 messages 真的在前面多出消息，再把视口按回原处，
  // 不能像之前那样不设锚点——那样新消息一插到前面，scrollTop 还停在 0，看起来就是
  // 一下闪到了整段历史的最开始。
  const earlierAnchorRef = useRef<{ height: number; top: number; head: string; sid: string | null } | null>(null);
  const historyPullRef = useRef(0);
  if (historyRef.current.sid !== currentID || blocks.length < historyRef.current.total || (!historyRef.current.primed && blocks.length > 0)) {
    prependAnchorRef.current = null;
    historyRef.current = { sid: currentID, start: Math.max(0, blocks.length - HISTORY_BATCH), total: blocks.length, primed: blocks.length > 0 };
  } else {
    // 服务端还有更早的消息时，窗口必须停在 0：补回来的块要真的挂进 DOM，
    // scrollHeight 才会变高，上翻才能接着拉上一页。这里若把它前移，刚取回的
    // 块又被切掉，于是永远停在"本地还能再展开"上，服务端第三页再也拉不到。
    if (
      historyRef.current.start === 0 &&
      historyRef.current.total <= HISTORY_BATCH &&
      blocks.length > HISTORY_BATCH &&
      pinnedRef.current &&
      !useStore.getState().historyAbove
    ) {
      historyRef.current.start = blocks.length - HISTORY_BATCH;
    }
    // 服务端补回更早消息时不要前移窗口：那些块必须真的挂进 DOM，
    // scrollHeight 才会变高，锚点 effect 才能把视口按在原来的消息上。
    // 前移会把刚取回的块切掉，滚动高度不变，用户停在顶部再也收不到 scroll 事件。
    historyRef.current.total = blocks.length;
  }
  const visibleStart = historyRef.current.start;
  const visibleBlocks = useMemo(() => blocks.slice(visibleStart), [blocks, visibleStart]);

  // 切到一条长会话时整列会一次性挂载。若历史里的每条都播放入场动画，WebKit 会把
  // 所有回合一起提升成动画层，首次栅格化先用低分辨率出图再补高清——那一瞬就是
  // "先模糊、再变清晰"。所以每条会话第一批落地的内容按静态渲染，只有之后新追加
  // 的回合才入场；流式增长的还是同一个 key，不会被反复重播。
  const seen = useRef<{ sid: string | null; keys: Set<string> }>({ sid: null, keys: new Set() });
  if (seen.current.sid !== currentID) seen.current = { sid: currentID, keys: new Set() };
  const known = seen.current.keys;
  const entering = new Set<string>();
  for (const b of blocks) if (known.size && !known.has(b.key)) entering.add(b.key);
  useEffect(() => {
    for (const b of blocks) known.add(b.key);
  }, [blocks, known]);

  // 流式追加只会增高 scrollHeight；只有用户主动上移才解除跟随，避免小幅上翻被拉回底部。
  useEffect(() => {
    const el = scrollerRef.current;
    if (!el) return;
    lastScrollTopRef.current = el.scrollTop;
    historyPullRef.current = 0;
    const triggerEarlier = () => {
      if (prependAnchorRef.current || earlierAnchorRef.current) return;
      if (historyRef.current.start > 0) {
        const next = Math.max(0, historyRef.current.start - HISTORY_BATCH);
        historyPullRef.current = 0;
        prependAnchorRef.current = { height: el.scrollHeight, top: el.scrollTop };
        historyRef.current.start = next;
        setHistoryVersion((v) => v + 1);
      } else if (useStore.getState().historyAbove) {
        // 本地窗口已经展开到头，更早的消息还在服务端 —— 首屏只拉了尾部一页。
        // 先在原地记下锚点，等 messages 真的在前面多出更早的消息，再把视口按回
        // 当前这条消息上；否则新消息插到前面、scrollTop 仍是 0，看起来就是闪回最开头。
        historyPullRef.current = 0;
        const first = useStore.getState().messages[0];
        const anchor = { height: el.scrollHeight, top: el.scrollTop, head: first?.id || "", sid: currentID };
        earlierAnchorRef.current = anchor;
        void useStore.getState().loadEarlier().then(() => {
          // 没有真的补回更早的消息（已到顶/请求失败）：把锚点放掉，否则再也触发不了翻页。
          if (earlierAnchorRef.current !== anchor) return;
          if (useStore.getState().messages[0]?.id === anchor.head) {
            earlierAnchorRef.current = null;
            historyPullRef.current = 0;
          }
        });
      }
    };
    const onScroll = () => {
      const top = el.scrollTop;
      const gap = el.scrollHeight - top - el.clientHeight;
      const delta = top - lastScrollTopRef.current;
      const movedUp = delta < -0.5;
      const atBottom = gap < 2;
      if (movedUp) {
        pinnedRef.current = false;
        setPinned(false);
      }
      if (atBottom) {
        pinnedRef.current = true;
        setPinned(true);
        historyPullRef.current = 0;
        // 回到外层底部时同时释放内层思考框的滚动暂停。
        useStore.getState().setScrollHold(false);
      }
      lastScrollTopRef.current = top;
      // 只有已经顶到顶部还在继续往上滑时才累计"力气"；普通滚到顶部本身不算，
      // 不会一碰到顶就立刻加载。累积够了才接更早的一页，补完清零。
      if (top <= 48 && movedUp) {
        // 单次滚动事件最多记一截，快速甩到顶不会一步跨过门槛；
        // 要继续在顶部上翻（滚轮/触控板继续推）才累计够。
        historyPullRef.current = Math.max(0, historyPullRef.current) + Math.min(-delta, 160);
        if (historyPullRef.current >= HISTORY_PULL_THRESHOLD) triggerEarlier();
      } else if (top > 48 || delta > 0) {
        // 离开顶部或往回下滑，把刚才攒的上翻量清掉；真要翻历史就得持续往上使劲。
        historyPullRef.current = 0;
      }
    };
    const onWheel = (event: WheelEvent) => {
      if (event.deltaY < 0 && el.scrollHeight > el.clientHeight + 2) {
        pinnedRef.current = false;
        setPinned(false);
        // 顶部顶住时浏览器不再发 scroll，但滚轮还在往上转：把这些"使劲"也记下来，
        // 让持续上滚的力度能触发翻页，而轻轻一碰不会。
        if (el.scrollTop <= 48) {
          // 单次滚轮事件同样封顶，轻轻拨一下或突然甩一下都不算"使劲"；
          // 持续往上转才累积到门槛。
          historyPullRef.current += Math.min(-event.deltaY, 160);
          if (historyPullRef.current >= HISTORY_PULL_THRESHOLD) triggerEarlier();
        }
      } else if (event.deltaY > 0) {
        historyPullRef.current = 0;
      }
    };
    el.addEventListener("scroll", onScroll, { passive: true });
    el.addEventListener("wheel", onWheel, { passive: true });
    return () => {
      el.removeEventListener("scroll", onScroll);
      el.removeEventListener("wheel", onWheel);
    };
  }, [currentID, drafting]);

  // 前置历史会把 scrollHeight 推高；把同样的差值补回 scrollTop，视口里原来那条消息
  // 就不动。滚动容器关闭原生锚定，否则浏览器会先补一次、这里再补一次，反而跳走。
  //
  // messages 也在依赖里：从服务端补回更早的一页时，变的是消息列表而不是
  // historyVersion（那个只管本地窗口展开）。少了它，锚点设上之后没有任何一次
  // 渲染会把它清掉，滚动监听里的 !prependAnchorRef.current 就永远为假 ——
  // 用户停在顶部再也拉不到更早的消息。
  useLayoutEffect(() => {
    const el = scrollerRef.current;
    if (!el) return;
    const earlier = earlierAnchorRef.current;
    if (earlier) {
      if (earlier.sid !== currentID) {
        earlierAnchorRef.current = null;
        return;
      }
      // 服务端更早一页回来了：只有首条消息确实换了（前面真的多出更早的消息）才补回
      // scrollTop 差值，让视口仍停在用户正在看的那条消息上；不是的话只清锚点。
      const first = messages[0];
      if (first && first.id !== earlier.head) {
        earlierAnchorRef.current = null;
        const inset = Math.max(0, el.scrollHeight - earlier.height);
        el.scrollTop = Math.min(earlier.top + inset, Math.max(0, el.scrollHeight - el.clientHeight));
        lastScrollTopRef.current = el.scrollTop;
        historyPullRef.current = 0;
      }
      return;
    }
    const anchor = prependAnchorRef.current;
    if (!anchor) return;
    prependAnchorRef.current = null;
    el.scrollTop = anchor.top + (el.scrollHeight - anchor.height);
    lastScrollTopRef.current = el.scrollTop;
  }, [historyVersion, messages, currentID]);

  // 回合结束（running 从真变假）那一帧不要跟着滚到底。
  //
  // 中止按钮按下去时用户多半正在看某段内容：那一帧 messages/current 都会变，这个
  // effect 若照常 scrollTop = scrollHeight，会把人直接拽回底部。上一次的 running
  // 记在 ref 里，只在「正在跑」时跟随；停下来那一下保持视口不动。
  const wasRunningRef = useRef(false);
  useEffect(() => {
    const el = scrollerRef.current;
    if (!el || !pinnedRef.current || hold) return;
    // 上翻补页期间不能跟着滚到底：那是用户在往上看，把视口拽回底部等于
    // 每补一页就把他扔回最下面，第三页也永远轮不到。
    if (prependAnchorRef.current) return;
    // 回合刚结束的那一帧：不拽回底部。
    if (wasRunningRef.current && !running) {
      wasRunningRef.current = running;
      return;
    }
    wasRunningRef.current = running;
    el.scrollTop = el.scrollHeight;
  }, [messages, pinned, hold, running]);

  useEffect(() => {
    const el = scrollerRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
      lastScrollTopRef.current = el.scrollTop;
    }
    pinnedRef.current = true;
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
      <div ref={colRef as React.Ref<HTMLDivElement>} data-wallpaper-zone="b" className="zone-b-light wallpapered flex flex-1 flex-col">
        {desktop ? <ChatTitleBar /> : null}
        {/* 桌面壳里连这条条带也不画：顶栏那一行已经带着收起按钮，再留一条 40px 的
            空带只会在会话列顶上压出一道分隔线。浏览器与手机壳仍要有这一条，否则
            收起/展开任务栏在空态里没有落点。 */}
        {desktop ? null : (
          <div className="flex h-10 shrink-0 items-center gap-2 border-b border-line bg-white px-3.5">
            <SidebarToggle />
          </div>
        )}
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
            onClick={() => beginDraft()}
            className="flex h-8 items-center gap-1.5 rounded-lg bg-raised px-3.5 text-[12.5px] font-medium text-fg transition-all hover:bg-sunken active:scale-[0.99]"
          >
            <MessageSquarePlus size={14} />
            {t("session.new")}
          </button>
        </div>
      </div>
    );
  }

  return (
    <section ref={colRef} data-wallpaper-zone="b" className="zone-b-light wallpapered relative flex h-full min-w-0 flex-1 flex-col">
      {/* 桌面壳：这条会话列的标题、状态和谱系按钮都送上顶栏，落到 B 区那颗槽位里，
          与 C 区的功能标题站在同一水平。portal 在下面描述，这里只负责挂载。 */}
      {desktop ? <ChatTitleBar /> : null}
      {/* 桌面原生壳：标题带整条不画了。会话标题、状态与谱系按钮都进了顶栏里属于
          B 区的那颗槽位（见下面的 ChatTitleBar），B 区于是从顶栏下面直接开始，
          C 区的标题也与它落在同一水平。浏览器与手机壳没有顶栏槽位，仍是原来的标题带。 */}
      <div
        className={cn(
          "shrink-0 items-center gap-2 border-b border-line bg-zone-b px-3.5",
          desktop ? "hidden" : "flex h-10",
        )}
      >
        {desktop ? null : (
          <>
            {groupDialog?.members.length ? (
              // 群会话：标题让位给成员条——这条带只有一行高，两者并排会把 Bot 名挤成一个个字
              <GroupMemberStrip dialog={groupDialog} />
            ) : (
              <>
                <span className="truncate min-w-0 text-[13px] font-medium" title={current?.title || undefined}>
                  {current?.title || (drafting ? t("session.newDraft") : t("session.untitled"))}
                </span>
            {/* 草稿还没落成会话，报一个"空闲"状态是假信息 */}
            {drafting ? null : (
              <span
                className={cn(
                  "flex shrink-0 items-center gap-1 rounded-md border px-1.5 py-0.5 font-mono text-[10px]",
                  running ? "border-accent/40 bg-accent-soft text-accent" : "border-line text-faint",
                )}
              >
                {/* 进行中的回合给一个转起来的方向盘，静态文字看不出"还活着" */}
                {current?.status === "running" ? <Spin><Loader size={10} /></Spin> : null}
                {t(("status." + (current?.status || "idle")) as Key)}
              </span>
            )}
              </>
            )}
          </>
        )}
        {current?.parentID ? (
          <button
            onClick={() => void openSession(current.parentID!)}
            title={t(
              (current.title || "").startsWith("subagent:") ? "subagent.fromParent" : "session.forkFrom",
              { title: sessions.find((x) => x.id === current.parentID)?.title || current.parentID },
            )}
            className="shrink-0 truncate rounded border border-line px-1.5 py-0.5 font-mono text-[10px] text-faint transition-colors hover:border-accent/50 hover:text-accent"
          >
            ⑂{" "}
            {(current.title || "").startsWith("subagent:") && current.parentID
              ? t("subagent.fromParent", {
                  title: sessions.find((x) => x.id === current.parentID)?.title || t("subagent.unknownParent"),
                })
              : t("session.forkFrom")}
          </button>
        ) : null}
      </div>

      {tasks.length ? (
        <TaskStrip tasks={tasks} running={running} todoBusy={todoBusy} activeStep={activeStep} sessionID={currentID} />
      ) : null}

      {/* 群会话成员条不在这条后面再画一行：桌面壳里它由 ChatTitleBar portal 进顶栏
          B 区槽位（对话框列的头顶，与左边「Bot工作群」同一水平），浏览器与手机壳
          则由上面那条标题带自己画。 */}
      {/* 消息列不再居中收窄：你/机器人的气泡本来就该贴着各自的左右边，收窄到 860 会让两边
          各空出一条谁也用不上的走廊。只留一个很宽的上限，免得超宽屏上一行拉到读不动 */}
      <div className={cn("relative min-h-0 flex-1", composerFloating && "overflow-visible")}>
        <div ref={scrollerRef} className="h-full overflow-y-auto px-3 py-2 sm:px-4" style={{ overflowAnchor: "none" }}>
          {/* 空会话的引导：绝对定位铺满可视区才能真居中，又不占滚动高度。
              第一条消息落地（blocks 非空）或回合开跑就让它退场。切换会话的加载窗口里
              （sessionLoading）也不画——否则长会话全文还在路上时，这颗图标会先闪一下。 */}
          {!blocks.length && !running && !sessionLoading && !groupDialog && !isGroupSession ? (
            <div
              className={cn(
                "pointer-events-none absolute inset-x-0 flex flex-col items-center gap-4 px-6 text-center",
                // 浮动态：整块贴着输入卡的锚线往上一格，从 bottom 往上长。用 bottom 而不是
                // 居中的底部留白，是因为图标和标语要随输入框长高往上让，长到很高时也只会
                // 顶到上沿、不会压住卡片；没有输入卡时照旧在可视区正中。
                composerFloating ? "justify-end" : "justify-center",
              )}
              style={
                composerFloating
                  ? {
                      // 输入卡顶边钉在 --composer-float-top（与 globals.css 的
                      // .composer-strip--float 同一条锚线）；欢迎块整体贴在它上方一格：
                      // 图标与标语从底色往上排，标语底边离卡片顶边正好 --composer-float-gap。
                      // 0.9375rem 是标语行盒下方的留白（这一层的 py-2 与行盒的 3px），
                      // bottom 量到的是这一层的外沿，不减掉间距会白白多出 15px。
                      // 这样输入框落在标语下方、看得见的地方，卡片长高时标语跟着上移，
                      // 不会反过来把输入框往下推。
                      bottom: "calc(100% - var(--composer-float-top, calc(50% - 5.5rem)) + var(--composer-float-gap, 1.5rem) - 0.9375rem)",
                      top: "auto",
                    }
                  : { top: 0, bottom: "12vh" }
              }
            >
              <div className="anim-rise relative">
                <div aria-hidden className="absolute -inset-5 rounded-full bg-accent-soft blur-2xl" />
                <img src="/icon.svg" alt="Copher" className="relative h-16 w-16 rounded-2xl border border-line shadow-raise" />
              </div>
              <Typewriter text={t("chat.greeting")} className="text-[15px] font-medium" />
            </div>
          ) : null}
          {sessionLoading && !blocks.length ? <ChatSkeleton /> : null}
          <div className="mx-auto max-w-[1600px]">
            {/* 群任务开场签到：你那条「大家好，准备开工～」+ 各 Bot 逐个冒头报到。
                纯前端文案，不调模型、不发接口。它作为对话的第一段永久留在消息列顶部：
                用户之后发的指令排在它下面，翻开这条群任务还能看到当时谁在场。 */}
            {groupDialog ? <GroupSignIn dialog={groupDialog} /> : null}
            {visibleBlocks.map((b, i) =>
              b.kind === "user" ? (
                <UserRow key={b.key} msg={b.msg} enter={entering.has(b.key)} />
              ) : (
                <TurnBlock key={b.key} block={b} running={running} isLast={visibleStart + i === blocks.length - 1} enter={entering.has(b.key)} />
              ),
            )}
            {/* 从按下发送到第一条 assistant 消息落地之间还有一段路（排队、组装上下文、
                连上模型）。这一段里回答的位置什么都不画，读起来就像没发出去 —— 先立一个
                转环占位，消息一落地它就换成真的回合，不会叠着出现两个"活着"的标志。 */}
            {running && blocks.length && blocks[blocks.length - 1].kind === "user" ? <TurnPending /> : null}
            <BotChatter feeds={activeBots} sessionID={currentID} />
            <div className="h-6" />
          </div>
        </div>

        {showLatestJump ? (
          <button
            type="button"
            onClick={() => {
              const el = scrollerRef.current;
              if (el) {
                el.scrollTop = el.scrollHeight;
                lastScrollTopRef.current = el.scrollTop;
              }
              pinnedRef.current = true;
              setPinned(true);
              setHold(false);
            }}
            className="anim-fade absolute bottom-3 left-1/2 z-10 flex h-8 w-8 -translate-x-1/2 items-center justify-center rounded-full border border-line bg-surface text-muted shadow-pop transition-colors hover:border-line-strong hover:text-fg"
            title={t("chat.scrollToLatest")}
            aria-label={t("chat.scrollToLatest")}
          >
            <ArrowDown size={14} />
          </button>
        ) : null}
      </div>

      {/* 浮动态下输入条脱离文档流、相对这一列绝对定位，容器因此在那一刻塌成 0 高：
          底部不留空，滚动区白拿到一整屏。定位上下文是 ship 的那层 relative。 */}
      <div ref={composerStackRef} className="shrink-0">
        <PermissionStack />
        {running ? <RunningHint /> : null}
        <CompactionHint />
        <Composer onFloatingChange={setComposerFloating} />
      </div>
      <div className="md:hidden">
        <UsageBar />
      </div>
    </section>
  );
}

// 切换会话的加载骨架：消息已清空、全文还在路上时顶替空态引导图标。几行呼吸的灰块
// 摆成对话的样子（左机器人右用户），让这一段读起来是"内容正在进来"，而不是图标闪一下
// 再突然冒出整屏文字。绝对定位铺满可视区，不占滚动高度，落地即被真内容取代。
function ChatSkeleton() {
  return (
    <div className="pointer-events-none absolute inset-0 overflow-hidden px-3 py-3 sm:px-4">
      <div className="mx-auto max-w-[1600px] space-y-6">
        {[0, 1, 2, 3].map((i) => (
          <div key={i} className={cn("flex gap-2.5", i % 2 ? "flex-row-reverse" : "")}>
            <div className="h-6 w-6 shrink-0 animate-pulse rounded-[6px] bg-sunken" />
            <div className={cn("min-w-0 flex-1 space-y-2", i % 2 && "flex flex-col items-end")}>
              <div className="h-3 w-1/3 animate-pulse rounded bg-sunken" />
              <div className="h-3 w-4/5 animate-pulse rounded bg-sunken" />
              <div className="h-3 w-3/5 animate-pulse rounded bg-sunken" />
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}

// RunningHint 是回合跑动时钉在输入框上方的引导条：脉冲点 + 当前在做什么 + 已用时。
// 工具执行常常几十秒没有任何新字，没有它就像界面死了；现在哪怕卡在"等待模型响应"
// 也有一行在呼吸，任务没有终止一眼可见。
// TurnPending 是那条占位：头像 + 转圈，摆在新回合该出现的位置，和真回合同一个版式，
// 换成真内容时不跳位。那颗圈与侧栏会话历史里"这条正在跑"用的是同一只 Loader ——
// 发出去之后和任务进行时，看到的是同一种"活着"。
function TurnPending() {
  const t = useStore((s) => s.t);
  const messages = useStore((s) => s.messages);
  const a = currentActivity(messages);
  return (
    <div className="anim-fade my-4 flex gap-2.5">
      <div className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-[6px]">
        <img src="/icon.svg" alt="Copher" className="h-full w-full" />
      </div>
      {/* 圈要落在头像的正中间：那一格和头像同高（24px，连同 mt-0.5 的起笔），
          内容居中 —— 之前裸贴在格子顶上，读起来是浮在头像上方 */}
      <div className="mt-0.5 flex h-6 min-w-0 flex-1 items-center gap-2 text-[12px] text-faint">
        <Spin className="text-accent"><Loader size={12} /></Spin>
        <span key={a.label} className="anim-fade min-w-0 truncate">
          {t(a.label, { tool: a.tool || "tool" })}
          {a.detail ? <span className="text-faint/70"> · {a.detail}</span> : null}
        </span>
      </div>
    </div>
  );
}

// 压缩横幅：手动触发的压缩不发生在回合里（running=false），RunningHint 盖不住它，
// 所以单独一条钉在输入框上方。进度来自 compaction.progress 的已生成摘要 token 数，
// 换算成渐近百分比；老后端没有进度事件时画不定态扫动，不假装知道百分比。
function CompactionHint() {
  const t = useStore((s) => s.t);
  const compaction = useStore((s) => s.compaction);
  const [now, setNow] = useState(() => Date.now());
  const active = compaction.active;

  useEffect(() => {
    if (!active) return;
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, [active]);

  if (!active) return null;
  const pct = compactionPct(compaction.received);
  const elapsed = compaction.startedAt && now > compaction.startedAt ? Math.floor((now - compaction.startedAt) / 1000) : 0;
  const dur = elapsed < 60 ? `${elapsed}s` : `${Math.floor(elapsed / 60)}m${String(elapsed % 60).padStart(2, "0")}s`;

  return (
    <div className="anim-fade border-t border-line/70 bg-accent-soft/60 px-3.5 py-1.5">
      <div className="flex items-center gap-2 text-[11.5px] text-muted">
        <Minimize2 size={12} className="shrink-0 text-accent" />
        <span className="shrink-0">{t("usage.compacting")}</span>
        {compaction.messages ? <span className="shrink-0 text-faint">· {t("usage.compactFold", { n: compaction.messages })}</span> : null}
        {compaction.received ? <span className="min-w-0 truncate text-faint">· {t("usage.compactSummary", { n: fmtTokens(compaction.received) })}</span> : null}
        <span className="ml-auto shrink-0 font-mono text-[10.5px] text-faint">
          {pct !== null ? `${pct}%` : ""}
          {elapsed > 0 ? `${pct !== null ? " · " : ""}${dur}` : ""}
        </span>
      </div>
      <div className="relative mt-1.5 h-[2px] overflow-hidden rounded-full bg-sunken">
        {pct !== null ? (
          <span className="absolute inset-y-0 left-0 rounded-full bg-accent transition-[width] duration-500" style={{ width: `${pct}%` }} />
        ) : (
          <>
            <span className="absolute inset-0 bg-accent/30" />
            <span className="active-track" />
          </>
        )}
      </div>
    </div>
  );
}

function RunningHint() {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const messages = useStore((s) => s.messages);
  const subagents = useStore((s) => s.subagents);
  const currentID = useStore((s) => s.currentID);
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
    // 已完成/已结束的子智能体不再留在列表里：它已经交卷，留在"委派中"这一区
    // 只会让人以为还有活没干完（截图里两条"explore · 已完成"一直不消失）。
    // 只保留仍在跑、排队、等待回复或当前活跃的；复核合成条靠上面的 review 映射。
    .filter((r) => !!r.call && !r.feed.finished && (isLive(r.call.state) || r.call.current));
  // 一个 agent 完成与否由孩子自己的 finished 信号说了算（后端在 spawn 收尾时明发），
  // 而不是父级工具卡的 state —— 并发 fan-out 共用一个 subagent 调用，父卡还在 running
  // 时其中几个孩子已经干完了。按 feed.finished 数，list 里「1 运行中 / 3 已完成」才和
  // 对话框里的图标对得上。
  const runningN = deleg.filter((r) => r.feed && !r.feed.finished && r.call && isLive(r.call.state)).length;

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
        <Spin className="text-accent"><Loader size={12} /></Spin>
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
                // 群任务里 agent 名可能是 general/plan 这种内部名，用户看不出是谁。
                // 能唯一还原成群里某个 Bot 时就显示 Bot 名，否则才退回 agent 名。
                const botId = botForAgent(currentID, feed.agent);
                const member = groupDialogFor(currentID)?.members.find((m) => m.botId === botId);
                const who = member?.name || botId || feed.agent;
                // 每个子代理仍是一行（行高预算沿用过去的取舍），但行里报的是它
                // 同一批里几个调用：最新那条 + "还有 N 条"。孩子在并发三个 grep 时
                // 只显一个名字，读起来就还是"一次一个"。
                const inflight = inflightList(feed);
                // head 要取当前还在跑的那一条，而不是最后写进 inflight 的那一条：
                // 一批并发里最后一条 grep 已经 done 时，它仍留在列表末尾，过去的取法
                // 就一直显示「grep · done」，哪怕真正在跑的是前面的另一条。先挑活跃的，
                // 一个都没有（孩子收尾清空 inflight）才退回末尾那条做展示。
                const activeCalls = inflight.filter((c) => isLive(c.state));
                const head = activeCalls[activeCalls.length - 1] || inflight[inflight.length - 1];
                const running = activeCalls.filter((c) => c.state === "running").length;
                // 调用状态是有限几种，显式映射而不是拼字符串——t 的键是编译期联合类型。
                const stateKey =
                  head?.state === "queued"
                    ? "tool.queued"
                    : head?.state === "streaming"
                      ? "tool.streaming"
                      : head?.state === "done"
                        ? "tool.done"
                        : head?.state === "error"
                          ? "tool.errorState"
                          : "tool.running";
                // 一个 agent 是否完成看它自己的 finished（后端补发的 state=done），
                // 不看父级工具卡：并发的孩子先后结束，共用的父卡要到最后一个才 done。
                const done = !!feed.finished;
                // 等人回答排在最前：孩子在等，这一行说别的都是次要的。
                const detail = feed.waiting
                  ? `${t(feed.waiting.kind === "permission" ? "agents.waitApproval" : "agents.waitQuestion")}${
                      feed.waiting.summary ? ` · ${feed.waiting.summary.slice(0, 60)}` : ""
                    }`
                  : done
                    ? t("agents.done")
                    : head
                      ? `${head.tool}${head.args ? ` ${head.args.replace(/\s+/g, " ").slice(0, 70)}` : ""}${
                          inflight.length > 1 ? ` · ${t("agents.more", { n: inflight.length - 1, m: running })}` : ""
                        } · ${t(stateKey)}…`
                      : feed.trail.length
                        ? feed.trail[feed.trail.length - 1]
                        : live
                          ? t("agents.started", { agent: who })
                          : "";
                const cls = cn(
                  "flex items-baseline gap-1.5 font-mono text-[10.5px]",
                  feed.waiting ? "text-warn" : done ? "text-ok" : live ? "text-muted" : "text-faint",
                );
                const row = (
                  <>
                    <span className={cn("shrink-0", feed.waiting ? "text-warn" : done ? "text-ok" : live ? "text-accent" : "text-ok")}>
                      {feed.waiting ? "⚠" : done ? "✓" : "◎"}
                    </span>
                    <span className="shrink-0 font-medium">{who}</span>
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

// 顶栏里属于 B 区的那一段：会话标题 + 状态 + 谱系按钮。内容与浏览器壳标题带里
// 那几件东西一样，只是落点从对话列顶部换到了窗口顶栏——B、C 两区的标题于是同在
// 一条水平线上，中间那列也不再白白让出一条 40px 的标题带。
// 群会话成员条：谁在这个群里、有几个 Bot 在干活，一眼可见。固定在对话框的头顶—
// 桌面壳里它排在 B 区顶栏槽位内（与左边「Bot工作群」同一水平，下面是对话框正文），
// 浏览器壳里它长在标题带上。细带而不是卡片，避免像「群成员」页面；头顶名字让对话
// 里出现的头像能对上人。成员多过一行时横向滚，不把顶栏顶撑高。
function GroupMemberStrip({ dialog }: { dialog: GroupDialog | null | undefined }) {
  const t = useStore((s) => s.t);
  if (!dialog?.members.length) return null;
  return (
    <div className="flex min-w-0 items-center gap-1.5">
      <span className="shrink-0 text-[10.5px] text-faint">{t("workgroup.bots")}</span>
      <div className="flex min-w-0 items-center gap-1 overflow-x-auto">
        {dialog.members.map((m) => (
          <span
            key={m.botId}
            title={m.name}
            className="flex shrink-0 items-center gap-1 rounded-full border border-line bg-surface px-1.5 py-0.5 text-[10.5px] text-muted"
          >
            <BotBrandIcon id={m.botId} size={12} />
            <span className="max-w-[7rem] truncate">{m.name}</span>
          </span>
        ))}
      </div>
    </div>
  );
}

function ChatTitleBar() {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const sessions = useStore((s) => s.sessions);
  const openSession = useStore((s) => s.openSession);
  const drafting = useStore((s) => s.drafting);
  const slot = useStore((s) => s.topbarSlots.chat);
  // 工作群模式把 A、C 两区整个换成群内容，B 区那条会话列同样不在这张页面上。
  // 顶栏这时若还挂着草稿标题（"新任务"）或上一条会话的标题，就成了无主的标题：
  // 它下面既没有那条会话，也不是工作群在说话。工作群模式下不画会话标题，只画群成员条。
  const workgroupMode = useStore((s) => s.panel === "workgroup");
  // 工作群模式下 C 区让给了对话框，B 区那条会话列不在页面上，顶栏 B 槽位原先整段
  // 留空。可那颗槽位正压在对话框头顶——群成员条就画在这里：与左边「Bot工作群」
  // 站在同一水平、下面是对话框正文，而不是跑到 A 区群列那块去。
  // 读 currentID 与 sessions 作为订阅：群里成员变了、或那条会话刚落地时，这一条跟着重算。
  const currentID = useStore((s) => s.currentID);
  const groupSessions = useStore((s) => s.sessions);
  const groupDialog = useMemo(() => (workgroupMode ? groupDialogFor(currentID) : null), [workgroupMode, currentID, groupSessions]);
  const running = current?.status === "running" || current?.status === "waiting";

  // 槽位由顶栏在首帧之后才挂到 store 上，所以先返回 null，等它到位再 portal。
  if (!slot) return null;
  if (workgroupMode) {
    return createPortal(
      // 这一层也要打拖动标记，否则成员条两侧的空白成了顶栏拖动区的"洞"。
      // 里面的成员胶囊是纯展示（span、无 pointer），落在拖动区里不影响拖动。
      <div data-tauri-drag-region className="flex h-8 min-w-0 flex-1 items-center gap-2 pl-2">
        <GroupMemberStrip dialog={groupDialog} />
      </div>,
      slot,
    );
  }
  return createPortal(
    // 桌面壳顶栏整条是拖动区（data-tauri-drag-region），但 portal 进来的这颗子树
    // 若自己不标记，标题文字就成了拖动区的"洞"：点标题拖不动窗口、双击也不能最大化，
    // 只有标题为空（只剩状态标签）时才碰得到底下的拖动区。给这一层打上标记，
    // 让标题与状态这一片也能拖动；里面的按钮未标记，点击照常、不会被拖走。
    <div data-tauri-drag-region className="flex h-8 min-w-0 flex-1 items-center gap-2 pl-2">
      {/* 标题按剩余宽度截断：状态标签与谱系按钮都是 shrink-0，长标题不截断就会把它们
          顶到 B、C 两区的分界线外。min-w-0 让"可收缩"传到标题这一层。 */}
      {/* 标题要能选中复制：这一颗在 globals.css 里被声明成非拖动区
          （--app-region: no-drag + user-select: text），选中文字才算数。 */}
      <span className="topbar-title-text truncate min-w-0 text-[13px] font-medium text-fg" title={current?.title || undefined}>
        {current?.title || (drafting ? t("session.newDraft") : t("session.untitled"))}
      </span>
      {/* 草稿还没落成会话，报一个"空闲"状态是假信息 */}
      {drafting ? null : (
        <span
          className={cn(
            "flex shrink-0 items-center gap-1 rounded-md border px-1.5 py-0.5 font-mono text-[10px]",
            running ? "border-accent/40 bg-accent-soft text-accent" : "border-line text-faint",
          )}
        >
          {/* 进行中的回合给一个转起来的方向盘，静态文字看不出"还活着" */}
          {current?.status === "running" ? <Spin><Loader size={10} /></Spin> : null}
          {t(("status." + (current?.status || "idle")) as Key)}
        </span>
      )}
      {current?.parentID ? (
        <button
          onClick={() => void openSession(current.parentID!)}
          title={t(
            (current.title || "").startsWith("subagent:") ? "subagent.fromParent" : "session.forkFrom",
            { title: sessions.find((x) => x.id === current.parentID)?.title || current.parentID },
          )}
          className="shrink-0 truncate rounded border border-line px-1.5 py-0.5 font-mono text-[10px] text-faint transition-colors hover:border-accent/50 hover:text-accent"
        >
          ⑂{" "}
          {(current.title || "").startsWith("subagent:") && current.parentID
            ? t("subagent.fromParent", {
                title: sessions.find((x) => x.id === current.parentID)?.title || t("subagent.unknownParent"),
              })
            : t("session.forkFrom")}
        </button>
      ) : null}
    </div>,
    slot,
  );
}

// 桌面原生壳里「收起/展开任务栏」的落点：会话标题前面那颗。顶栏里同名按钮由
// globals.css 的 .topbar-sidebar-toggle 在桌面壳中隐藏，浏览器与手机壳不受影响。
function SidebarToggle() {
  const t = useStore((s) => s.t);
  const sidebarOpen = useStore((s) => s.sidebarOpen);
  const setSidebarOpen = useStore((s) => s.setSidebarOpen);
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopLayout()), []);
  if (!desktop) return null;
  return (
    <button
      onClick={() => setSidebarOpen(!sidebarOpen)}
      className="-ml-1 hidden shrink-0 rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg md:block"
      aria-label={t("nav.toggleSidebar")}
      title={t("nav.toggleSidebar")}
    >
      {sidebarOpen ? <PanelLeftClose size={15} /> : <PanelLeftOpen size={15} />}
    </button>
  );
}

// activeTodoCall 回答清单面板的两件事：这一回合的 todo 工具是不是还在跑，和它
// 要改的是哪一步。两者都只在这次调用还没有结果时成立——它一返回，权威的
// task.updated 事件就到了，面板该按事实画。
//
// 用整个消息列表而不是只扫最后一个 assistant 步骤，因为一次模型步骤里可以连着发出
// 好几个调用，而这里要看的是"此刻还有没有 todo 在途"。
function activeTodoCall(messages: Message[]): { todoBusy: boolean; activeStep: string | null } {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m.role === "user") break;
    const parts = m.parts || [];
    for (let j = parts.length - 1; j >= 0; j--) {
      const tool = parts[j]?.tool;
      if (!tool || tool.name !== "todo" || !liveTool(tool.state)) continue;
      return { todoBusy: true, activeStep: pendingTaskID(tool.rawInput || tool.input) };
    }
  }
  return { todoBusy: false, activeStep: null };
}

// pendingTaskID 从 todo 调用的入参里读 taskId。入参还是半截 JSON 时读不到，返回
// null 即可：调用在途本身就够让清单转圈了，这里只负责把圈画到对的那一行上。
function pendingTaskID(raw: unknown): string | null {
  const text = typeof raw === "string" ? raw : raw ? JSON.stringify(raw) : "";
  if (!text) return null;
  const m = /"taskId"\s*:\s*"((?:[^"\\]|\\.)*)"/.exec(text);
  return m ? m[1] : null;
}

function TaskStrip({
  tasks,
  running,
  todoBusy,
  activeStep,
  sessionID,
}: {
  tasks: TaskItem[];
  running: boolean;
  // 这一回合的 todo 调用是否在途：在途就说明清单马上要变（一次更新带一批），
  // 提前把相关的步骤画成进行中，而不是等 event 回来才有人转圈。
  todoBusy: boolean;
  activeStep: string | null;
  sessionID: string | null;
}) {
  const t = useStore((s) => s.t);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);
  const done = tasks.filter((x) => x.status === "done").length;
  const settled = new Set(tasks.filter((x) => x.status === "done" || x.status === "skipped").map((x) => x.id));
  // 任务全已结束时，再进这个对话默认收起清单：完成的计划不必占着对话顶部。
  // 仍在跑（或有未了任务）时展开，方便看进度。用户在本会话手动开合过就不再被状态变化覆盖。
  const allSettled = tasks.length > 0 && tasks.every((x) => settled.has(x.id));
  const manualRef = useRef<{ sid: string | null; value: boolean }>({ sid: null, value: false });
  const [open, setOpen] = useState(!allSettled);
  useEffect(() => {
    if (manualRef.current.sid === sessionID) return;
    setOpen(!allSettled);
  }, [sessionID, allSettled]);
  const toggleOpen = () =>
    setOpen((v) => {
      manualRef.current = { sid: sessionID, value: !v };
      return !v;
    });
  // A step is being worked on right now when the session is running, when the todo
  // tool itself is in flight, or when it is the step that call is about to move.
  //
  // All of that is a repair. A session's status is set to running after the run has
  // already started (actor.go startRun), so the first tool calls of a turn arrive
  // while the session still reads idle: reporting those steps as "paused" said
  // nobody was working on the step we could see being worked on. A todo update also
  // touches several steps at once (one call marks the finished one done and the next
  // one in progress), and the spinner has to be on the new step the moment that call
  // starts, not when it returns. At the other end, session.idle is emitted before
  // the turn's leftover steps are closed (finishRun → settleTasks), so "idle + one
  // step in progress" is a window every turn passes through: it used to show a
  // spinner there, then a pause icon, then "done" — three states for one finished
  // turn. With the step of an in-flight todo call counted as working, that window
  // keeps its spinner until the close actually lands.
  //
  // An in_progress step left in an idle session with no call in flight is neither of
  // those: it is a relic of an interrupt, a killed process, a gateway refusal. It
  // shows the static "paused" loader (warn) instead of a spinner nobody will stop.
  const working = running || todoBusy || (activeStep !== null && tasks.some((x) => x.id === activeStep));
  const icon = (s: string) => (s === "in_progress" && !working ? TASK_ICON.paused : TASK_ICON[s] || TASK_ICON.pending);
  return (
    <div className="border-b border-line bg-zone-b px-3.5 py-1.5">
      <div className="flex w-full items-center gap-1.5 text-[11.5px] text-muted">
        <button onClick={toggleOpen} className="flex min-w-0 flex-1 items-center gap-1.5 text-left" aria-expanded={open}>
          <ChevronDown size={11} className={cn("shrink-0 text-faint transition-transform", open ? "" : "-rotate-90")} />
          <ListTodo size={12} className="text-accent" />
          <span className="font-medium">{t("task.title")}</span>
          <span className="font-mono text-faint">
            {done}/{tasks.length}
          </span>
        </button>
        {isDesktopNative() ? (
          <button
            onClick={() => setPanel(panel === "flow" ? null : "flow")}
            title={t("flow.title")}
            aria-label={t("flow.title")}
            aria-pressed={panel === "flow"}
            className={cn(
              "flex h-5 w-5 shrink-0 items-center justify-center rounded border transition-colors",
              panel === "flow" ? "border-accent/50 bg-accent/15 text-accent" : "border-line text-faint hover:text-fg",
            )}
          >
            <Factory size={11} />
          </button>
        ) : null}
      </div>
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
