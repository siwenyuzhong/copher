"use client";

import { ArrowUpDown, Gauge, Loader, Minimize2 } from "lucide-react";
import { cn, Pill, Spin } from "./ui";
import { compactionPct, fmtCost, fmtTokens } from "@/lib/format";
import { useStore } from "@/store/useStore";

export function UsageBar({ inline = false }: { inline?: boolean }) {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const models = useStore((s) => s.models);
  const compaction = useStore((s) => s.compaction);
  const compact = useStore((s) => s.compact);

  if (!current) return null;
  const u = current.usage || ({} as NonNullable<typeof current.usage>);
  const spec = models.find((m) => m.ref === current.model);
  const window = spec?.context || compaction.last?.window || 0;
  const used = u.contextTokens || 0;
  const pct = window > 0 ? Math.min(100, (used / window) * 100) : 0;
  const tone = pct > 85 ? "border-err/40 text-err" : pct > 65 ? "border-warn/40 text-warn" : "border-line text-muted";

  const content = (
    <>
      <span className={cn("flex items-center font-mono text-muted", inline ? "gap-0.5 lg:gap-1" : "gap-1.5")}>
        <ArrowUpDown size={inline ? 10 : 12} className={cn("text-faint", inline && "hidden lg:block")} />
        <span title={t("usage.input")}>↑{fmtTokens(u.input)}</span>
        <span title={t("usage.output")} className="text-accent">
          ↓{fmtTokens(u.output)}
        </span>
        {u.cacheRead ? <span title={t("usage.cache")} className={cn(inline && "hidden lg:inline")}>⟳{fmtTokens(u.cacheRead)}</span> : null}
      </span>

      <span className="font-mono text-muted" title={t("usage.cost")}>
        {fmtCost(u.cost)}
      </span>

      {window > 0 ? (
        <span className={cn("flex items-center rounded-md border font-mono", inline ? "gap-1 px-1 py-0" : "gap-1.5 px-1.5 py-0.5", tone)} title={t("usage.window", { used: fmtTokens(used), max: fmtTokens(window) })}>
          <Gauge size={inline ? 10 : 11} />
          <span className={cn("relative h-1 overflow-hidden rounded-full bg-sunken", inline ? "hidden w-6 lg:block lg:w-8" : "w-16")}>
            <span
              className="absolute inset-y-0 left-0 rounded-full bg-current transition-[width] duration-300"
              style={{ width: `${pct}%` }}
            />
          </span>
          <span>{Math.round(pct)}%</span>
        </span>
      ) : null}

      {compaction.active ? (
        <Pill tone="accent">
          <Spin><Loader size={10} /></Spin>
          {t("usage.compacting")}
          {compactionPct(compaction.received) !== null ? ` ${compactionPct(compaction.received)}%` : ""}
        </Pill>
      ) : (
        <button
          onClick={() => compact()}
          className={cn("flex items-center gap-1 rounded-md text-faint transition-colors hover:bg-raised hover:text-fg", inline ? "px-0.5 py-0 text-[10px] lg:px-1 lg:text-[10.5px]" : "px-1.5 py-0.5 text-[11px]")}
          title={t("usage.compacting")}
          aria-label={t("usage.context")}
        >
          <Minimize2 size={10} />
          {/* 移动端底部那条本就只在 md 以下出现，文字一挤出就换行；这里只留图标，
              宽屏的 inline 版照旧在 lg 以上带文字。 */}
          {inline ? <span className="hidden lg:inline">{t("usage.context")}</span> : null}
        </button>
      )}
    </>
  );

  if (inline) {
    return (
      <div className="hidden min-w-0 shrink-0 items-center gap-1 text-[10px] md:flex lg:gap-1.5 lg:text-[10.5px]">
        {content}
      </div>
    );
  }

  return (
    // 用量条同样是文档流里的条，不是浮层：背后只有纯色，模糊没有视觉收益，
    // 却要 WebKit 每帧取一次背景快照，长会话切换时的卡顿与那一瞬的模糊都算在它头上。
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-line bg-surface/70 px-3 py-1.5 text-[11.5px]">
      {content}
    </div>
  );
}
