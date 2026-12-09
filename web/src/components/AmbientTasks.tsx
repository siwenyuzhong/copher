"use client";

// 唤醒模式的任务中心：从刘海通知点进来，列出所有后台任务。
// 这个页面挂在独立透明小窗里，绝不挂载 MainApp —— boot / SSE / 轮询仍只属于主窗口。

import { CheckCircle2, ChevronDown, ChevronRight, CircleAlert, Clock3, Loader, Trash2, X } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { api } from "@/lib/api";
import { ambientClose, onTasksRefresh, onWakeWatchdog, signalTaskDeleted, signalTasksRefresh } from "@/lib/desktop";
import { Markdown } from "./Markdown";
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

// 历史记录里可能还留着「子会话把派给它的指令原文当结果吐回来」的旧条目：
// 那段文字以固定的引导句开头，后面跟着技能正文。它在详情里不是报告，
// 只会被当成一整页 markdown 铺出来。过滤掉这段回声，保留其后真正的正文。
function cleanTaskResult(result: string): string {
  const marker = "本会话是技能 ";
  const i = result.indexOf(marker);
  if (i < 0) return result;
  const cut = result.indexOf("用户原文：", i);
  if (cut < 0) return result;
  const after = result.slice(cut + "用户原文：".length).trim();
  return after || result;
}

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

export function AmbientTaskGroups({
  report,
  onExpand,
  onDelete,
  onDeleteGroup,
  onToggleConfirm,
  confirmingTask,
  deletingTask,
  onToggleGroupConfirm,
  confirmGroup,
  deletingGroup,
}: {
  report: WakeWatchdogReport;
  // 展开时现取那一条的全文：列表里的 result 是空的，只有摘要。
  onExpand?: (id: string) => void;
  // 删除每条任务：侧栏与任务中心都走同一个 DELETE 端点。
  onDelete?: (task: AmbientTask) => void;
  // 删除整组任务：没有传就用单条端点逐条删，避免为列表展示再开一条后端协议。
  onDeleteGroup?: (group: "running" | "completed" | "failed", tasks: AmbientTask[]) => void;
  onToggleConfirm?: (id: string) => void;
  confirmingTask?: string | null;
  deletingTask?: string | null;
  onToggleGroupConfirm?: (group: "running" | "completed" | "failed") => void;
  confirmGroup?: "running" | "completed" | "failed" | null;
  deletingGroup?: "running" | "completed" | "failed" | null;
}) {
  const t = useStore((s) => s.t);
  const [folded, setFolded] = useState<string[]>([]);
  const groups = [
    { key: "running", label: t("tasks.groupRunning"), tasks: report.running },
    { key: "completed", label: t("tasks.groupCompleted"), tasks: report.completed },
    { key: "failed", label: t("tasks.groupFailed"), tasks: report.failed },
  ] as const;
  const total = groups.reduce((n, group) => n + group.tasks.length, 0);
  if (!total) return <div className="tasks-empty">{t("tasks.empty")}</div>;

  return (
    <>
      {groups.map((group) =>
        group.tasks.length ? (
          <section key={group.key} className="tasks-group group/tasks-group relative">
            <div
              onClick={() => setFolded((prev) => (prev.includes(group.key) ? prev.filter((k) => k !== group.key) : [...prev, group.key]))}
              title={group.label}
              className="flex cursor-pointer items-center gap-1 rounded-md bg-group-bg px-2 py-1 text-[10px] font-medium uppercase tracking-wider text-group transition-colors hover:bg-raised/60 hover:text-fg"
            >
              {folded.includes(group.key) ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
              <span className="min-w-0 truncate">{group.label}</span>
              <span className="ml-auto font-sans text-[10px] font-normal text-fg/70">{group.tasks.length}</span>
              {onDeleteGroup && group.key !== "running" ? (
                <button
                  type="button"
                  title={t("session.deleteGroup")}
                  aria-label={t("session.deleteGroup")}
                  disabled={!!deletingGroup}
                  onClick={(e) => {
                    e.stopPropagation();
                    onToggleGroupConfirm?.(group.key);
                  }}
                  className="rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err focus:opacity-100 group-hover/tasks-group:opacity-100 disabled:cursor-not-allowed"
                >
                  {deletingGroup === group.key ? <Loader size={11} className="animate-spin" /> : <Trash2 size={11} />}
                </button>
              ) : null}
            </div>
            {confirmGroup === group.key ? (
              <div className="anim-rise absolute right-1.5 top-8 z-30 w-52 rounded-lg border border-line bg-surface p-2 shadow-pop" onClick={(e) => e.stopPropagation()}>
                <p className="mb-2 text-[11.5px] leading-snug text-muted">{t("session.confirmDeleteGroup", { label: group.label, n: group.tasks.length })}</p>
                <div className="flex justify-end gap-1.5">
                  <button type="button" onClick={() => onToggleGroupConfirm?.(group.key)} className="rounded-md px-2 py-1 text-[11.5px] text-muted hover:bg-raised">
                    {t("common.cancel")}
                  </button>
                  <button type="button" onClick={() => onDeleteGroup?.(group.key, [...group.tasks])} className="rounded-md bg-err px-2 py-1 text-[11.5px] text-white hover:opacity-90">
                    {t("common.delete")}
                  </button>
                </div>
              </div>
            ) : null}
            {folded.includes(group.key) ? null : group.tasks.map((task) => {
              // 早期写完就没留结果的任务只有 progress「任务已完成」：这一行再显示它，
              // 46 条里 17 条长得一模一样，用户看到的就是「成功的只显示几条」。有结果
              // 时标题写摘要，没有就把正文/进度当标题，展开仍可取全文。
              const title = task.resultBrief || task.result || task.progress || "";
              const meta = `${statusLabel(task.status, t)} · ${fmtTime(task.createdAt)}`;
              return (
              <div key={task.id} className="group/task relative">
                <details
                  className="tasks-row"
                  onToggle={(e) => {
                    if (e.currentTarget.open) onExpand?.(task.id);
                  }}
                >
                  <summary className="tasks-row-head">
                    <span className="tasks-status"><StatusIcon status={task.status} /></span>
                    <span className="tasks-row-copy">
                      <span className="tasks-input">{task.input || title || task.sessionID || task.id}</span>
                      <span className="tasks-meta">
                        {meta}
                        {task.resultBrief && task.progress && task.progress !== task.resultBrief ? ` · ${task.progress}` : ""}
                      </span>
                    </span>
                  </summary>
                  {task.result ? (
                    <div className="tasks-result"><Markdown text={cleanTaskResult(task.result)} /></div>
                  ) : (
                    <div className="tasks-no-result">{t("tasks.noResult")}</div>
                  )}
                </details>
                {onDelete ? (
                  <>
                    <button
                      type="button"
                      title={t("tasks.delete")}
                      aria-label={t("tasks.delete")}
                      disabled={!!deletingTask}
                      onClick={(e) => {
                        e.preventDefault();
                        e.stopPropagation();
                        onToggleConfirm?.(task.id);
                      }}
                      className="absolute right-1.5 top-1.5 rounded p-1 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err focus:opacity-100 group-hover/task:opacity-100 disabled:cursor-not-allowed"
                    >
                      {deletingTask === task.id ? <Loader size={11} className="animate-spin" /> : <Trash2 size={11} />}
                    </button>
                    {confirmingTask === task.id ? (
                      <div
                        className="anim-rise absolute right-1.5 top-8 z-30 w-52 rounded-lg border border-line bg-surface p-2 shadow-pop"
                        onClick={(e) => e.stopPropagation()}
                      >
                        <p className="mb-2 text-[11.5px] leading-snug text-muted">{t("tasks.confirmDelete")}</p>
                        <div className="flex justify-end gap-1.5">
                          <button
                            type="button"
                            onClick={() => onToggleConfirm?.(task.id)}
                            className="rounded-md px-2 py-1 text-[11.5px] text-muted hover:bg-raised"
                          >
                            {t("common.cancel")}
                          </button>
                          <button
                            type="button"
                            onClick={() => onDelete(task)}
                            className="rounded-md bg-err px-2 py-1 text-[11.5px] text-white hover:opacity-90"
                          >
                            {t("common.delete")}
                          </button>
                        </div>
                      </div>
                    ) : null}
                  </>
                ) : null}
              </div>
              );
            })}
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
  // 每条任务的结果按需取：列表只带摘要，展开时再去端点要那一条的全文。
  // 轮询里不能把全文连成一串回来——一次上报动的报告可能有几十 KiB。
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [confirmingTask, setConfirmingTask] = useState<string | null>(null);
  const [deletingTask, setDeletingTask] = useState<string | null>(null);
  const [confirmGroup, setConfirmGroup] = useState<"running" | "completed" | "failed" | null>(null);
  const [deletingGroup, setDeletingGroup] = useState<"running" | "completed" | "failed" | null>(null);

  const load = useCallback(async () => {
    try {
      // 不带 brief=1：这份历史要按「已完成 / 失败」分组展示，brief=1 会把每条
      // 的正文清空，只剩失败行还带摘要，成功记录看着就像丢了。全文只在展开某一条
      // 时才现取（见 expand），列表本身用紧凑的 resultBrief 就够。
      const res = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog?done=1");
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

  // 删除一条任务历史：成功后本地立即移除，并广播让侧栏/其他窗口一起刷新。
  const removeTask = useCallback(async (task: AmbientTask) => {
    if (deletingTask) return;
    setConfirmingTask(null);
    setDeletingTask(task.id);
    try {
      await api(`/api/ambient/tasks/${encodeURIComponent(task.id)}`, { method: "DELETE" });
      setReport((prev) => ({
        running: prev.running.filter((item) => item.id !== task.id),
        completed: prev.completed.filter((item) => item.id !== task.id),
        failed: prev.failed.filter((item) => item.id !== task.id),
      }));
      signalTaskDeleted(task.id);
      signalTasksRefresh();
    } catch {
      // 删除失败就留着这一行，下一次轮询会把它拉回来；不弹错误态打断整张列表。
    } finally {
      setDeletingTask(null);
    }
  }, [deletingTask]);

  // 删除整组任务：复用单条 DELETE，逐条落地；全部结束后一次广播，让侧栏/其他窗口同步。
  const removeGroup = useCallback(async (group: "running" | "completed" | "failed", tasks: AmbientTask[]) => {
    if (deletingTask || deletingGroup) return;
    setConfirmGroup(null);
    setDeletingGroup(group);
    try {
      await Promise.all(tasks.map((task) => api(`/api/ambient/tasks/${encodeURIComponent(task.id)}`, { method: "DELETE" })));
      const ids = new Set(tasks.map((task) => task.id));
      setReport((prev) => ({
        running: prev.running.filter((item) => !ids.has(item.id)),
        completed: prev.completed.filter((item) => !ids.has(item.id)),
        failed: prev.failed.filter((item) => !ids.has(item.id)),
      }));
      tasks.forEach((task) => signalTaskDeleted(task.id));
      signalTasksRefresh();
    } catch {
      // 删除失败就重新拉一遍，界面回到服务端真实状态。
      void load();
    } finally {
      setDeletingGroup(null);
    }
  }, [deletingTask, deletingGroup, load]);

  // 展开时只补那一条的全文：列表那一份带 brief=1，只有摘要。
  const expand = useCallback(async (id: string) => {
    if (expanded[id]) return;
    setExpanded((prev) => ({ ...prev, [id]: true }));
    try {
      const res = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog?done=1");
      const all = [...(res.completed || []), ...(res.failed || []), ...(res.running || [])];
      const task = all.find((item) => item.id === id);
      if (!task) return;
      setReport((prev) => {
        const swap = (list: AmbientTask[]) => list.map((item) => (item.id === id ? { ...item, result: task.result } : item));
        return { running: swap(prev.running), completed: swap(prev.completed), failed: swap(prev.failed) };
      });
    } catch {
      // 拿不到全文就留着“暂无结果”，不拿一条失败把整张列表弄成错误态。
    }
  }, [expanded]);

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
          <AmbientTaskGroups
            report={report}
            onExpand={(id) => void expand(id)}
            onDelete={(task) => void removeTask(task)}
            onToggleConfirm={(id) => setConfirmingTask((prev) => (prev === id ? null : id))}
            confirmingTask={confirmingTask}
            deletingTask={deletingTask}
            onDeleteGroup={(group, tasks) => void removeGroup(group, tasks)}
            onToggleGroupConfirm={(group) => setConfirmGroup((prev) => (prev === group ? null : group))}
            confirmGroup={confirmGroup}
            deletingGroup={deletingGroup}
          />
        )}
      </div>
    </div>
  );
}
