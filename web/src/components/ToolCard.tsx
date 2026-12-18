"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import {
  ChevronDown,
  CircleAlert,
  Check,
  Clock,
  Loader,
  Square,
  SquareTerminal,
} from "lucide-react";
import { btnGhost, cn, Pill, Spin } from "./ui";
import { TerminalHostBadge } from "./TerminalHostBadge";
import { hostOf, iconFor, summarize, toolFilePath } from "@/lib/process";
import { fmtDur, fmtWhen } from "@/lib/format";
import { isDesktopNative } from "@/lib/desktop";
import { botForAgent, groupDialogFor } from "@/lib/workgroup";
import { BotBrandIcon, hasBotBrandIcon } from "./panels/BotBrandIcon";
import { useStore, inflightList, type SubagentFeed } from "@/store/useStore";
import type { TerminalRef, ToolPartState } from "@/lib/types";
import { liveTool } from "@/lib/stream";

function argsOf(tool: ToolPartState): string {
  if (tool.input && Object.keys(tool.input).length) {
    try {
      return JSON.stringify(tool.input, null, 2);
    } catch {}
  }
  if (!tool.rawInput) return "";
  // 流式途中 rawInput 是残缺 JSON：原样铺开，别硬 parse
  try {
    return JSON.stringify(JSON.parse(tool.rawInput), null, 2);
  } catch {
    return tool.rawInput;
  }
}

// 卡片上那一行终端指向：只有关着桌面壳才点得动（浏览器里服务端不注册终端路由），
// 所以在浏览器里退成一行字，而不是一个点了只会说"没有开放"的按钮。
function TerminalJump({ term, compact }: { term: TerminalRef; compact?: boolean }) {
  const t = useStore((s) => s.t);
  const focusTerminal = useStore((s) => s.focusTerminal);
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);
  const go = () =>
    focusTerminal({ id: term.terminalID, scope: term.scope, cursor: term.offsetStart });

  if (!desktop) {
    return (
      <span className="min-w-0 truncate font-mono text-[11px] text-faint" title={term.terminalID}>
        {t("terminal.joined", { id: term.terminalID })}
      </span>
    );
  }
  return (
    <button
      onClick={(e) => {
        e.stopPropagation();
        go();
      }}
      className={cn(btnGhost, "shrink-0 border border-line px-1.5 py-0.5 text-[11px]")}
      title={t("terminal.openIn")}
    >
      <SquareTerminal size={11} />
      {compact ? null : t("terminal.openIn")}
    </button>
  );
}

export function ToolCard({ tool, live, feeds }: { tool: ToolPartState; live?: boolean; feeds?: SubagentFeed[] }) {
  const t = useStore((s) => s.t);
  const openPreview = useStore((s) => s.openPreview);
  const openSession = useStore((s) => s.openSession);
  const killTool = useStore((s) => s.killTool);
  const workdir = useStore((s) => s.current?.location || "");
  // 群任务的会话 id：subagent 的孩子区块要按它查出是群里哪个 Bot 在干活，
  // 好把标题画成那个 Bot 的图标。不在群里（普通会话）时为 null，标题照旧是文字。
  const sessionID = useStore((s) => s.currentID);
  // queued 属于 active：参数已经写完了，卡片该展开给人看它接下来要做什么。它
  // 只是还没轮到执行，不是还没说清楚要做的事。
  const active = liveTool(tool.state);
  const [open, setOpen] = useState(false);
  const [autoOpen, setAutoOpen] = useState(active);
  // 参数生成阶段默认展开（看得见打字），落地后自动收起，减少长会话的噪音
  useEffect(() => {
    if (active && !autoOpen) setAutoOpen(true);
    if (!active && autoOpen) {
      setOpen(false);
      setAutoOpen(false);
    }
  }, [active, autoOpen]);

  const shown = open || autoOpen;
  const Icon = iconFor(tool.name);
  const args = argsOf(tool);
  const filePath = toolFilePath(tool, workdir);
  const term = tool.terminal;
  const host = hostOf(tool);
  const output = tool.output || "";
  const duration = useMemo(() => {
    if (!tool.startedAt || !tool.endedAt) return "";
    return fmtDur(new Date(tool.endedAt).getTime() - new Date(tool.startedAt).getTime());
  }, [tool.startedAt, tool.endedAt]);

  const stateTone =
    tool.state === "error" ? "err" : tool.state === "done" ? "ok" : "accent";
  const stateText =
    tool.state === "streaming"
      ? t("tool.streaming")
      : tool.state === "queued"
        ? t("tool.queued")
        : tool.state === "running"
          ? t("tool.running")
          : tool.state === "done"
            ? t("tool.done")
            : tool.state === "error"
              ? t("tool.errorState")
              : tool.state;

  const scrollRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (shown && scrollRef.current) scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
  }, [shown, args, output]);

  return (
    <div
      className={cn(
        "relative my-2 overflow-hidden rounded-[10px] border bg-sunken transition-colors",
        tool.state === "error" ? "border-err/50" : active ? "border-accent/50" : "border-line-strong",
      )}
    >
      {/* 状态左轨。用绝对定位的小条而不是 border-l-*：`border-accent/40` 这类全边
          颜色和 `border-l-accent` 这种单边颜色同时存在时，谁赢取决于 Tailwind 生成
          顺序，读起来就变成运气 */}
      <span className={cn("absolute inset-y-0 left-0 w-[3px]", active ? "bg-accent" : tool.state === "error" ? "bg-err" : tool.state === "done" ? "bg-ok/50" : "bg-line-strong")} />
      <button
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center gap-2 py-1.5 pl-3.5 pr-2.5 text-left transition-colors hover:bg-raised/70"
      >
        <Icon size={13} className={cn("shrink-0", active ? "text-accent" : tool.state === "error" ? "text-err" : "text-faint")} />
        <span className="shrink-0 font-mono text-[12px] font-medium text-fg">{tool.name}</span>
        {tool.name === "subagent" && tool.subagents && tool.subagents.length ? (
          <span className="shrink-0 rounded border border-accent/40 bg-accent-soft px-1 text-[10px] text-accent">
            {t("subagent.spawned")} {tool.subagents.length}
          </span>
        ) : null}
        {/* 这一条命令是往哪台机器上打的：徽标放在名字边上，因为它是这句话的主语，
            不是展开之后才该看见的细节 */}
        {host ? (
          <TerminalHostBadge host={host} state={term?.state} remoteSession={term?.remoteSession} className="shrink-0" />
        ) : null}
        {filePath ? (
          // 生成/改写的文件名点开就是右侧预览：历史会话回看时，这是找回产物的主路
          <span
            role="link"
            tabIndex={0}
            title={filePath}
            onClick={(e) => {
              e.stopPropagation();
              openPreview(filePath);
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter" || e.key === " ") {
                e.preventDefault();
                e.stopPropagation();
                openPreview(filePath);
              }
            }}
            className="min-w-0 flex-1 truncate font-mono text-[11.5px] text-accent underline decoration-accent/30 underline-offset-2 hover:decoration-accent"
          >
            {summarize(tool)}
          </span>
        ) : summarize(tool) ? (
          <span className="min-w-0 flex-1 truncate font-mono text-[11.5px] text-faint">{summarize(tool)}</span>
        ) : (
          <span className="min-w-0 flex-1" />
        )}
        {tool.state === "running" ? (
          // 执行中的每一步自带结束按钮：输入框那头的停会带走整个回合，这一只
          // 只掐这一条 —— 模型读到"ended by user"，对话继续。参数还在生成的
          // 没有东西可掐，留转圈。
          <button
            onClick={(e) => {
              e.stopPropagation();
              void killTool(tool.callID);
            }}
            title={t("tool.kill")}
            className="shrink-0 p-0.5 text-faint transition-colors hover:text-err"
          >
            <Square size={11} className="fill-current" />
          </button>
        ) : tool.state === "queued" ? (
          // 排队的那条不转。转圈是"这一步正在发生在这个调用身上"的唯一证据，
          // 把它花在等待上，用户就会去怪那个只是排在后面的工具。沙漏说"它在等"，
          // 而静止的方向盘只会被读成一只坏掉的转圈。
          <Clock size={12} className="shrink-0 text-faint" />
        ) : active ? (
          <Spin className="text-accent"><Loader size={12} /></Spin>
        ) : tool.state === "error" ? (
          <CircleAlert size={12} className="shrink-0 text-err" />
        ) : (
          <Check size={12} className="shrink-0 text-ok" />
        )}
        {duration ? (
          <span className="hidden shrink-0 items-center gap-0.5 text-[11px] text-faint sm:flex">
            <Clock size={10} />
            {duration}
          </span>
        ) : null}
        {term ? <TerminalJump term={term} compact /> : null}
        <Pill tone={stateTone as any} className="shrink-0">
          {stateText}
        </Pill>
        <ChevronDown size={13} className={cn("shrink-0 text-faint transition-transform", shown ? "rotate-180" : "")} />
      </button>

      {shown ? (
        <div ref={scrollRef} className="max-h-[420px] overflow-y-auto border-t border-line-strong/60 bg-raised/70">
          {feeds && feeds.length ? (
            <div className="divide-y divide-line/60">
              {feeds.map((feed) => {
                // 孩子是谁：群任务里能对上成员就用那个 Bot 的品牌图标，对不上
                // （Copher 自己起的子任务）保留原来的文字标题。
                const botId = botForAgent(sessionID, feed.agent);
                const member = groupDialogFor(sessionID)?.members.find((m) => m.botId === botId);
                const who = member?.name || botId || feed.agent;
                return (
                <Section
                  key={feed.sessionID}
                  label={t("subagent.title", { agent: who })}
                  icon={hasBotBrandIcon(botId) ? <BotBrandIcon id={botId!} size={12} /> : null}
                >
                  <div className="space-y-1 px-3 pb-2">
                    {feed.trail.map((line, i) => (
                      <div key={i} className="flex items-center gap-1.5 font-mono text-[11px] text-muted">
                        <span className="h-1 w-1 shrink-0 rounded-full bg-faint" />
                        <span className="truncate">{line}</span>
                      </div>
                    ))}
                    {inflightList(feed).map((c) => (
                      <div
                        key={c.callID}
                        // 每一个 in-flight 各自一行、各自按状态上色：孩子在同一批里
                        // 并发三个调用时，屏幕上就该同时看见三条，排队的那条不脉冲。
                        className={cn(
                          "flex items-center gap-1.5 font-mono text-[11px]",
                          c.state === "running" ? "text-accent" : "text-muted",
                        )}
                      >
                        <span
                          className={cn(
                            "h-1 w-1 shrink-0 rounded-full",
                            c.state === "running" ? "animate-pulse bg-accent" : "bg-faint",
                          )}
                        />
                        <span className="truncate">
                          {c.tool}
                          {c.args ? ` ${c.args.replace(/\s+/g, " ").slice(0, 80)}` : ""}…
                          {c.state === "queued" ? ` · ${t("tool.queued")}` : null}
                          {c.state === "streaming" ? ` · ${t("tool.streaming")}` : null}
                        </span>
                      </div>
                    ))}
                    {feed.reasoning ? (
                      <pre className="!m-0 mt-1 max-h-[160px] overflow-auto whitespace-pre-wrap break-words font-mono text-[11.5px] leading-[1.5] text-faint">
                        {feed.reasoning}
                      </pre>
                    ) : null}
                    {feed.text ? (
                      <pre className="!m-0 mt-1 max-h-[160px] overflow-auto whitespace-pre-wrap break-words font-mono text-[11.5px] leading-[1.5] text-faint">
                        {feed.text}
                        {live && active ? <i className="stream-ring" aria-hidden="true" /> : null}
                      </pre>
                    ) : null}
                    {!feed.trail.length && !inflightList(feed).length && !feed.text ? (
                      <div className="font-mono text-[11px] text-faint">{t("tool.running")}</div>
                    ) : null}
                  </div>
                </Section>
                );
              })}
            </div>
          ) : null}
          {tool.subagents && tool.subagents.length ? (
            <Section label={t("subagent.section")}>
              <div className="flex flex-wrap gap-1.5 px-3 pb-2">
                {tool.subagents.map((ref) => {
                  if (!ref.sessionID) return null;
                  // 同样是群里的 Bot 就带图标，一个按钮一眼能看出是谁的活。
                  const refBot = botForAgent(sessionID, ref.agent);
                  return (
                    <button
                      key={ref.sessionID}
                      onClick={(e) => {
                        e.stopPropagation();
                        void openSession(ref.sessionID);
                      }}
                      title={t("agents.gotoAnswer")}
                      className={cn(btnGhost, "flex items-center gap-1 border border-line px-1.5 py-0.5 text-[11px]")}
                    >
                      {refBot ? <BotBrandIcon id={refBot} size={11} /> : null}
                      {ref.agent || t("subagent.title", { agent: "?" })} · {t("subagent.open")}
                    </button>
                  );
                })}
              </div>
            </Section>
          ) : null}
          {args ? (
            <Section label={t("tool.input")}>
              <pre className="!m-0 whitespace-pre-wrap break-words px-3 pb-2 font-mono text-[11.5px] leading-[1.5] text-muted">
                {args}
              </pre>
            </Section>
          ) : null}
          {output ? (
            <Section label={t("tool.output")}>
              <pre className="!m-0 max-h-[260px] overflow-auto whitespace-pre-wrap break-words px-3 pb-2 font-mono text-[11.5px] leading-[1.5] text-muted">
                {output.length > 20000 ? output.slice(0, 20000) + "\n…" : output}
              </pre>
            </Section>
          ) : null}
          {term ? (
            <Section label={t("terminal.section")}>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 pb-2 font-mono text-[11px] text-muted">
                <span className="min-w-0 truncate" title={term.terminalID}>
                  {t("terminal.id", { id: term.terminalID })}
                </span>
                {term.host ? <span>{term.host}</span> : null}
                {term.remoteSession ? (
                  <span title={t("terminal.tmuxHint", { session: term.remoteSession })}>
                    tmux · {term.remoteSession}
                  </span>
                ) : null}
                <span>
                  {t("terminal.range", { from: term.offsetStart, to: term.offsetEnd })}
                </span>
                {term.startedAt ? <span>{fmtWhen(term.startedAt)}</span> : null}
                <TerminalJump term={term} />
              </div>
            </Section>
          ) : null}
          {tool.error ? (
            <Section label={t("tool.error")}>
              <pre className="!m-0 whitespace-pre-wrap break-words px-3 pb-2 font-mono text-[11.5px] leading-[1.5] text-err">
                {tool.error}
              </pre>
            </Section>
          ) : null}
          {!args && !output && !tool.error && !(feeds && feeds.length) ? (
            <div className="px-3 py-2 text-[11.5px] text-faint">{stateText}</div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function Section({ label, icon, children }: { label: React.ReactNode; icon?: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="pt-1.5">
      <div className="flex items-center gap-1.5 px-3 pb-0.5 text-[10.5px] font-medium uppercase tracking-wider text-faint">
        {icon}
        <span>{label}</span>
      </div>
      {children}
    </div>
  );
}
