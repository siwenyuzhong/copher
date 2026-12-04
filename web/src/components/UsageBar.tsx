"use client";

import { useEffect, useRef, useState } from "react";
import { ArrowUpDown, Banknote, Gauge, Loader, Minimize2, X } from "lucide-react";
import { cn, Pill, Spin } from "./ui";
import { compactionPct, fmtCost, fmtTokens } from "@/lib/format";
import { useStore } from "@/store/useStore";

export function UsageBar({ inline = false }: { inline?: boolean }) {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const models = useStore((s) => s.models);
  const compaction = useStore((s) => s.compaction);
  const compact = useStore((s) => s.compact);
  const [usageOpen, setUsageOpen] = useState(false);
  const usageRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => setUsageOpen(false), [current?.id]);

  useEffect(() => {
    if (!usageOpen) return;
    const onDown = (e: MouseEvent) => {
      if (usageRef.current && !usageRef.current.contains(e.target as Node)) setUsageOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [usageOpen]);

  if (!current) return null;
  const u = current.usage || ({} as NonNullable<typeof current.usage>);
  const spec = models.find((m) => m.ref === current.model);
  const window = spec?.context || compaction.last?.window || 0;
  const used = u.contextTokens || 0;
  const pct = window > 0 ? Math.min(100, (used / window) * 100) : 0;
  // 颜色与边框分开：inline 版（输入框行）不要那圈边线，只借它的颜色表达告警等级。
  const toneColor = pct > 85 ? "text-err" : pct > 65 ? "text-warn" : "text-muted";
  const toneBorder = pct > 85 ? "border-err/40" : pct > 65 ? "border-warn/40" : "border-line";
  const usageRows = [
    { key: "input", label: t("usage.input"), value: fmtTokens(u.input) },
    { key: "output", label: t("usage.output"), value: fmtTokens(u.output) },
    { key: "cache", label: t("usage.cache"), value: fmtTokens(u.cacheRead) },
    { key: "cost", label: t("usage.cost"), value: fmtCost(u.cost) },
  ];

  const usagePopup = usageOpen ? (
    <div className="anim-rise absolute bottom-full right-0 z-50 mb-2 w-56 rounded-[10px] border border-line bg-surface p-2 shadow-pop">
      <div className="mb-1.5 flex items-center justify-between">
        <div className="flex items-center gap-1.5 text-[11.5px] font-medium text-fg">
          <Banknote size={13} />
          <span>{t("usage.cost")}</span>
        </div>
        <button
          type="button"
          onClick={() => setUsageOpen(false)}
          className="rounded p-0.5 text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("common.cancel")}
          aria-label={t("common.cancel")}
        >
          <X size={12} />
        </button>
      </div>
      <div className="grid grid-cols-2 gap-1.5">
        {usageRows.map((row) => (
          <div key={row.key} className="rounded-md border border-line bg-raised/40 px-2 py-1.5">
            <div className="text-[10px] text-faint">{row.label}</div>
            <div className="mt-0.5 font-mono text-[12px] text-fg">{row.value}</div>
          </div>
        ))}
      </div>
      {window > 0 ? (
        <div className="mt-1.5 flex items-center gap-1.5 font-mono text-[10.5px] text-muted" title={t("usage.window", { used: fmtTokens(used), max: fmtTokens(window) })}>
          <Gauge size={10} />
          <span className="relative h-1 flex-1 overflow-hidden rounded-full bg-sunken">
            <span className="absolute inset-y-0 left-0 rounded-full bg-current transition-[width] duration-300" style={{ width: `${pct}%` }} />
          </span>
          <span>{Math.round(pct)}%</span>
        </div>
      ) : null}
    </div>
  ) : null;

  const usageSummary = (
    <>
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
    </>
  );

  const usageButton = (
    <div ref={usageRef} className="relative shrink-0">
      <button
        type="button"
        onClick={() => setUsageOpen((v) => !v)}
        className="flex h-6 w-6 items-center justify-center rounded-md text-faint transition-colors hover:bg-raised hover:text-fg"
        title={t("usage.cost")}
        aria-label={t("usage.cost")}
        aria-expanded={usageOpen}
      >
        <Banknote size={13} />
      </button>
      {usagePopup}
    </div>
  );

  const content = (
    <>
      {inline ? usageButton : usageSummary}

      {window > 0 ? (
        <span className={cn("flex items-center font-mono", inline ? "gap-1 px-0.5 py-0" : cn("gap-1.5 rounded-md border px-1.5 py-0.5", toneBorder), toneColor)} title={t("usage.window", { used: fmtTokens(used), max: fmtTokens(window) })}>
          <Gauge size={inline ? 10 : 11} />
          {/* 输入框行里紧挨成本按钮，点开成本按钮已能看到完整上下文用量与进度条，
              这一行只留图标与百分比，省下的宽度给模型/模式下拉框。 */}
          {inline ? null : (
            <span className="relative h-1 w-16 overflow-hidden rounded-full bg-sunken">
              <span
                className="absolute inset-y-0 left-0 rounded-full bg-current transition-[width] duration-300"
                style={{ width: `${pct}%` }}
              />
            </span>
          )}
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
