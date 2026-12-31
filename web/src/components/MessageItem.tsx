"use client";

import { memo, useEffect, useRef, useState, type ReactNode } from "react";
import {
  Ban,
  Check,
  ChevronRight,
  CircleAlert,
  Copy,
  Undo2,
  ChevronDown,
  ChevronUp,
  FileText,
  GitBranch,
  Image as ImageIcon,
  Info,
  Loader,
  Minimize2,
  Quote,
  ShieldCheck,
  User,
} from "lucide-react";
import { Markdown } from "./Markdown";
import { ToolCard } from "./ToolCard";
import { cn, Spin } from "./ui";
import { splitAttachments, type AttachmentChip } from "@/lib/attachments";
import { fmtDur, fmtWhen, shortRef } from "@/lib/format";
import { rawURL } from "@/lib/media";
import { ProcessRows } from "./ProcessRows";
import { liveRows } from "@/lib/process";
import { currentActivity } from "@/lib/activity";
import { useStore } from "@/store/useStore";
import { ConfirmPopover } from "./ConfirmPopover";
import { BotBrandIcon, hasBotBrandIcon } from "./panels/BotBrandIcon";
import { botForAgent } from "@/lib/workgroup";
import { splitTurn, stepsOf, turnDuration, turnText, isCancelError, turnCancelled, type Turn, type TurnNode } from "@/lib/turns";
import { shortError } from "@/lib/errtext";
import { loadModelIcons, resolveModelIcon } from "@/lib/model-icons";
import { ModelIconBadge } from "./ModelIconPicker";
import type { Message, Part } from "@/lib/types";

// 模型图标配置存在 localStorage，模型页改完切回对话也要立刻生效。
function useModelIcons(): Record<string, string> {
  const [iconMap, setIconMap] = useState<Record<string, string>>(() => loadModelIcons());
  useEffect(() => {
    const sync = () => setIconMap(loadModelIcons());
    window.addEventListener("focus", sync);
    window.addEventListener("storage", sync);
    const id = window.setInterval(sync, 800);
    return () => {
      window.removeEventListener("focus", sync);
      window.removeEventListener("storage", sync);
      window.clearInterval(id);
    };
  }, []);
  return iconMap;
}

export function UserRow({ msg, enter = false }: { msg: Message; enter?: boolean }) {
  const lang = useStore((s) => s.lang);
  const t = useStore((s) => s.t);
  const authUser = useStore((s) => s.authUser);
  const setQuote = useStore((s) => s.setQuote);
  const withdrawMessage = useStore((s) => s.withdrawMessage);
  const [copied, setCopied] = useState(false);
  // 对话里用户这一侧的身份：装了账号且设了头像/昵称就显示自己的；都没设时保持
  // 原来的默认样式（User 图标 + 你/You）。头像和昵称各自独立判断，只设一个就只替一个。
  const meName = authUser ? (authUser.nickname || "").trim() || authUser.username : "";
  const meAvatar = authUser?.avatar || "";
  const meLabel = meName || (lang === "zh" ? "你" : "You");
  const text = (msg.parts || [])
    .filter((p) => p && p.type === "text")
    .map((p) => p.text || "")
    .filter(Boolean)
    .join("\n\n");
  // 只复制用户敲进去的内容：附件 marker 里带着整份文件正文，粘回去是一堵墙。
  const copyText = splitAttachments(text).text;
  return (
    <div className={cn("group/msg relative my-4 flex flex-row-reverse gap-2.5", enter && "anim-rise")}>
      <div className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-lg border border-line bg-user text-muted" title={meLabel}>
        {meAvatar ? <img src={meAvatar} alt="" className="h-full w-full object-cover" /> : <User size={13} />}
      </div>
      <div className="flex min-w-0 flex-1 flex-col items-end">
        <div className="mb-1 flex flex-row-reverse items-center gap-2 text-[10.5px] text-faint">
          <span className="font-medium text-muted">{meLabel}</span>
          <span className="opacity-0 transition-opacity group-hover/msg:opacity-100">{fmtWhen(msg.createdAt)}</span>
        </div>
        <div className="max-w-[92%] rounded-[12px] bg-user px-3.5 py-2 text-[13.5px] leading-relaxed">
          {(msg.parts || []).map((p, i) =>
            p && p.type === "text" && p.text ? (
              <UserText key={p.id || i} text={p.text} />
            ) : (
              <PartView key={p?.id || i} part={p} live={false} plain />
            ),
          )}
          {msg.error ? <ErrorBox text={msg.error} /> : null}
        </div>
        {text ? (
          <div className="mt-1 flex items-center gap-1 opacity-0 transition-opacity group-hover/msg:opacity-100">
            {copyText ? (
              <button
                onClick={() => {
                  navigator.clipboard.writeText(copyText).then(() => {
                    setCopied(true);
                    setTimeout(() => setCopied(false), 1400);
                  });
                }}
                className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
              >
                {copied ? <Check size={11} className="text-ok" /> : <Copy size={11} />}
                {copied ? t("common.copied") : t("common.copy")}
              </button>
            ) : null}
            <button
              onClick={() => setQuote({ name: meLabel, text })}
              className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
            >
              <Quote size={11} />
              {t("common.quote")}
            </button>
            <button
              onClick={() => withdrawMessage(msg.sessionID || "", msg.id)}
              title={lang === "zh" ? "撤回这条消息（从页面和后续上下文中移除）" : "Withdraw this message (remove from page and future context)"}
              className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-err-soft hover:text-err"
            >
              <Undo2 size={11} />
              {lang === "zh" ? "撤回" : "Withdraw"}
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}

// UserText is what the user's own message turns into: the sentence they typed, then
// one line per file they handed along. The body of an attachment went to the model and
// stays in the record, but pasting a whole document back at the person who uploaded it
// is not a reply, it is a wall of text.
// 一大段需求整段折回来，会把整条对话顶成一面墙：短消息照旧全显示，过长的先露一截、
// 底边淡出，要看全文再展开。行数先算，长度兜住"一行写到底"的那种。
const USER_BODY_LINES = 10;
const USER_BODY_CHARS = 480;

function UserText({ text }: { text: string }) {
  const t = useStore((s) => s.t);
  const [open, setOpen] = useState(false);
  const { text: rest, chips } = splitAttachments(text);
  // 开头那段 blockquote 是「引用」带进来的别人的话：画成一块引文卡，而不是让
  // 一排 "> " 原样躺在气泡里。
  const q = /^((?:>[^\n]*(?:\n|$))+)\n*/.exec(rest);
  const quoted = q ? q[1].replace(/^> ?/gm, "").trimEnd() : "";
  const body = q ? rest.slice(q[0].length) : rest;
  const long = body.length > USER_BODY_CHARS || body.split("\n").length > USER_BODY_LINES;
  return (
    <>
      {quoted ? (
        <div className="mb-1.5 max-h-40 overflow-y-auto whitespace-pre-wrap break-words rounded-lg border-l-2 border-accent/50 bg-sunken/60 px-2.5 py-1.5 text-[12px] leading-relaxed text-muted">
          {quoted}
        </div>
      ) : null}
      {body ? (
        <div className="relative">
          <div
            className={cn(
              "whitespace-pre-wrap break-words",
              long && !open && "max-h-[13.5em] overflow-hidden",
            )}
          >
            {body}
          </div>
          {long && !open ? (
            <div className="pointer-events-none absolute inset-x-0 bottom-0 h-9 bg-gradient-to-t from-user to-transparent" />
          ) : null}
          {long ? (
            <button
              onClick={() => setOpen((v) => !v)}
              className="relative mt-0.5 flex items-center gap-1 rounded-md py-0.5 text-[11px] text-faint transition-colors hover:text-fg"
            >
              {open ? <ChevronUp size={11} /> : <ChevronDown size={11} />}
              {t(open ? "common.collapse" : "common.expand")}
            </button>
          ) : null}
        </div>
      ) : null}
      {chips.map((c, i) => (
        <AttachmentChip key={`${c.path || c.name}-${i}`} chip={c} />
      ))}
    </>
  );
}

// AttachmentChip is a document the prompt carried: its name, where the copy lies if it
// has one, and the body underneath a chevron for whoever wants to see what was sent.
function AttachmentChip({ chip }: { chip: AttachmentChip }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="my-1.5 max-w-[520px] min-w-[240px] overflow-hidden rounded-lg border border-line bg-surface">
      <button
        onClick={() => setOpen((v) => !v)}
        title={chip.path || chip.name}
        className={cn(
          "flex w-full items-center gap-1.5 px-2 py-1 text-left text-[11.5px] text-muted",
          chip.body ? "cursor-pointer hover:bg-sunken/60" : "cursor-default",
        )}
      >
        <ChevronRight
          size={11}
          className={cn("shrink-0 text-faint transition-transform", open && "rotate-90", !chip.body && "invisible")}
        />
        <FileText size={12} className="shrink-0 text-faint" />
        <span className="min-w-0 truncate font-mono">{chip.name || chip.path}</span>
        {chip.path && chip.path !== chip.name ? (
          <span className="ml-auto min-w-0 shrink truncate pl-2 text-right font-mono text-[10.5px] text-faint">
            {chip.path}
          </span>
        ) : null}
      </button>
      {open && chip.body ? (
        <div className="max-h-72 overflow-y-auto whitespace-pre-wrap break-words border-t border-line px-2.5 py-2 text-[11.5px] text-muted">
          {chip.body}
        </div>
      ) : null}
    </div>
  );
}

// MessageAvatar 是消息左侧的那颗头像。
//
// 群任务里一场对话有两类人说话：Copher 自己调度（拆活、收尾、回答你），和群里的
// Bot 被派出去干活。落在父会话里的消息 agent 几乎都是 build（Copher 主 agent），
// 所以只要 agent 能对上群成员，就按那个 Bot 的品牌图标画；对不上就是 Copher 本人
// 在调度，用 Copher 的图标。
function MessageAvatar({ sessionID, agent }: { sessionID?: string; agent?: string }) {
  const botId = botForAgent(sessionID, agent);
  return (
    <div
      className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-[6px]"
      title={agent}
    >
      {/* 没有品牌图的 botId（旧存档里的未知成员）要退回 Copher 图标：BotBrandIcon
          对未知 id 返回 null，直接画会把这一格留成空框。 */}
      {botId && hasBotBrandIcon(botId) ? (
        <BotBrandIcon id={botId} size={20} />
      ) : (
        <img src="/icon.svg" alt="Copher" className="h-full w-full" />
      )}
    </div>
  );
}

// TurnBlock 把一整个回合画成一条回复：一份头像与名字。回合还在跑的时候，思考、工具调用、
// 中间步骤的叙述按终端的样子打在对话里（LiveProcess），走完一步收一步；跑完了整列收成一颗
// "思考过程"按钮，完整的链路要到右侧那一列去看。外面始终留着最后那段回答。
export const TurnBlock = memo(function TurnBlock({ block, running, isLast, enter = false }: { block: Turn; running: boolean; isLast: boolean; enter?: boolean }) {
  const t = useStore((s) => s.t);
  const forkSession = useStore((s) => s.forkSession);
  const currentID = useStore((s) => s.currentID);
  const setQuote = useStore((s) => s.setQuote);
  const [copied, setCopied] = useState(false);
  const [confirmFork, setConfirmFork] = useState(false);
  const forkBtnRef = useRef<HTMLButtonElement>(null);
  const iconMap = useModelIcons();

  const assistants = stepsOf(block);
  const head = assistants[0];
  const last = assistants[assistants.length - 1];
  const body = turnText(block);
  const { process, answer, stray, steps, tools } = splitTurn(block);

  if (!head) return <SystemChip blockKey={block.key} count={stray.length} />;

  // 这一回合是不是刚被中止的。
  //
  // 过程列（LiveProcess）过去只在 running 时画：手一按「中断」，session.idle 把
  // 状态改成 idle，active 变 false，整列大段过程当场卸载换成一颗「思考过程」，
  // 消息区的 scrollHeight 从几千 px 掉到几百 px —— 可滚动量只剩几十像素，用户
  // 再也翻不到上面的历史，这体感就是"中止之后滚不动了"。内容并没有被藏住，是
  // 被收走了。所以对中止的回合多留一步：过程列继续留在对话里，用 expanded 手动
  // 收起才收。正常跑完的回合照旧收成一颗按钮，那里的高度塌陷不挡人（那时用户
  // 在看答案）。
  const cancelled = turnCancelled(block);
  // 用户手动收起过这一回合的过程（只在被中止的回合里出现，见下面）。
  const [collapsed, setCollapsed] = useState(false);
  // 过程列要不要画出来：
  //  · 运行中的最新回合 —— 照旧实时打出来；
  //  · 被中止的回合 —— 一直留着，直到用户自己点收起（collapsed）。
  // 判据用「这个回合最后带过中止文案」而不是「当下的 running 变没变」：自动续跑的
  // 场景里 idle 那一帧短得抓不住，running 立刻又变回 true，等那一帧就永远等不到。
  const live = running && isLast;
  const showProcess = live || (cancelled && !collapsed);
  // 换会话/换回合：收起的状态不跟着走。
  useEffect(() => {
    setCollapsed(false);
  }, [currentID, block.key]);
  // 中止确认已经随 splitTurn 归进 stray（系统消息），这里只留真正的失败。
  const errors = assistants.filter((m) => m.error && !isCancelError(m.error));

  return (
    <div className={cn("group/msg relative my-4 flex gap-2.5", enter && "anim-rise")}>
      <MessageAvatar sessionID={head.sessionID} agent={head.agent} />

      <div className="min-w-0 flex-1">
        <div className="mb-1 flex items-center gap-2 text-[10.5px] text-faint">
          <span className="font-medium text-muted">{head.agent || "assistant"}</span>
          {head.model ? (
            <span className="flex items-center gap-1 font-mono" title={resolveModelIcon(head.model, iconMap)?.label}>
              <ModelIconBadge src={resolveModelIcon(head.model, iconMap)?.src} alt={resolveModelIcon(head.model, iconMap)?.label} size={12} />
              {shortRef(head.model)}
            </span>
          ) : null}
          <span className="opacity-0 transition-opacity group-hover/msg:opacity-100">{fmtWhen(head.createdAt)}</span>
        </div>

        <div className="w-full space-y-1">
          {showProcess ? (
            <LiveProcess
              nodes={process}
              blockKey={block.key}
              tools={tools}
              system={stray.length}
              // 只有手动展开的那一回合能收：运行中的回合没有「收起」这回事。
              onCollapse={live ? undefined : () => setCollapsed(true)}
            />
          ) : process.length ? (
            <ThinkButton block={block} steps={steps} tools={tools} system={stray.length} />
          ) : stray.length ? (
            <div className="my-1.5">
              <SystemChip blockKey={block.key} count={stray.length} />
            </div>
          ) : null}
          {answer.map((n, i) => (
            <PartView key={n.key} part={n.part} live={live && i === answer.length - 1} />
          ))}
          {errors.map((m) => (
            <ErrorBox key={m.id} text={m.error || ""} />
          ))}
        </div>

        <div className="mt-1.5 flex items-center gap-1 opacity-0 transition-opacity group-hover/msg:opacity-100">
          {body ? (
            <button
              onClick={() => {
                navigator.clipboard.writeText(body).then(() => {
                  setCopied(true);
                  setTimeout(() => setCopied(false), 1400);
                });
              }}
              className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
            >
              {copied ? <Check size={11} className="text-ok" /> : <Copy size={11} />}
              {copied ? t("common.copied") : t("common.copy")}
            </button>
          ) : null}
          {body ? (
            <button
              onClick={() => setQuote({ name: head.agent || "assistant", text: body })}
              className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
            >
              <Quote size={11} />
              {t("common.quote")}
            </button>
          ) : null}
          {currentID ? (
            <button
              ref={forkBtnRef}
              onClick={() => setConfirmFork(true)}
              className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
            >
              <GitBranch size={11} />
              {t("session.forkFrom")}
            </button>
          ) : null}
          {confirmFork && currentID ? (
            <ConfirmPopover
              anchorRef={forkBtnRef}
              message={<p className="text-[11.5px] leading-snug text-fg">{t("session.confirmForkFrom")}</p>}
              onCancel={() => setConfirmFork(false)}
              onConfirm={() => {
                setConfirmFork(false);
                void forkSession(currentID, last.id);
              }}
              cancelLabel={t("common.cancel")}
              deleteLabel={t("session.forkFrom")}
              confirmTone="accent"
              width={208}
            />
          ) : null}
        </div>
      </div>
    </div>
  );
}, (a, b) =>
  a.running === b.running &&
  a.isLast === b.isLast &&
  a.enter === b.enter &&
  a.block.key === b.block.key &&
  a.block.msgs.length === b.block.msgs.length &&
  a.block.msgs.every((m, i) => m === b.block.msgs[i]),
);

// ProcessTimeline 是一回合的过程：思考块、工具调用、中间步骤的叙述，按它们发生的顺序
// 自上而下平铺。谁展开谁收起不在这里写 —— PartView 的思考块只在正在流时打开，ToolCard
// 走完一步自己收起，所以 live 的跑动中天然只有最新那步是开的，不 live 的链路面板里全是
// "点了才看"的一行。
export function ProcessTimeline({ nodes, live }: { nodes: TurnNode[]; live: boolean }) {
  const iconMap = useModelIcons();
  const out: ReactNode[] = [];
  let prev: Message | null = null;
  for (const n of nodes) {
    // 批准计划会让 engine.go 中途换 persona，只在 agent/model 真的变了的地方补一行小标签
    if (prev && n.msg !== prev && (n.msg.agent !== prev.agent || n.msg.model !== prev.model)) {
      out.push(
        <div key={`rebind-${n.msg.id}`} className="flex items-center gap-1.5 text-[10.5px] text-faint">
          <span>↳</span>
          <span className="font-medium text-muted">{n.msg.agent || "assistant"}</span>
          {n.msg.model ? (
            <span className="flex items-center gap-1 font-mono" title={resolveModelIcon(n.msg.model, iconMap)?.label}>
              <ModelIconBadge src={resolveModelIcon(n.msg.model, iconMap)?.src} alt={resolveModelIcon(n.msg.model, iconMap)?.label} size={12} />
              {shortRef(n.msg.model)}
            </span>
          ) : null}
        </div>,
      );
    }
    prev = n.msg;
    out.push(<PartView key={n.key} part={n.part} live={live} />);
  }
  return <div className="my-1.5 space-y-1">{out}</div>;
}

// LiveProcess 是回合跑动时留在对话里的那一列：不摆卡片、不展开收起，按终端的样子把整段
// 过程打出来 —— 思考挂在 │ 左侧那道栏下（整段留原文，折行不截断），一次工具调用是
// ▪ Tool(name args)，它的输出收在 └ 下。整列限高自己滚，新行只把视图往下带 —— 用户翻上去
// 看前面的时候不被拽回来。顶上一行是按钮：点开右侧那一列的「思考过程」。
//
// 行的渲染归 ProcessRows，和右侧链路面板共用一份：对话里这一列裁掉的只是输出行数和
// 过长正文，右侧那一列给完整的一份 —— 内容和顺序因此是同一套，不是两种讲法。
function LiveProcess({ nodes, blockKey, tools, system, onCollapse }: { nodes: TurnNode[]; blockKey: string; tools: number; system: number; onCollapse?: () => void }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  const chainOpen = useStore((s) => s.panel === "chain" && s.chainTurn === blockKey);
  const hold = useStore((s) => s.scrollHold);
  const setHold = useStore((s) => s.setScrollHold);
  const scroller = useRef<HTMLDivElement>(null);

  const lang = useStore((s) => s.lang);
  const rows = liveRows(nodes, undefined, lang);
  // 新内容只体现在这两处：行数（一步走完）与末行长度（正文在流）。用它们当依赖，
  // 免得每帧都去问一次 scrollHeight
  const sig = `${rows.length}:${rows.length ? rows[rows.length - 1].text.length : 0}`;
  useEffect(() => {
    const el = scroller.current;
    if (el && !hold) el.scrollTop = el.scrollHeight;
  }, [sig, hold]);
  // 这份跟随意图是两处共用的，而这一格活不过回合结尾（跑完就换成那颗按钮）：卸载时
  // 不还给 store，下一个回合的会话列会一直停在半路
  useEffect(() => () => setHold(false), [setHold]);

  if (!rows.length) return <ThinkingCaret />;

  return (
    <div className="my-1.5 overflow-hidden rounded-[10px] border border-line/70 bg-sunken/70 font-mono text-[11.5px] leading-[1.7]">
      <div className={cn("flex items-center gap-1.5 border-b border-line/60 px-3 py-1.5 text-[10.5px]", chainOpen && "bg-accent-soft")}>
        <button
          onClick={() => openChain(blockKey, "process")}
          title={t("chain.open")}
          className={cn(
            "flex min-w-0 flex-1 items-center gap-1.5 text-left transition-colors",
            chainOpen ? "text-fg" : "text-faint hover:text-muted",
          )}
        >
          <ChevronRight size={11} className={cn("shrink-0 transition-transform", chainOpen && "rotate-90")} />
          <span className="shrink-0">{t("reasoning.title")}</span>
          <span className="min-w-0 flex-1 truncate text-right">{t("process.tools", { n: tools })}</span>
        </button>
        {onCollapse ? (
          <button
            type="button"
            onClick={onCollapse}
            title={t("common.collapse")}
            aria-label={t("common.collapse")}
            className="flex h-4 w-4 shrink-0 items-center justify-center rounded text-faint transition-colors hover:bg-raised hover:text-fg"
          >
            <ChevronUp size={11} />
          </button>
        ) : null}
        <SystemChip blockKey={blockKey} count={system} />
      </div>
      <div
        ref={scroller}
        onScroll={(e) => {
          const el = e.currentTarget;
          setHold(el.scrollHeight - el.scrollTop - el.clientHeight >= 24);
        }}
        className="max-h-[42vh] space-y-1 overflow-y-auto px-3 py-2"
      >
        <ProcessRows rows={rows} blockKey={blockKey} />
      </div>
    </div>
  );
}

// ThinkButton 是回合跑完之后留在对话里的那一颗：整条过程收成"思考过程 · N 条消息 ·
// M 次工具调用 · 4.2s"一行，点它才在右侧那一列展开完整链路，再点一次收回去 —— 开关，
// 不是单向的"查看"。被挤窄时截的是计数，不是"思考过程"这四个字。
function ThinkButton({ block, steps, tools, system }: { block: Turn; steps: number; tools: number; system: number }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  const chainOpen = useStore((s) => s.panel === "chain" && s.chainTurn === block.key);
  const dur = fmtDur(turnDuration(block));
  const counts = `${t("process.messages", { n: steps })} · ${t("process.tools", { n: tools })}${dur ? ` · ${dur}` : ""}`;
  return (
    <div className="my-1.5 flex min-w-0 items-center gap-1.5">
      <button
        onClick={() => openChain(block.key, "process")}
        aria-pressed={chainOpen}
        title={chainOpen ? t("common.collapse") : t("chain.open")}
        className={cn(
          "flex h-[30px] min-w-0 items-center gap-1.5 rounded-[10px] border px-2.5 text-left text-[11.5px] transition-colors",
          chainOpen
            ? "border-accent/50 bg-accent-soft text-fg"
            : "border-line/80 bg-surface/40 text-muted hover:border-line-strong hover:text-fg",
        )}
      >
        <ChevronRight size={11} className={cn("shrink-0 text-faint transition-transform", chainOpen && "rotate-90")} />
        <span className="shrink-0 font-medium">{t("reasoning.title")}</span>
        <span className="min-w-0 truncate font-mono text-[11px] text-faint">{counts}</span>
      </button>
      <SystemChip blockKey={block.key} count={system} />
    </div>
  );
}

// SystemChip 是系统消息在对话里留下的唯一痕迹：一颗"系统 N"小胶囊，点它直达
// 回合详情的「系统消息」tab。对话本身只讲实施思考与结论；压缩摘要、截断续写、
// 验证/复核注入的全文都在右侧那一格，不再挤占聊天区。
export function SystemChip({ blockKey, count }: { blockKey: string; count: number }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  const active = useStore((s) => s.panel === "chain" && s.chainTurn === blockKey && s.chainTab === "system");
  if (!count) return null;
  return (
    <button
      onClick={() => openChain(blockKey, "system")}
      aria-pressed={active}
      title={t("chain.tabSystem")}
      className={cn(
        // 高度与旁边那颗「思考过程」按钮钉成同一档（30px）：两颗并排时一高一矮，
        // 读起来像两个不相干的控件。
        "flex h-[30px] shrink-0 items-center gap-1 rounded-[10px] border px-2.5 text-[10.5px] transition-colors",
        active
          ? "border-accent/50 bg-accent-soft text-fg"
          : "border-line/80 bg-surface/40 text-faint hover:border-line-strong hover:text-muted",
      )}
    >
      <Info size={10} className="shrink-0" />
      <span>{t("chain.systemShort")}</span>
      <span className="font-mono">{count}</span>
    </button>
  );
}

// SystemNotices 是回合详情「系统消息」tab 的内容：这一轮里所有不"说话"的消息
// 按发生顺序平铺 —— 压缩摘要、截断续写、验证门与复核回退这类注入给模型的 [系统]
// 长文。对话里它们只是一颗小胶囊，这里给全文。
export function SystemNotices({ msgs, fill, roomy }: { msgs: Message[]; fill?: boolean; roomy?: boolean }) {
  return (
    // fill：回合详情「系统消息」tab 里铺满右侧整列。卡片跟着可用高度伸缩，正文不再被
    // max-h 截断 —— 长系统消息要能整段读完，容器自己滚。对话里不使用这个模式。
    // roomy：全屏那一支。整窗 800px 高的地方再让每条卡片各自 flex-1 + overflow，正文就被
    // 锁进一个滚动框里，看着「没铺开」——这里改成按内容自然高度摊开，由外层整段滚。
    <div className={fill && !roomy ? "flex h-full min-h-0 flex-col gap-2" : "space-y-2"}>
      {msgs.map((m) =>
        m.role === "compaction" ? (
          <CompactionCard key={m.id} msg={m} fill={fill} roomy={roomy} />
        ) : (
          <NoticeCard key={m.id} msg={m} fill={fill} roomy={roomy} />
        ),
      )}
    </div>
  );
}

function NoticeCard({ msg, fill, roomy }: { msg: Message; fill?: boolean; roomy?: boolean }) {
  const t = useStore((s) => s.t);
  const text = textOf(msg) || msg.error || "";
  if (!text) return null;

  // 认前缀而不是认整句：这些长文在 engine.go 里会随措辞改，能稳定读出来的只有开头那几个字
  const cancelled = isCancelError(text);
  const verify = text.startsWith("[系统] 本回合改动了");
  const review = text.startsWith("[系统] 复核智能体不认可");
  const reviewPass = text.startsWith("[系统] 复核智能体已通过");
  const label = cancelled
    ? t("notice.cancelled")
    : verify
      ? t("notice.verify")
      : reviewPass
        ? t("notice.reviewPass")
        : review
          ? t("notice.review")
          : t("notice.system");
  const Icon = cancelled ? Ban : verify || reviewPass ? ShieldCheck : review ? CircleAlert : Info;
  const tone = cancelled ? "text-warn" : verify ? "text-accent" : reviewPass ? "text-ok" : review ? "text-warn" : "text-faint";

  return (
    <div className={cn("anim-fade overflow-hidden rounded-[10px] border border-line bg-surface/60", fill && !roomy && "flex min-h-0 flex-1 flex-col")}>
      <div className="flex shrink-0 items-center gap-1.5 border-b border-line/60 px-2.5 py-1.5 text-[10.5px]">
        <Icon size={11} className={cn("shrink-0", tone)} />
        <span className={cn("font-medium", tone)}>{label}</span>
        <span className="ml-auto font-mono text-faint">{fmtWhen(msg.createdAt)}</span>
      </div>
      <div
        className={cn(
          "whitespace-pre-wrap break-words px-3 py-2 font-mono text-[11px] leading-relaxed text-muted",
          fill && !roomy ? "min-h-0 flex-1 overflow-y-auto" : roomy ? "" : "max-h-80 overflow-y-auto",
        )}
      >
        {text}
      </div>
    </div>
  );
}

function CompactionCard({ msg, fill, roomy }: { msg: Message; fill?: boolean; roomy?: boolean }) {
  const t = useStore((s) => s.t);
  return (
    <div className={cn("anim-fade overflow-hidden rounded-[10px] border border-line bg-surface/60", fill && !roomy && "flex min-h-0 flex-1 flex-col")}>
      <div className="flex shrink-0 items-center gap-1.5 border-b border-line/60 px-2.5 py-1.5 text-[10.5px] text-faint">
        <Minimize2 size={11} className="shrink-0" />
        <span className="font-medium text-muted">{t("usage.compacted", { n: msg.summaryOf || 0 })}</span>
        <span className="ml-auto font-mono">{fmtWhen(msg.createdAt)}</span>
      </div>
      <div className={cn("px-3 py-2", fill && !roomy ? "min-h-0 flex-1 overflow-y-auto" : roomy ? "" : "max-h-96 overflow-y-auto")}>
        <Markdown text={textOf(msg)} />
      </div>
    </div>
  );
}

function ErrorBox({ text }: { text: string }) {
  const lang = useStore((s) => s.lang);
  const t = useStore((s) => s.t);
  const { brief, detail } = shortError(text, lang);
  const [open, setOpen] = useState(false);
  return (
    <div className="rounded-[10px] border border-err/40 bg-err-soft px-3 py-2 text-[11.5px] leading-relaxed text-err">
      <div>{brief}</div>
      {detail ? (
        <>
          <button
            onClick={() => setOpen((v) => !v)}
            className="mt-1 flex items-center gap-1 text-[10.5px] text-err/70 transition-colors hover:text-err"
          >
            <ChevronRight size={11} className={cn("transition-transform", open && "rotate-90")} />
            {open ? t("common.collapse") : t("error.detail")}
          </button>
          {open ? (
            <pre className="mt-1.5 max-h-40 overflow-auto whitespace-pre-wrap break-all font-mono text-[10.5px] text-err/80">
              {detail}
            </pre>
          ) : null}
        </>
      ) : null}
    </div>
  );
}

function textOf(msg: Message): string {
  return (msg.parts || []).filter((p) => p && p.type === "text").map((p) => p.text || "").join("\n\n");
}

function PartView({ part, live, plain }: { part: Part; live: boolean; plain?: boolean }) {
  const t = useStore((s) => s.t);
  const openLightbox = useStore((s) => s.openLightbox);
  const [open, setOpen] = useState(false);
  // 图取不回来（字节被清理掉了，或那一份根本不是图）就退回文件名 chip：裂开的 <img>
  // 比一个名字更难读
  const [broken, setBroken] = useState(false);
  if (!part) return null;

  if (part.type === "reasoning") {
    if (!part.text) return null;
    const streaming = part.state === "streaming";
    return (
      <div className="my-2 overflow-hidden rounded-[10px] border border-line/80 bg-surface/40">
        <button
          onClick={() => setOpen((v) => !v)}
          className="flex w-full items-center gap-1.5 px-2.5 py-1.5 text-left text-[10.5px] text-faint transition-colors hover:text-muted"
        >
          <ChevronRight size={11} className={cn("transition-transform", (open || streaming) && "rotate-90")} />
          <span>{t("reasoning.title")}</span>
          {streaming ? <span className="ml-1 h-1 w-1 animate-pulse rounded-full bg-accent" /> : null}
        </button>
        {open || streaming ? (
          <div className="border-t border-line/60 px-3 py-2">
            <div className="whitespace-pre-wrap text-[12px] leading-relaxed text-muted">
              <span>
                {part.text}
                {streaming && live ? <i className="stream-ring" aria-hidden="true" /> : null}
              </span>
            </div>
          </div>
        ) : null}
      </div>
    );
  }

  if (part.type === "tool") {
    return <SubagentToolCard part={part} live={live} />;
  }

  if (part.type === "file") {
    const url = part.url || "";
    const isImage = (part.mime || "").startsWith("image/");
    if (isImage && url && !broken) {
      return (
        <button
          onClick={() => openLightbox(url, part.mime, part.text)}
          title={t("preview.clickToZoom")}
          className="my-2 inline-block cursor-zoom-in"
        >
          <img
            src={rawURL(url, part.mime)}
            alt={part.text || part.mime || ""}
            onError={() => setBroken(true)}
            className="max-h-64 rounded-[10px] border border-line object-contain transition-colors hover:border-line-strong"
          />
        </button>
      );
    }
    return (
      <div className="my-1.5 inline-flex items-center gap-1.5 rounded-lg border border-line bg-surface px-2 py-1 text-[11.5px] text-muted">
        <ImageIcon size={12} className="text-faint" />
        <span className="font-mono">{part.text || part.url}</span>
      </div>
    );
  }

  // text
  if (!part.text) {
    return live && part.state === "streaming" && !plain ? <ThinkingCaret /> : null;
  }
  if (plain) {
    return <div className="whitespace-pre-wrap break-words">{part.text}</div>;
  }
  const streaming = part.state === "streaming" && live;
  return (
    <div className="relative">
      <Markdown text={part.text} />
      {streaming ? <i className="stream-ring" aria-hidden="true" /> : null}
    </div>
  );
}

function SubagentToolCard({ part, live }: { part: Part; live: boolean }) {
  const subagents = useStore((s) => s.subagents);
  const callID = part.tool?.callID;
  // 一次 subagent 调用可能并行跑着几个孩子（tasks 数组），它们共享同一个
  // rootCallID，所以这里按归属收集成多条足迹，而不是取一条。
  const feeds = callID
    ? Object.values(subagents).filter((f) => f.rootCallID === callID)
    : undefined;
  if (!part.tool) return null;
  return <ToolCard tool={part.tool} live={live} feeds={feeds} />;
}

// ThinkingCaret 是"活着的证据"：回合在跑、一个字还没出来（或正文 part 刚立起来还在
// 攒首词）时，回答的位置放的是它。那颗圈和侧栏会话历史里"这条正在跑"是同一只 Loader——
// 从发出指令到开始出字，屏幕上自始至终是同一种转法。
function ThinkingCaret() {
  const t = useStore((s) => s.t);
  const messages = useStore((s) => s.messages);
  const a = currentActivity(messages);
  return (
    <div className="flex min-w-0 items-center gap-2 py-1 text-[12px] text-faint">
      <Spin className="text-accent"><Loader size={12} /></Spin>
      <span key={a.label} className="anim-fade min-w-0 truncate">
        {t(a.label, { tool: a.tool || "tool" })}
        {a.detail ? <span className="text-faint/70"> · {a.detail}</span> : null}
      </span>
    </div>
  );
}
