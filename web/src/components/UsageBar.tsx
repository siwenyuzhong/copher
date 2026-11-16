"use client";

import { ArrowUpDown, Gauge, Loader, Minimize2 } from "lucide-react";
import { cn, Pill } from "./ui";
import { fmtCost, fmtTokens } from "@/lib/format";
import { useStore } from "@/store/useStore";

export function UsageBar() {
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

  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-line bg-surface/70 px-3 py-1.5 text-[11.5px] backdrop-blur">
      <span className="flex items-center gap-1.5 font-mono text-muted">
        <ArrowUpDown size={12} className="text-faint" />
        <span title={t("usage.input")}>↑{fmtTokens(u.input)}</span>
        <span title={t("usage.output")} className="text-accent">
          ↓{fmtTokens(u.output)}
        </span>
        {u.cacheRead ? <span title={t("usage.cache")}>⟳{fmtTokens(u.cacheRead)}</span> : null}
      </span>

      <span className="font-mono text-muted" title={t("usage.cost")}>
        {fmtCost(u.cost)}
      </span>

      {window > 0 ? (
        <span className={cn("flex items-center gap-1.5 rounded-md border px-1.5 py-0.5 font-mono", tone)} title={t("usage.window", { used: fmtTokens(used), max: fmtTokens(window) })}>
          <Gauge size={11} />
          <span className="relative h-1 w-16 overflow-hidden rounded-full bg-sunken">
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
          <Loader size={10} className="anim-spin" />
          {t("usage.compacting")}
        </Pill>
      ) : (
        <button
          onClick={() => compact()}
          className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("usage.compacting")}
        >
          <Minimize2 size={10} />
          {t("usage.context")}
        </button>
      )}

      <span className="ml-auto font-mono text-faint">{current.model}</span>
    </div>
  );
}
