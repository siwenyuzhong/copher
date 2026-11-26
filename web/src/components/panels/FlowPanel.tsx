"use client";

import { useLayoutEffect, useMemo, useRef } from "react";
import { createPortal } from "react-dom";
import { CheckCircle2, Circle, Loader, Workflow, X } from "lucide-react";
import { EmptyState, cn, Spin } from "../ui";
import { FullscreenOverlay } from "../FullscreenPreview";
import { useStore, inflightList, type SubagentFeed } from "@/store/useStore";
import { FactoryFlow } from "./factory/FactoryFlow";

// FlowPanel 只画一件事：这一会话的任务清单现在走到哪一步了。图形层是一条 3D 打包流水线
// （factory/FactoryScene.ts）：在跑的任务=工人正在打包，完成=包裹上传送带过安检，阻塞=打盹。
//
// 它是纯读的一层：不碰 TaskStrip、不订阅也不退订任何事件、不改 store 的任何状态。会话里
// 计划怎么走由 todo/job/subagent 那些工具决定，这里只是把它们已经写好的东西换个画法。
// 关掉这一列不会让任何一条正在跑的任务停下半拍。
//
// 计数、状态与全屏按钮在 PanelHost 的标题行里（同一水平线），这一层只负责画面本身：
// 3D 场景贴满面板四边，委派的智能体以小卡浮在画面底部。

type Tier = "done" | "running" | "blocked" | "waiting" | "pending";

const TIER_STYLE: Record<Tier, { node: string; dot: React.ReactNode }> = {
  done: { node: "border-line bg-surface", dot: <CheckCircle2 size={13} className="text-ok" /> },
  running: { node: "border-accent/50 bg-accent-soft", dot: <Spin className="text-accent"><Loader size={13} /></Spin> },
  waiting: { node: "border-warn/50 bg-raised flow-breathe", dot: <Loader size={13} className="text-warn" /> },
  blocked: { node: "border-line bg-sunken", dot: <Circle size={13} className="text-faint" /> },
  pending: { node: "border-line bg-surface", dot: <Circle size={13} className="text-faint" /> },
};

function feedTier(feed: SubagentFeed): Tier {
  if (feed.waiting) return "waiting";
  if (feed.finished) return "done";
  return "running";
}

function feedDetail(feed: SubagentFeed, t: (k: any) => string): string {
  if (feed.waiting) {
    const kind = feed.waiting.kind === "permission" ? "agents.waitApproval" : "agents.waitQuestion";
    return `${t(kind)}${feed.waiting.summary ? ` · ${feed.waiting.summary.slice(0, 48)}` : ""}`;
  }
  if (feed.finished) return t("agents.done");
  const live = inflightList(feed);
  if (live.length) {
    const last = live[live.length - 1];
    return `${last.tool}${live.length > 1 ? ` +${live.length - 1}` : ""}`;
  }
  return feed.trail.length ? feed.trail[feed.trail.length - 1].slice(0, 48) : t("agents.working");
}

export function FlowPanel({ full, onToggleFull }: { full: boolean; onToggleFull: () => void }) {
  const t = useStore((s) => s.t);
  const tasks = useStore((s) => s.tasks);
  const current = useStore((s) => s.current);
  const subagents = useStore((s) => s.subagents);

  const running = current?.status === "running" || current?.status === "waiting";
  const doneN = tasks.filter((x) => x.status === "done").length;
  const feeds = useMemo(() => Object.values(subagents || {}), [subagents]);

  // 全屏不重播：3D 场景只挂载一次。画布放进一个自建的稳定容器，portal 的目标容器不变，
  // 全屏/退出只把容器在侧栏槽位与遮罩槽位之间搬家 —— React 不卸载 FactoryFlow，
  // 流水线进度、机器人与包裹位置原样延续，也避免侧栏+全屏双份渲染。
  const boxRef = useRef<HTMLDivElement | null>(null);
  if (!boxRef.current && typeof document !== "undefined") {
    const d = document.createElement("div");
    d.className = "flex min-h-0 flex-1 flex-col";
    boxRef.current = d;
  }
  const sideSlotRef = useRef<HTMLDivElement | null>(null);
  const fullSlotRef = useRef<HTMLDivElement | null>(null);
  const hasTasks = tasks.length > 0;
  useLayoutEffect(() => {
    const box = boxRef.current;
    if (!box || !hasTasks) return;
    const target = full ? fullSlotRef.current : sideSlotRef.current;
    if (target && box.parentElement !== target) target.appendChild(box);
  }, [full, hasTasks]);

  if (!tasks.length && !feeds.length) {
    return (
      <div className="p-3.5">
        <EmptyState icon={<Workflow size={22} className="text-line-strong" />} text={t("flow.empty")} />
      </div>
    );
  }

  return (
    <div className="anim-fade relative flex min-h-0 flex-1 flex-col">
      {hasTasks ? <div ref={sideSlotRef} className="flex min-h-0 flex-1 flex-col" /> : null}
      {hasTasks && boxRef.current
        ? createPortal(<FactoryFlow tasks={tasks} running={running} full={full} sid={current?.id ?? ""} />, boxRef.current)
        : null}

      {feeds.length ? (
        <div className="pointer-events-none absolute inset-x-0 bottom-0 z-10 space-y-1.5 bg-gradient-to-t from-canvas via-canvas/85 to-transparent px-3 pb-2.5 pt-8">
          <span className="text-[11px] font-medium uppercase tracking-wider text-faint">{t("flow.delegated")}</span>
          {feeds.map((f) => {
            const tier = feedTier(f);
            return (
              <div key={f.sessionID} className={cn("flow-node pointer-events-auto flex", TIER_STYLE[tier].node)} style={{ height: "auto" }}>
                <span className="flex w-full items-center gap-1.5">
                  {TIER_STYLE[tier].dot}
                  <span className="shrink-0 text-[11.5px] font-medium">{f.agent}</span>
                  <span className="truncate font-mono text-[10.5px] text-faint">{feedDetail(f, t)}</span>
                </span>
              </div>
            );
          })}
        </div>
      ) : null}

      {full ? (
        <FullscreenOverlay>
          <div className="flex shrink-0 items-center gap-2">
            <span className="text-[13px] font-medium">{t("flow.title")}</span>
            <span className="font-mono text-[11.5px] text-faint">{doneN}/{tasks.length}</span>
            {running ? (
              <span className="flex items-center gap-1 text-[11.5px] text-accent">
                <Spin><Loader size={11} /></Spin>
                {t("flow.running")}
              </span>
            ) : null}
            <button
              onClick={onToggleFull}
              className="ml-auto rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg"
              title={t("flow.exitFull")}
            >
              <X size={15} />
            </button>
          </div>
          <div ref={fullSlotRef} className="flex min-h-0 flex-1 flex-col" />
        </FullscreenOverlay>
      ) : null}
    </div>
  );
}
