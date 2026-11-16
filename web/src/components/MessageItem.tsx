"use client";

import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  Check,
  ChevronRight,
  CircleAlert,
  Copy,
  FileText,
  GitBranch,
  Image as ImageIcon,
  Info,
  Loader,
  Minimize2,
  ShieldCheck,
  User,
} from "lucide-react";
import { Markdown } from "./Markdown";
import { ToolCard } from "./ToolCard";
import { cn } from "./ui";
import { splitAttachments, type AttachmentChip } from "@/lib/attachments";
import { fmtDur, fmtWhen, shortRef } from "@/lib/format";
import { rawURL } from "@/lib/media";
import { ProcessRows } from "./ProcessRows";
import { liveRows } from "@/lib/process";
import { useStore } from "@/store/useStore";
import { splitTurn, stepsOf, turnDuration, turnText, type Turn, type TurnNode } from "@/lib/turns";
import type { Message, Part } from "@/lib/types";

export function UserRow({ msg }: { msg: Message }) {
  const lang = useStore((s) => s.lang);
  return (
    <div className="anim-rise group/msg relative my-4 flex flex-row-reverse gap-2.5">
      <div className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-lg border border-line bg-user text-muted" title="you">
        <User size={13} />
      </div>
      <div className="flex min-w-0 flex-1 flex-col items-end">
        <div className="mb-1 flex flex-row-reverse items-center gap-2 text-[10.5px] text-faint">
          <span className="font-medium text-muted">{lang === "zh" ? "你" : "You"}</span>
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
      </div>
    </div>
  );
}

// UserText is what the user's own message turns into: the sentence they typed, then
// one line per file they handed along. The body of an attachment went to the model and
// stays in the record, but pasting a whole document back at the person who uploaded it
// is not a reply, it is a wall of text.
function UserText({ text }: { text: string }) {
  const { text: rest, chips } = splitAttachments(text);
  return (
    <>
      {rest ? <div className="whitespace-pre-wrap break-words">{rest}</div> : null}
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

// TurnBlock 把一整个回合画成一条回复：一份头像与名字。回合还在跑的时候，思考、工具调用、
// 中间步骤的叙述按终端的样子打在对话里（LiveProcess），走完一步收一步；跑完了整列收成一颗
// "思考过程"按钮，完整的链路要到右侧那一列去看。外面始终留着最后那段回答。
export function TurnBlock({ block, running, isLast }: { block: Turn; running: boolean; isLast: boolean }) {
  const t = useStore((s) => s.t);
  const forkSession = useStore((s) => s.forkSession);
  const currentID = useStore((s) => s.currentID);
  const [copied, setCopied] = useState(false);

  const assistants = stepsOf(block);
  const head = assistants[0];
  const last = assistants[assistants.length - 1];
  const body = turnText(block);
  const { process, answer, stray, steps, tools } = splitTurn(block);

  if (!head) return <SystemChip blockKey={block.key} count={stray.length} />;

  const active = running && isLast;
  const errors = assistants.filter((m) => m.error);

  return (
    <div className="anim-rise group/msg relative my-4 flex gap-2.5">
      <div className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-[6px]" title={head.agent}>
        <img src="/icon.svg" alt="Copher" className="h-full w-full" />
      </div>

      <div className="min-w-0 flex-1">
        <div className="mb-1 flex items-center gap-2 text-[10.5px] text-faint">
          <span className="font-medium text-muted">{head.agent || "assistant"}</span>
          {head.model ? <span className="font-mono">{shortRef(head.model)}</span> : null}
          <span className="opacity-0 transition-opacity group-hover/msg:opacity-100">{fmtWhen(head.createdAt)}</span>
        </div>

        <div className="w-full space-y-1">
          {active ? (
            <LiveProcess nodes={process} blockKey={block.key} tools={tools} system={stray.length} />
          ) : process.length ? (
            <ThinkButton block={block} steps={steps} tools={tools} system={stray.length} />
          ) : stray.length ? (
            <div className="my-1.5">
              <SystemChip blockKey={block.key} count={stray.length} />
            </div>
          ) : null}
          {answer.map((n, i) => (
            <PartView key={n.key} part={n.part} live={active && i === answer.length - 1} />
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
          {currentID ? (
            <button
              onClick={() => forkSession(currentID, last.id)}
              className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
            >
              <GitBranch size={11} />
              {t("session.forkFrom")}
            </button>
          ) : null}
        </div>
      </div>
    </div>
  );
}

// ProcessTimeline 是一回合的过程：思考块、工具调用、中间步骤的叙述，按它们发生的顺序
// 自上而下平铺。谁展开谁收起不在这里写 —— PartView 的思考块只在正在流时打开，ToolCard
// 走完一步自己收起，所以 live 的跑动中天然只有最新那步是开的，不 live 的链路面板里全是
// "点了才看"的一行。
export function ProcessTimeline({ nodes, live }: { nodes: TurnNode[]; live: boolean }) {
  const out: ReactNode[] = [];
  let prev: Message | null = null;
  for (const n of nodes) {
    // 批准计划会让 engine.go 中途换 persona，只在 agent/model 真的变了的地方补一行小标签
    if (prev && n.msg !== prev && (n.msg.agent !== prev.agent || n.msg.model !== prev.model)) {
      out.push(
        <div key={`rebind-${n.msg.id}`} className="flex items-center gap-1.5 text-[10.5px] text-faint">
          <span>↳</span>
          <span className="font-medium text-muted">{n.msg.agent || "assistant"}</span>
          {n.msg.model ? <span className="font-mono">{shortRef(n.msg.model)}</span> : null}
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
// 看前面的时候不被拽回来。顶上一行是按钮：点开右侧那一列，默认落在「结论」。
//
// 行的渲染归 ProcessRows，和右侧链路面板共用一份：对话里这一列裁掉的只是输出行数和
// 过长正文，右侧那一列给完整的一份 —— 内容和顺序因此是同一套，不是两种讲法。
function LiveProcess({ nodes, blockKey, tools, system }: { nodes: TurnNode[]; blockKey: string; tools: number; system: number }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  const chainOpen = useStore((s) => s.panel === "chain" && s.chainTurn === blockKey);
  const hold = useStore((s) => s.scrollHold);
  const setHold = useStore((s) => s.setScrollHold);
  const scroller = useRef<HTMLDivElement>(null);

  const rows = liveRows(nodes);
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
          onClick={() => openChain(blockKey, "answer")}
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
//
// 点开落在「结论」而不是「思考过程」：跑完之后再点这颗，人十有八九是想把那一段回复
// 看大一点（小屏上气泡里的正文挤），而不是重看一遍过程 —— 过程就在旁边第二个 tab。
function ThinkButton({ block, steps, tools, system }: { block: Turn; steps: number; tools: number; system: number }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  const chainOpen = useStore((s) => s.panel === "chain" && s.chainTurn === block.key);
  const dur = fmtDur(turnDuration(block));
  const counts = `${t("process.messages", { n: steps })} · ${t("process.tools", { n: tools })}${dur ? ` · ${dur}` : ""}`;
  return (
    <div className="my-1.5 flex min-w-0 items-center gap-1.5">
      <button
        onClick={() => openChain(block.key, "answer")}
        aria-pressed={chainOpen}
        title={chainOpen ? t("common.collapse") : t("chain.open")}
        className={cn(
          "flex min-w-0 items-center gap-1.5 rounded-[10px] border px-2.5 py-1.5 text-left text-[11.5px] transition-colors",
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
        "flex shrink-0 items-center gap-1 rounded-full border px-2 py-0.5 text-[10.5px] transition-colors",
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
export function SystemNotices({ msgs }: { msgs: Message[] }) {
  return (
    <div className="space-y-2">
      {msgs.map((m) => (m.role === "compaction" ? <CompactionCard key={m.id} msg={m} /> : <NoticeCard key={m.id} msg={m} />))}
    </div>
  );
}

function NoticeCard({ msg }: { msg: Message }) {
  const t = useStore((s) => s.t);
  const text = textOf(msg) || msg.error || "";
  if (!text) return null;

  // 认前缀而不是认整句：这些长文在 engine.go 里会随措辞改，能稳定读出来的只有开头那几个字
  const verify = text.startsWith("[系统] 本回合改动了");
  const review = text.startsWith("[系统] 复核智能体不认可");
  const reviewPass = text.startsWith("[系统] 复核智能体已通过");
  const label = verify ? t("notice.verify") : reviewPass ? t("notice.reviewPass") : review ? t("notice.review") : t("notice.system");
  const Icon = verify || reviewPass ? ShieldCheck : review ? CircleAlert : Info;
  const tone = verify ? "text-accent" : reviewPass ? "text-ok" : review ? "text-warn" : "text-faint";

  return (
    <div className="anim-fade overflow-hidden rounded-[10px] border border-line bg-surface/60">
      <div className="flex items-center gap-1.5 border-b border-line/60 px-2.5 py-1.5 text-[10.5px]">
        <Icon size={11} className={cn("shrink-0", tone)} />
        <span className={cn("font-medium", tone)}>{label}</span>
        <span className="ml-auto font-mono text-faint">{fmtWhen(msg.createdAt)}</span>
      </div>
      <div className="max-h-80 overflow-y-auto whitespace-pre-wrap break-words px-3 py-2 font-mono text-[11px] leading-relaxed text-muted">
        {text}
      </div>
    </div>
  );
}

function CompactionCard({ msg }: { msg: Message }) {
  const t = useStore((s) => s.t);
  return (
    <div className="anim-fade overflow-hidden rounded-[10px] border border-line bg-surface/60">
      <div className="flex items-center gap-1.5 border-b border-line/60 px-2.5 py-1.5 text-[10.5px] text-faint">
        <Minimize2 size={11} className="shrink-0" />
        <span className="font-medium text-muted">{t("usage.compacted", { n: msg.summaryOf || 0 })}</span>
        <span className="ml-auto font-mono">{fmtWhen(msg.createdAt)}</span>
      </div>
      <div className="max-h-96 overflow-y-auto px-3 py-2">
        <Markdown text={textOf(msg)} />
      </div>
    </div>
  );
}

function ErrorBox({ text }: { text: string }) {
  return <div className="rounded-[10px] border border-err/40 bg-err-soft px-3 py-2 font-mono text-[11.5px] text-err">{text}</div>;
}

function textOf(msg: Message): string {
  return (msg.parts || []).filter((p) => p && p.type === "text").map((p) => p.text || "").join("\n\n");
}

function PartView({ part, live, plain }: { part: Part; live: boolean; plain?: boolean }) {
  const t = useStore((s) => s.t);
  const openPreview = useStore((s) => s.openPreview);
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
            <div className="whitespace-pre-wrap text-[12px] leading-relaxed text-muted italic">
              <span className={streaming && live ? "stream-caret" : undefined}>{part.text}</span>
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
          onClick={() => openPreview(url, part.mime)}
          title={t("preview.openInPanel")}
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
      {streaming ? <span className="stream-caret" /> : null}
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
  return (
    <div className="flex items-center gap-2 py-1 text-[12px] text-faint">
      <Loader size={12} className="anim-spin shrink-0 text-accent" />
      <span className="anim-fade">…</span>
    </div>
  );
}
