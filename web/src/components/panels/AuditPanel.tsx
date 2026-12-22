"use client";

import { useMemo, useState } from "react";
import { ChevronDown, ChevronRight, Filter, RotateCw, ScrollText, Search, ShieldAlert, Trash2, X } from "lucide-react";
import { cn, btn, btnGhost, btnPrimary, EmptyState, inputCls, Pill, Spinner } from "../ui";
import { api } from "@/lib/api";
import { fmtTime, fmtWhen, relTime, truncate } from "@/lib/format";
import { useFetch } from "@/lib/useFetch";
import { useStore } from "@/store/useStore";
import type { AuditInfo } from "@/lib/types";

type Decision = "all" | "allow" | "reject";

function isReject(d: string): boolean {
  const s = d.toLowerCase();
  return s.includes("reject") || s.includes("deny");
}
function isAllow(d: string): boolean {
  const s = d.toLowerCase();
  return s.includes("allow") || s.includes("once");
}

function decisionTone(d: string): "err" | "ok" | "muted" {
  if (isReject(d)) return "err";
  if (isAllow(d)) return "ok";
  return "muted";
}

// 旧版外置 runtime 把 action 写成 agent.edit / agent.shell；新记录统一成
// edit / shell，才能被项目的 deny 规则与默认模式的 ask 命中。老行留在库里，
// 标出来，而不是假装它和新行是同一件事。
function isLegacyAction(action: string): boolean {
  return action.startsWith("agent.");
}

function exitTone(code: number): "ok" | "err" {
  return code === 0 ? "ok" : "err";
}

export function AuditPanel() {
  const t = useStore((s) => s.t);
  const lang = useStore((s) => s.lang);
  const openSession = useStore((s) => s.openSession);
  const toast = useStore((s) => s.toast);
  const auditHost = useStore((s) => s.auditHost);
  const setAuditHost = useStore((s) => s.setAuditHost);

  // host= 让服务端只回那台机器的历史（它按审计行的 host 列筛）。带着它是因为「这台
  // 服务器上到底动过什么」这个问题，过滤完整份列表再挑是问不出来的。
  const { data, error, loading, reload } = useFetch<{ audit: AuditInfo[] }>(
    `/api/audit?limit=200${auditHost ? `&host=${encodeURIComponent(auditHost)}` : ""}`,
    [auditHost],
  );
  const rows = data?.audit || [];

  const [query, setQuery] = useState("");
  const [seg, setSeg] = useState<Decision>("all");
  const [days, setDays] = useState(30);
  const [clearing, setClearing] = useState(false);
  const [clearError, setClearError] = useState("");
  // days=0 是"全删"：第一次点击只是把按钮变成确认，再点才真的动手
  const [armed, setArmed] = useState(false);
  const [open, setOpen] = useState<string | null>(null);

  const list = useMemo(() => {
    const q = query.trim().toLowerCase();
    return rows.filter((r) => {
      if (q) {
        const hay = `${r.action} ${r.resource || ""} ${r.decision} ${r.host || ""} ${r.agent || ""} ${r.model || ""} ${
          r.exitCode === undefined ? "" : `exit ${r.exitCode}`
        }`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      if (seg === "allow") return isAllow(r.decision);
      if (seg === "reject") return isReject(r.decision);
      return true;
    });
  }, [rows, query, seg]);

  async function clearOld() {
    const n = Math.floor(days);
    if (!Number.isFinite(n) || n < 0) {
      setClearError(t("common.error"));
      return;
    }
    if (n === 0 && !armed) {
      setArmed(true);
      return;
    }
    setArmed(false);
    setClearError("");
    setClearing(true);
    try {
      const res = await api<{ deleted: number }>(`/api/audit?days=${n}`, { method: "DELETE" });
      const gone = res?.deleted ?? 0;
      if (gone) toast(t("audit.cleared", { n: gone }), "success");
      else toast(n === 0 ? t("audit.cleared", { n: 0 }) : t("audit.noneDeleted", { n }), gone ? "success" : "info");
      reload();
    } catch (e) {
      setClearError(String((e as Error)?.message || e));
    } finally {
      setClearing(false);
    }
  }

  if (loading && !data) {
    return (
      <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-faint">
        <Spinner />
        {t("panel.loading")}
      </div>
    );
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center gap-1.5">
        <ScrollText size={13} className="shrink-0 text-accent" />
        <span className="min-w-0 flex-1 truncate text-[11.5px] text-muted">{t("audit.time")}</span>
        <button
          onClick={() => reload()}
          title={t("panel.retry")}
          className="rounded p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        >
          <RotateCw size={12} />
        </button>
      </div>

      {auditHost ? (
        <div className="flex items-center gap-1.5">
          <Pill tone="accent" className="max-w-full">
            <Filter size={10} className="shrink-0" />
            <span className="truncate">{t("audit.onlyHost", { host: auditHost })}</span>
            <button
              onClick={() => setAuditHost(null)}
              className="shrink-0 rounded px-0.5 hover:text-fg"
              title={t("audit.allHosts")}
            >
              <X size={10} />
            </button>
          </Pill>
        </div>
      ) : null}

      {error ? (
        <div className="anim-fade flex items-center gap-2 rounded-lg border border-err/40 bg-err-soft px-2 py-1.5 text-[11.5px] text-err">
          <ShieldAlert size={12} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate" title={error}>
            {error}
          </span>
          <button onClick={() => reload()} className={cn(btnPrimary, "h-6 shrink-0 px-1.5 text-[11px]")}>
            {t("panel.retry")}
          </button>
        </div>
      ) : null}

      <div className="relative">
        <Search size={11} className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-faint" />
        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={t("panel.filter")}
          className={cn(inputCls, "h-7 pl-6 text-[12px]")}
        />
      </div>

      <div className="flex items-center gap-1.5">
        <Filter size={11} className="shrink-0 text-faint" />
        <div className="flex flex-1 items-center gap-0.5 rounded-lg border border-line bg-sunken p-0.5">
          {(["all", "allow", "reject"] as Decision[]).map((k) => {
            const label = k === "all" ? t("audit.decision") : k === "allow" ? t("permission.once") : t("permission.reject");
            const active = seg === k;
            return (
              <button
                key={k}
                onClick={() => setSeg(k)}
                className={cn(
                  "min-w-0 flex-1 truncate rounded-md px-1.5 py-0.5 text-[11px] transition-colors",
                  active
                    ? k === "reject"
                      ? "bg-err-soft text-err"
                      : "bg-accent-soft text-accent"
                    : "text-faint hover:bg-raised hover:text-fg",
                )}
              >
                {label}
              </button>
            );
          })}
        </div>
      </div>

      <div className="flex items-center gap-1.5 rounded-lg border border-line bg-surface px-2 py-1.5" title={t("audit.clearDaysHint")}>
        <span className="min-w-0 flex-1 truncate text-[11px] text-faint">{t("audit.clearDays")}</span>
        <input
          type="number"
          min={0}
          value={days}
          onChange={(e) => {
            setDays(Number(e.target.value));
            setArmed(false);
          }}
          className={cn(inputCls, "h-6 w-16 font-mono text-[11.5px]")}
        />
        <button
          onClick={() => void clearOld()}
          disabled={clearing}
          className={cn(
            btnGhost,
            "h-6 shrink-0 whitespace-nowrap px-1.5 text-[11px]",
            armed && Math.floor(days) === 0 && "border-err/50 text-err",
          )}
        >
          {clearing ? <Spinner size={10} /> : <Trash2 size={10} />}
          {armed && Math.floor(days) === 0 ? t("audit.confirmAll") : t("audit.clear")}
        </button>
      </div>

      {clearError ? (
        <div className="anim-fade flex items-center gap-1.5 rounded-lg border border-err/40 bg-err-soft px-2 py-1 text-[11px] text-err">
          <ShieldAlert size={11} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate" title={clearError}>
            {truncate(`${t("common.error")} · ${clearError}`, 80)}
          </span>
        </div>
      ) : null}

      {list.length === 0 && !error ? <EmptyState icon={<ScrollText size={18} />} text={t("panel.empty")} /> : null}

      <div className="space-y-1">
        {list.map((r) => {
          const isOpen = open === r.id;
          return (
            <div
              key={r.id}
              onClick={() => setOpen(isOpen ? null : r.id)}
              className={cn(
                "anim-fade cursor-pointer rounded-lg border px-2 py-1.5 transition-colors",
                isOpen ? "border-line-strong bg-raised" : "border-line bg-surface hover:border-line-strong",
              )}
            >
              <div className="flex items-center gap-1.5">
                {isOpen ? (
                  <ChevronDown size={11} className="shrink-0 text-faint" />
                ) : (
                  <ChevronRight size={11} className="shrink-0 text-faint" />
                )}
                <span className="shrink-0 font-mono text-[10px] text-faint" title={fmtTime(r.createdAt)}>
                  {relTime(r.createdAt, lang === "zh")}
                </span>
                <span className="min-w-0 flex-1 truncate font-mono text-[11.5px] text-fg" title={r.action}>
                  {r.action}
                </span>
                {isLegacyAction(r.action) ? (
                  <span className="shrink-0" title={t("audit.legacyHint")}>
                    <Pill tone="muted">{t("audit.legacy")}</Pill>
                  </span>
                ) : null}
                {r.exitCode !== undefined ? (
                  <Pill tone={exitTone(r.exitCode)} className="shrink-0">
                    exit {r.exitCode}
                  </Pill>
                ) : null}
                <Pill tone={decisionTone(r.decision)}>{r.decision}</Pill>
                <Pill tone="muted">{r.origin}</Pill>
              </div>

              {r.resource ? (
                <div className="mt-0.5 truncate pl-5 font-mono text-[10.5px] text-muted" title={r.resource}>
                  {truncate(r.resource, 120)}
                </div>
              ) : null}

              {isOpen ? (
                <div className="mt-1.5 space-y-1 border-t border-line pt-1.5 pl-5">
                  <div className="flex items-baseline gap-2">
                    <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                      {t("permission.resources")}
                    </span>
                    <span className="min-w-0 flex-1 break-all font-mono text-[10.5px] text-muted">
                      {r.resource || "—"}
                    </span>
                  </div>
                  <div className="flex items-baseline gap-2">
                    <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                      {t("audit.session")}
                    </span>
                    <button
                      onClick={(e) => {
                        e.stopPropagation();
                        if (r.sessionID) void openSession(r.sessionID);
                      }}
                      // 只在窄屏让名字给时间让位：btn 自带 nowrap，配 min-w-0 + max-md:flex-1
                      // 才能让内部的 truncate 生效，而不是把时间顶出容器。桌面维持自然宽度。
                      className={cn(btn, "h-5 min-w-0 max-md:flex-1 justify-start bg-sunken px-1.5 font-mono text-[10.5px]")}
                      title={r.sessionID}
                    >
                      <span className="truncate">{r.sessionID ? truncate(r.sessionID, 24) : "—"}</span>
                    </button>
                    <span className="ml-auto max-md:ml-0 shrink-0 font-mono text-[10px] text-faint" title={fmtTime(r.createdAt) || t("audit.time")}>
                      {/* 窄屏塞不下完整日期：当天只给时:分，跨天给 MM-DD 时:分；桌面照旧完整时间。 */}
                      <span className="md:hidden">{fmtWhen(r.createdAt)}</span>
                      <span className="hidden md:inline">{fmtTime(r.createdAt)}</span>
                    </span>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                      {t("audit.exit")}
                    </span>
                    <span className="min-w-0 flex-1 break-all font-mono text-[10.5px] text-muted">
                      {r.exitCode === undefined ? "—" : String(r.exitCode)}
                    </span>
                  </div>
                  {r.host ? (
                    <div className="flex items-center gap-2">
                      <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                        {t("audit.host")}
                      </span>
                      <button
                        onClick={(e) => {
                          e.stopPropagation();
                          setAuditHost(r.host || null);
                        }}
                        className="min-w-0 flex-1 truncate text-left font-mono text-[10.5px] text-accent hover:underline"
                        title={t("audit.onlyHost", { host: r.host })}
                      >
                        {r.host}
                      </button>
                    </div>
                  ) : null}
                  {r.agent || r.model ? (
                    <div className="flex items-center gap-2">
                      <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                        {t("audit.actor")}
                      </span>
                      <span className="min-w-0 flex-1 break-all font-mono text-[10.5px] text-muted">
                        {[r.agent, r.model].filter(Boolean).join(" · ") || "—"}
                      </span>
                    </div>
                  ) : null}
                  {r.callID ? (
                    <div className="flex items-center gap-2">
                      <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                        {t("audit.call")}
                      </span>
                      <span className="min-w-0 flex-1 break-all font-mono text-[10.5px] text-muted">{r.callID}</span>
                    </div>
                  ) : null}
                  <div className="flex items-center gap-2">
                    <span className="shrink-0 text-[10px] font-medium uppercase tracking-wider text-faint">
                      {t("audit.origin")}
                    </span>
                    <span className="min-w-0 flex-1 break-all font-mono text-[10.5px] text-muted">{r.origin}</span>
                  </div>
                </div>
              ) : null}
            </div>
          );
        })}
      </div>
    </div>
  );
}
