"use client";

import { CircleAlert, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "@/lib/api";
import { ambientClose, ambientWakeView, onAmbientWake, onWakeWatchdog, signalTasksRefresh } from "@/lib/desktop";
import { useStore } from "@/store/useStore";
import {
  AmbientTaskGroups,
  emptyWakeWatchdogReport,
  type WakeWatchdogReport,
} from "./AmbientTasks";

const EXIT_MS = 260;

type CreatedTask = { id: string; status: string };

function isWakeStatusQuery(value: string) {
  const text = value.trim().toLowerCase();
  if (!text) return false;
  const aboutTasks = /(任务|后台|唤醒|tasks?|background|wake)/.test(text);
  const aboutProgress = /(进度|状态|完成|结果|进展|怎么样|如何|列表|查看|查一下|看看|progress|status|done|finish|result|how|list|check|ongoing)/.test(text);
  return aboutTasks && aboutProgress;
}

export function WakeBar() {
  const t = useStore((s) => s.t);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [reportLoading, setReportLoading] = useState(false);
  const [report, setReport] = useState<WakeWatchdogReport>(emptyWakeWatchdogReport);
  const [mode, setMode] = useState<"compose" | "report">("compose");
  const [error, setError] = useState("");
  const [exiting, setExiting] = useState(false);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const closed = useRef(false);
  // 输入法组合态：WKWebView 里选词的那个回车既可能不带 isComposing，也可能带着
  // keyCode 229 进来。组合中不认回车，否则话还没打完任务就先跑了。
  const composingRef = useRef(false);

  const close = useCallback(() => {
    if (closed.current) return;
    closed.current = true;
    void ambientClose("wake");
  }, []);

  const loadReport = useCallback(async () => {
    try {
      const res = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog?done=1");
      setReport({
        running: res.running || [],
        completed: res.completed || [],
        failed: res.failed || [],
      });
      setError("");
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }, []);

  useEffect(() => {
    const reset = () => {
      closed.current = false;
      setText("");
      setError("");
      setBusy(false);
      setReportLoading(false);
      setReport(emptyWakeWatchdogReport());
      setMode("compose");
      setExiting(false);
      void ambientWakeView(false);
      requestAnimationFrame(() => inputRef.current?.focus());
    };
    reset();
    const off = onAmbientWake(reset);
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      // 输入法开着时 Esc 是取消候选词，不是关窗
      if (e.isComposing || e.keyCode === 229) return;
      e.preventDefault();
      close();
    };
    window.addEventListener("keydown", onKey);
    return () => {
      off?.();
      window.removeEventListener("keydown", onKey);
    };
  }, [close]);

  useEffect(() => {
    void ambientWakeView(mode === "report");
  }, [mode]);

  useEffect(() => {
    if (mode !== "report") return;
    const timer = window.setInterval(() => void loadReport(), 3000);
    const off = onWakeWatchdog(() => void loadReport());
    return () => {
      window.clearInterval(timer);
      off?.();
    };
  }, [mode, loadReport]);

  useEffect(() => {
    if (!exiting) return;
    const timer = window.setTimeout(close, EXIT_MS);
    return () => window.clearTimeout(timer);
  }, [exiting, close]);

  const submit = useCallback(async () => {
    const value = text.trim();
    if (!value || busy || reportLoading || exiting) return;
    setError("");
    if (isWakeStatusQuery(value)) {
      setMode("report");
      setReportLoading(true);
      await loadReport();
      setReportLoading(false);
      inputRef.current?.focus();
      return;
    }
    setBusy(true);
    try {
      await api<CreatedTask>("/api/ambient/tasks", {
        method: "POST",
        body: { mode: "wake", input: value },
      });
      signalTasksRefresh();
      setExiting(true);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setBusy(false);
      inputRef.current?.focus();
    }
  }, [text, busy, reportLoading, exiting, loadReport]);

  const total = report.running.length + report.completed.length + report.failed.length;

  return (
    <div
      className={`wake-shell ${mode === "report" ? "wake-shell-report" : ""} ${exiting ? "wake-shell-exit" : ""}`}
      onMouseDown={() => inputRef.current?.focus()}
    >
      <span aria-hidden className="wake-aurora" />
      <span aria-hidden className="wake-grain" />
      <span aria-hidden className="wake-scan" />

      <div className="wake-compose">
        <span aria-hidden className="wake-mark">
          <span className="wake-mark-ring" />
          <span className="wake-mark-core" />
        </span>
        <span aria-hidden className="wake-rule" />

        <input
          ref={inputRef}
          value={text}
          disabled={busy || reportLoading}
          onChange={(e) => {
            setText(e.target.value);
            if (error) setError("");
          }}
          onCompositionStart={() => {
            composingRef.current = true;
          }}
          onCompositionEnd={() => {
            // 有些引擎把 compositionend 排在选词 keydown 之前：延迟一帧，
            // 让那颗回车先看到还在组合的 ref
            setTimeout(() => {
              composingRef.current = false;
            }, 0);
          }}
          onKeyDown={(e) => {
            if (e.key !== "Enter") return;
            // 原生 isComposing 与 keyCode 229 都要看：不同引擎只给其中一种
            if (composingRef.current || e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
            e.preventDefault();
            void submit();
          }}
          placeholder={busy ? t("wake.busyPlaceholder") : reportLoading ? t("wake.querying") : t("wake.placeholder")}
          className="wake-input"
          aria-label={t("wake.aria")}
        />

        {mode === "compose" && error ? (
          <span className="wake-error" role="alert" title={error}>
            <CircleAlert size={12} className="shrink-0" />
            <span className="truncate">{error}</span>
          </span>
        ) : busy || reportLoading ? (
          <span aria-hidden className="wake-hint wake-hint-busy">
            <span className="wake-spinner" />
            {busy ? t("wake.creating") : t("wake.querying")}
          </span>
        ) : null}
      </div>

      {mode === "report" ? (
        <div className="wake-report">
          <div className="wake-report-head">
            <div className="min-w-0">
              <div className="wake-report-title">{t("wake.reportTitle")}</div>
              <div className="wake-report-summary">
                {t("tasks.summaryRunning", { n: report.running.length })} · {t("tasks.summary", { done: report.completed.length })}
                {report.failed.length ? ` · ${t("tasks.summaryFailed", { n: report.failed.length })}` : ""}
              </div>
            </div>
            <button type="button" onClick={close} className="tasks-close" aria-label={t("tasks.close")}>
              <X size={14} />
            </button>
          </div>
          {error ? (
            <div className="tasks-error">
              {t("tasks.loadFailed")}：{error}
            </div>
          ) : null}
          <div className="tasks-list wake-report-list">
            {reportLoading && !total ? (
              <div className="tasks-empty">{t("tasks.loading")}</div>
            ) : (
              <AmbientTaskGroups report={report} />
            )}
          </div>
        </div>
      ) : null}

      <span aria-hidden className="wake-flash" />
    </div>
  );
}
