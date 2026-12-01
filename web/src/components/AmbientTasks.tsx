"use client";

// 唤醒模式的任务中心：从刘海通知点进来，列出所有后台任务。
// 这个页面挂在独立透明小窗里，绝不挂载 MainApp —— boot / SSE / 轮询仍只属于主窗口。

import { CheckCircle2, CircleAlert, Clock3, Loader, X } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { api } from "@/lib/api";
import { ambientClose, onTasksRefresh, onWakeWatchdog } from "@/lib/desktop";
import type { Key } from "@/lib/i18n";
import { useStore } from "@/store/useStore";

export type AmbientTask = {
  id: string;
  mode: string;
  sessionID: string;
  input: string;
  status: string;
  progress?: string;
  result?: string;
  resultBrief?: string;
  createdAt: string;
  updatedAt: string;
};

export type WakeWatchdogReport = {
  running: AmbientTask[];
  completed: AmbientTask[];
  failed: AmbientTask[];
};

export const emptyWakeWatchdogReport = (): WakeWatchdogReport => ({
  running: [],
  completed: [],
  failed: [],
});

const TERMINAL = new Set(["done", "error", "failed"]);
export const isTaskDone = (t: AmbientTask) => TERMINAL.has(t.status);

type TFn = (k: Key, vars?: Record<string, string | number>) => string;

function statusLabel(status: string, t: TFn) {
  if (status === "done") return t("tasks.statusDone");
  if (status === "error" || status === "failed") return t("tasks.statusFailed");
  if (status === "running") return t("tasks.statusRunning");
  if (status === "waiting") return t("tasks.statusWaiting");
  return status || t("tasks.statusUnknown");
}

function StatusIcon({ status }: { status: string }) {
  if (status === "done") return <CheckCircle2 size={13} className="text-ok" />;
  if (status === "error" || status === "failed") return <CircleAlert size={13} className="text-warn" />;
  if (status === "running") return <Loader size={13} className="tasks-spin" />;
  return <Clock3 size={13} className="text-faint" />;
}

function fmtTime(iso: string) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
}

export function AmbientTaskGroups({ report }: { report: WakeWatchdogReport }) {
  const t = useStore((s) => s.t);
  const groups = [
    { key: "running", label: t("tasks.groupRunning"), tasks: report.running },
    { key: "completed", label: t("tasks.groupCompleted"), tasks: report.completed },
    { key: "failed", label: t("tasks.groupFailed"), tasks: report.failed },
  ];
  const total = groups.reduce((n, group) => n + group.tasks.length, 0);
  if (!total) return <div className="tasks-empty">{t("tasks.empty")}</div>;

  return (
    <>
      {groups.map((group) =>
        group.tasks.length ? (
          <section key={group.key} className="tasks-group">
            <div className="tasks-group-title">
              <span>{group.label}</span>
              <span>{group.tasks.length}</span>
            </div>
            {group.tasks.map((task) => (
              <details key={task.id} className="tasks-row">
                <summary className="tasks-row-head">
                  <span className="tasks-status"><StatusIcon status={task.status} /></span>
                  <span className="tasks-row-copy">
                    <span className="tasks-input">{task.input || task.sessionID || task.id}</span>
                    <span className="tasks-meta">
                      {statusLabel(task.status, t)} · {fmtTime(task.createdAt)}
                      {task.resultBrief ? ` · ${task.resultBrief}` : task.progress ? ` · ${task.progress}` : ""}
                    </span>
                  </span>
                </summary>
                {task.result ? (
                  <pre className="tasks-result">{task.result}</pre>
                ) : (
                  <div className="tasks-no-result">{t("tasks.noResult")}</div>
                )}
              </details>
            ))}
          </section>
        ) : null,
      )}
    </>
  );
}

export function AmbientTasks() {
  const t = useStore((s) => s.t);
  const [report, setReport] = useState<WakeWatchdogReport>(emptyWakeWatchdogReport);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    try {
      const res = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog");
      setReport({
        running: res.running || [],
        completed: res.completed || [],
        failed: res.failed || [],
      });
      setError("");
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 3000);
    const offRefresh = onTasksRefresh(() => void load());
    const offWatchdog = onWakeWatchdog(() => void load());
    return () => {
      window.clearInterval(timer);
      offRefresh?.();
      offWatchdog?.();
    };
  }, [load]);

  const done = report.completed.length;
  const failed = report.failed.length;
  const running = report.running.length;

  return (
    <div className="tasks-shell">
      <span aria-hidden className="notch-aurora" />
      <div className="tasks-header" data-tauri-drag-region="deep" title={t("tasks.drag")}>
        <div className="min-w-0">
          <div className="tasks-title">{t("tasks.title")}</div>
          <div className="tasks-subtitle">
            {t("tasks.summary", { done })}
            {running ? ` · ${t("tasks.summaryRunning", { n: running })}` : ""}
            {failed ? ` · ${t("tasks.summaryFailed", { n: failed })}` : ""} · {t("tasks.autoRefresh")}
          </div>
        </div>
        <button
          type="button"
          onClick={() => void ambientClose("ambient-tasks")}
          className="tasks-close"
          aria-label={t("tasks.close")}
        >
          <X size={14} />
        </button>
      </div>

      {error ? (
        <div className="tasks-error">
          {t("tasks.loadFailed")}：{error}
        </div>
      ) : null}

      <div className="tasks-list">
        {loading && !done && !running ? (
          <div className="tasks-empty">{t("tasks.loading")}</div>
        ) : (
          <AmbientTaskGroups report={report} />
        )}
      </div>
    </div>
  );
}
