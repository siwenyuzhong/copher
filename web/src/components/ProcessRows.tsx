"use client";

import { memo, useRef, type ReactNode } from "react";
import { Loader, Square } from "lucide-react";
import { cn, Spin } from "./ui";
import type { LiveRow } from "@/lib/process";
import { useStore } from "@/store/useStore";

const ReasoningLine = memo(function ReasoningLine({ text }: { text: string }) {
  return (
    <div className="flex min-w-0 gap-1.5">
      <span className="shrink-0 text-line-strong">│</span>
      <span className="min-w-0 flex-1 whitespace-pre-wrap break-words text-muted">{text}</span>
    </div>
  );
});

function ReasoningLines({ text }: { text: string }) {
  const cache = useRef<{ source: string; lines: string[]; pending: string }>({ source: "", lines: [], pending: "" });
  const state = cache.current;
  if (!text.startsWith(state.source)) {
    state.source = "";
    state.lines = [];
    state.pending = "";
  }
  const pieces = text.slice(state.source.length).split("\n");
  let pending = state.pending + pieces[0];
  for (let i = 1; i < pieces.length; i++) {
    const line = pending.trim();
    if (line) state.lines.push(line);
    pending = pieces[i];
  }
  state.source = text;
  state.pending = pending;
  const current = pending.trim();
  return (
    <>
      {state.lines.map((line, i) => <ReasoningLine key={i} text={line} />)}
      {current ? <ReasoningLine text={current} /> : null}
    </>
  );
}

function ToolRow({ row }: { row: LiveRow }) {
  const t = useStore((s) => s.t);
  const killTool = useStore((s) => s.killTool);
  const busy = row.state === "running" || row.state === "streaming";
  const waiting = row.state === "queued";
  const tone = row.state === "error" ? "text-err" : busy ? "text-warn" : waiting ? "text-muted" : "text-accent";
  return (
    <div className="flex min-w-0 items-start gap-1.5">
      {busy ? <Spin className="mt-1 text-accent"><Loader size={12} /></Spin> : <span className={cn("shrink-0", tone)}>▪</span>}
      <span className={cn("min-w-0 flex-1 break-words", tone)}>{row.text}</span>
      {row.state === "running" && row.callID ? (
        <button
          onClick={() => void killTool(row.callID as string)}
          title={t("tool.kill")}
          className="shrink-0 p-0.5 text-faint transition-colors hover:text-err"
        >
          <Square size={10} className="fill-current" />
        </button>
      ) : null}
    </div>
  );
}

function MoreLines({ count, blockKey }: { count: number; blockKey: string }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  return (
    <div className="flex min-w-0 gap-1.5">
      <span className="shrink-0 invisible">└</span>
      <button
        onClick={() => openChain(blockKey, "process")}
        className="min-w-0 flex-1 text-left text-faint transition-colors hover:text-accent"
        title={t("chain.open")}
      >
        {t("process.moreLines", { n: count })}
      </button>
    </div>
  );
}

function OutputRow({ row, blockKey }: { row: LiveRow; blockKey: string }) {
  return (
    <>
      <div className="flex min-w-0 gap-1.5">
        <span className="shrink-0 text-line-strong">└</span>
        <span className={cn("min-w-0 flex-1 whitespace-pre-wrap break-words text-faint", row.state === "error" && "text-err")}>
          {row.text}
        </span>
      </div>
      {row.hidden ? <MoreLines count={row.hidden} blockKey={blockKey} /> : null}
    </>
  );
}

const ProcessRow = memo(function ProcessRow({ row, blockKey }: { row: LiveRow; blockKey: string }) {
  if (row.kind === "tool") return <ToolRow row={row} />;
  if (row.kind === "out") return <OutputRow row={row} blockKey={blockKey} />;
  if (row.kind === "say") return <div className="whitespace-pre-wrap break-words text-fg">{row.text}</div>;
  return <ReasoningLines text={row.text} />;
}, (a, b) =>
  a.blockKey === b.blockKey &&
  a.row.kind === b.row.kind &&
  a.row.text === b.row.text &&
  a.row.state === b.row.state &&
  a.row.hidden === b.row.hidden &&
  a.row.callID === b.row.callID,
);

export function ProcessRows({ rows, blockKey }: { rows: LiveRow[]; blockKey: string }) {
  const t = useStore((s) => s.t);
  const out: ReactNode[] = [];
  let prev = "";
  rows.forEach((r, i) => {
    if (r.kind === "think" && prev !== "think" && prev !== "") {
      out.push(
        <div key={`head-${i}`} className="text-[10.5px] text-faint">
          {t("reasoning.title")}
        </div>,
      );
    }
    prev = r.kind;
    out.push(<ProcessRow key={i} row={r} blockKey={blockKey} />);
  });
  return <>{out}</>;
}
