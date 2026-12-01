"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Archive,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  GitBranch,
  Loader,
  MessageSquarePlus,
  Pencil,
  Pin,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  X,
  XCircle,
} from "lucide-react";
import { cn, Spin } from "./ui";
import { api } from "@/lib/api";
import { ambientOpenTasks, onTasksRefresh, onWakeWatchdog, signalTasksRefresh } from "@/lib/desktop";
import { fmtWhen, shortRef } from "@/lib/format";
import { AMBIENT_WAKE_GROUP, ARCHIVED, buildSessionGroups } from "@/lib/sessionGroups";
import { COLLAPSED_KEY, readJSON, useStore } from "@/store/useStore";
import type { Session } from "@/lib/types";
import type { AmbientTask, WakeWatchdogReport } from "./AmbientTasks";

export function Sidebar() {
  const t = useStore((s) => s.t);
  const sessions = useStore((s) => s.sessions);
  const views = useStore((s) => s.views);
  const workdir = useStore((s) => s.workdir);
  const currentID = useStore((s) => s.currentID);
  const awaiting = useStore((s) => s.awaiting);
  const openSession = useStore((s) => s.openSession);
  const beginDraft = useStore((s) => s.beginDraft);
  const patchSession = useStore((s) => s.patchSession);
  const deleteSession = useStore((s) => s.deleteSession);
  const deleteSessions = useStore((s) => s.deleteSessions);
  const forkSession = useStore((s) => s.forkSession);
  const setView = useStore((s) => s.setView);
  const refreshSessionsAll = useStore((s) => s.refreshSessionsAll);
  const refreshAwaiting = useStore((s) => s.refreshAwaiting);
  const toast = useStore((s) => s.toast);

  const [query, setQuery] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState("");
  const [confirming, setConfirming] = useState<string | null>(null);
  const [confirmingGroup, setConfirmingGroup] = useState<string | null>(null);
  const [showArchived, setShowArchived] = useState(false);
  const [collapsed, setCollapsed] = useState<string[]>([]);
  const [failedTasks, setFailedTasks] = useState<AmbientTask[]>([]);
  const [confirmingFailedTask, setConfirmingFailedTask] = useState<string | null>(null);
  const [deletingFailedTask, setDeletingFailedTask] = useState<string | null>(null);

  const loadFailedTasks = useCallback(async () => {
    try {
      const report = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog?brief=1");
      setFailedTasks(report.failed || []);
    } catch {
      return;
    }
  }, []);

  useEffect(() => {
    void loadFailedTasks();
    const offRefresh = onTasksRefresh(() => void loadFailedTasks());
    const offWatchdog = onWakeWatchdog(() => void loadFailedTasks());
    return () => {
      offRefresh?.();
      offWatchdog?.();
    };
  }, [loadFailedTasks]);

  // 折叠是这台机器的浏览习惯，不进 store 的初值：静态产物在服务端预渲染时没有
  // localStorage，两边读出的第一帧不一样会让整棵树 hydration 对不上。
  useEffect(() => {
    setCollapsed(readJSON<string[]>(COLLAPSED_KEY, []));
  }, []);

  function toggleCollapse(key: string) {
    setCollapsed((prev) => {
      const next = prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key];
      localStorage.setItem(COLLAPSED_KEY, JSON.stringify(next));
      return next;
    });
  }

  const searching = query.trim() !== "";
  const sessionIDs = useMemo(() => new Set(sessions.map((s) => s.id)), [sessions]);
  const q = query.trim().toLowerCase();
  const missingFailedTasks = failedTasks.filter((task) => {
    if (task.sessionID && sessionIDs.has(task.sessionID)) return false;
    if (!q) return true;
    return [task.input, task.resultBrief, task.progress, task.sessionID, task.id].some((value) =>
      (value || "").toLowerCase().includes(q),
    );
  });

  const groups = useMemo(
    () =>
      buildSessionGroups({
        sessions,
        views,
        workdir,
        query,
        pinnedLabel: t("session.pinned"),
        archivedLabel: t("session.archived"),
        ambientLabel: t("settings.wakeMode"),
      }),
    [sessions, query, views, workdir, t],
  );

  useEffect(() => {
    if (!currentID) return;
    const el = document.getElementById(`session-${currentID}`);
    if (el && !isInView(el)) el.scrollIntoView({ block: "nearest" });
  }, [currentID]);

  function startEdit(s: Session) {
    setEditing(s.id);
    setDraft(s.title || "");
  }
  function commitEdit(s: Session) {
    if (draft.trim() !== (s.title || "").trim()) void patchSession(s.id, { title: draft.trim() });
    setEditing(null);
  }

  async function refreshHistory() {
    setRefreshing(true);
    try {
      await Promise.all([refreshSessionsAll(), refreshAwaiting(), loadFailedTasks()]);
    } finally {
      setRefreshing(false);
    }
  }

  async function deleteFailedTask(task: AmbientTask) {
    if (deletingFailedTask) return;
    setConfirmingFailedTask(null);
    setDeletingFailedTask(task.id);
    try {
      await api(`/api/ambient/tasks/${encodeURIComponent(task.id)}`, { method: "DELETE" });
      setFailedTasks((prev) => prev.filter((item) => item.id !== task.id));
      signalTasksRefresh();
      toast(t("tasks.deleted"), "success");
    } catch (e: any) {
      toast(e?.message || t("tasks.deleteFailed"), "error");
    } finally {
      setDeletingFailedTask(null);
    }
  }

  // 搜索时折叠一律让路：搜出来的东西被藏住是纯粹的难受。
  // 归档走抽屉开关而不是持久化的折叠习惯：重载后回到收起，不然每次打开侧栏都摊开一长串旧会话。
  function isFolded(key: string): boolean {
    if (searching) return false;
    return key === ARCHIVED ? !showArchived : collapsed.includes(key);
  }

  function toggleGroup(key: string) {
    if (key === ARCHIVED) setShowArchived((v) => !v);
    else toggleCollapse(key);
  }

  return (
    <aside className="flex h-full w-full shrink-0 flex-col bg-surface/40">
      <div className="space-y-2 px-3 pb-2 pt-3">
        <button
          onClick={() => beginDraft()}
          className="flex h-8 w-full items-center justify-center gap-1.5 rounded-lg border border-line bg-raised text-[12.5px] font-medium text-fg transition-all hover:border-line-strong hover:bg-sunken active:scale-[0.99]"
        >
          <MessageSquarePlus size={14} className="text-accent" />
          {t("session.new")}
        </button>
        <div className="relative">
          <Search size={12} className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-faint" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={t("session.search")}
            className="h-7 w-full rounded-lg border border-line bg-canvas pl-7 pr-2 text-[12px] outline-none transition-colors placeholder:text-faint focus:border-accent"
          />
        </div>
      </div>

      <div className="flex items-center justify-between px-3 pb-1 pt-0.5">
        <span className="text-[10px] font-medium uppercase tracking-wider text-faint">{t("session.history")}</span>
        <button
          type="button"
          onClick={() => void refreshHistory()}
          disabled={refreshing}
          aria-busy={refreshing}
          aria-label={t("session.refresh")}
          title={t("session.refresh")}
          className="flex h-4 w-4 shrink-0 items-center justify-center rounded text-faint transition-colors hover:bg-raised hover:text-accent disabled:cursor-wait disabled:opacity-50"
        >
          <RefreshCw size={10} className={cn(refreshing && "anim-spin")} />
        </button>
      </div>

      {/* 会话列表：滚动条静置收起，鼠标进到这列才现形（样式在 globals.css，全局） */}
      <div className="min-h-0 flex-1 overflow-y-auto pb-3 pl-2 pr-3">
        {groups.length === 0 ? (
          <div className="px-2 py-8 text-center text-[12px] text-faint">{t("session.empty")}</div>
        ) : null}
        {groups.map((g) => {
          const folded = isFolded(g.key);
          return (
            <div key={g.key} data-group={g.key} className="group relative mb-2">
              <div
                onClick={() => toggleGroup(g.key)}
                title={g.title || undefined}
                className="flex cursor-pointer items-center gap-1 rounded-md bg-group-bg px-2 py-1 text-[10px] font-medium uppercase tracking-wider text-group transition-colors hover:bg-raised/60 hover:text-fg"
              >
                {folded ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
                <span className="min-w-0 truncate">{g.label}</span>
                <span className="ml-auto flex shrink-0 items-center gap-1.5">
                  <span className="font-mono">{g.list.length}</span>
                  {/* 分类头部的 + 按钮：在这组自己的工作目录下新建任务，而不是当前
                      serve 的那个。stopPropagation 防止触发分类的折叠点击。 */}
                  {g.key !== AMBIENT_WAKE_GROUP ? (
                    <button
                      onClick={(e) => {
                        e.stopPropagation();
                        beginDraft(g.dir || undefined);
                      }}
                      title={t("session.new")}
                      className="rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-raised hover:text-accent group-hover:opacity-100"
                    >
                      <Plus size={12} />
                    </button>
                  ) : null}
                  {/* 分类的删除：清掉这一组全部任务，先问一句再动手。 */}
                  <button
                    onClick={(e) => {
                      e.stopPropagation();
                      setConfirmingGroup(confirmingGroup === g.key ? null : g.key);
                    }}
                    title={t("session.deleteGroup")}
                    className={cn(
                      "rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err group-hover:opacity-100",
                      confirmingGroup === g.key && "opacity-100",
                    )}
                  >
                    <Trash2 size={12} />
                  </button>
                </span>
              </div>
              {confirmingGroup === g.key ? (
                <div
                  className="anim-rise absolute right-1 top-8 z-30 w-56 rounded-lg border border-line bg-surface p-2 shadow-pop"
                  onClick={(e) => e.stopPropagation()}
                >
                  <p className="mb-2 text-[11.5px] leading-snug text-muted">
                    {t("session.confirmDeleteGroup", { label: g.label, n: g.list.length })}
                  </p>
                  <div className="flex justify-end gap-1.5">
                    <button
                      onClick={() => setConfirmingGroup(null)}
                      className="rounded-md px-2 py-1 text-[11.5px] text-muted hover:bg-raised"
                    >
                      {t("common.cancel")}
                    </button>
                    <button
                      onClick={() => {
                        setConfirmingGroup(null);
                        void deleteSessions(g.list.map((s) => s.id));
                      }}
                      className="rounded-md bg-err px-2 py-1 text-[11.5px] text-white hover:opacity-90"
                    >
                      {t("common.delete")}
                    </button>
                  </div>
                </div>
              ) : null}
              {folded ? null : (
                <div className="space-y-0.5">
                  {g.list.map((s) => {
                    const active = s.id === currentID;
                    const view = views[s.id];
                    const wait = awaiting[s.id];
                    const title = s.title || t("session.untitled");
                    return (
                      <div
                        key={s.id}
                        id={`session-${s.id}`}
                        onClick={() => void openSession(s.id)}
                        className={cn(
                          "group/row relative cursor-pointer rounded-lg px-2.5 py-2 transition-colors",
                          active ? "bg-selected" : "hover:bg-raised/60",
                        )}
                      >
                        {/* 选中的短条：绝对定位而不是 border-l-*（与 ToolCard 同一理由），
                            上下各收 1.5 是为了不在圆角处顶出方角 */}
                        {active ? <span className="absolute inset-y-1.5 left-0 w-[2px] rounded-full bg-accent" /> : null}
                        {editing === s.id ? (
                          <div className="flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
                            <input
                              autoFocus
                              value={draft}
                              onChange={(e) => setDraft(e.target.value)}
                              onKeyDown={(e) => {
                                if (e.key === "Enter") commitEdit(s);
                                if (e.key === "Escape") setEditing(null);
                              }}
                              className="h-6 w-full rounded border border-accent/60 bg-canvas px-1.5 text-[12px] outline-none"
                            />
                            <button onClick={() => commitEdit(s)} className="text-ok">
                              <Check size={13} />
                            </button>
                            <button onClick={() => setEditing(null)} className="text-faint">
                              <X size={13} />
                            </button>
                          </div>
                        ) : (
                          <>
                            <div className="flex items-center gap-1.5">
                              {s.status === "running" ? (
                                // 执行中用转圈：闪烁小点看着像"要点了才动"，转圈才是"正在跑"。
                                <Spin className="text-accent"><Loader size={12} /></Spin>
                              ) : s.status === "error" ? (
                                // 上一回合失败了：红叉，和在对话里读到的失败是同一件事。
                                <span className="flex shrink-0" title={t("session.failed")}>
                                  <XCircle size={13} className="text-err" />
                                </span>
                              ) : s.status === "waiting" ? (
                                <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-warn" />
                              ) : (
                                // 空闲就是跑完了（失败会停在 error），历史里给一颗绿勾。
                                <span className="flex shrink-0" title={t("session.done")}>
                                  <CheckCircle2 size={13} className="text-ok" />
                                </span>
                              )}
                              <span className={cn("min-w-0 flex-1 truncate text-[12.5px]", active ? "text-fg" : "text-muted")}>{title}</span>
                              <span className="shrink-0 text-[10px] text-faint">{fmtWhen(s.updatedAt)}</span>
                            </div>
                            <div className="mt-0.5 flex min-w-0 items-center gap-1 pl-3 font-mono text-[10.5px] text-faint">
                              <span className="min-w-0 truncate">
                                {s.agent}
                                {s.model ? ` · ${shortRef(s.model)}` : ""}
                                {s.parentID ? " · ⑂" : ""}
                              </span>
                              {/* 这一条卡在一个人身上。浏览器那条事件流喂不起所有会话，别处
                                  问出去的问题不会自己开口，所以把它钉在这一行上：点进去就是
                                  那张本来该由用户回答的卡片。当前这条不标 —— 问题就摆在脸上。 */}
                              {wait && !active ? (
                                <span
                                  className="ml-auto shrink-0 rounded border border-warn/40 px-1 text-[9.5px] text-warn"
                                  title={wait.asking || t("session.awaiting")}
                                >
                                  {t("session.awaiting")}
                                </span>
                              ) : null}
                              {/* 正在执行：第二行最右一颗呼吸的蓝点（固定蓝，四套主题都读成"在跑"）。 */}
                              {s.status === "running" ? (
                                <span aria-hidden="true" className="ml-auto h-1.5 w-1.5 shrink-0 rounded-full bg-[#3b82f6] anim-breathe" />
                              ) : null}
                            </div>

                            <div
                              className="absolute right-1.5 top-1.5 hidden items-center gap-0.5 rounded-md border border-line bg-surface px-0.5 py-0.5 shadow-raise group-hover/row:flex"
                              onClick={(e) => e.stopPropagation()}
                            >
                              <button
                                onClick={() => void setView(s.id, { pinned: !view?.pinned })}
                                title={t(view?.pinned ? "session.unpin" : "session.pin")}
                                className={cn(
                                  "rounded p-1 hover:bg-raised hover:text-fg",
                                  view?.pinned ? "text-accent" : "text-faint",
                                )}
                              >
                                <Pin size={11} />
                              </button>
                              <button
                                onClick={() => void setView(s.id, { archived: !view?.archived })}
                                title={t(view?.archived ? "session.unarchive" : "session.archive")}
                                className={cn(
                                  "rounded p-1 hover:bg-raised hover:text-fg",
                                  view?.archived ? "text-accent" : "text-faint",
                                )}
                              >
                                <Archive size={11} />
                              </button>
                              <button onClick={() => startEdit(s)} title={t("session.rename")} className="rounded p-1 text-faint hover:bg-raised hover:text-fg">
                                <Pencil size={11} />
                              </button>
                              <button onClick={() => void forkSession(s.id)} title={t("session.fork")} className="rounded p-1 text-faint hover:bg-raised hover:text-fg">
                                <GitBranch size={11} />
                              </button>
                              <button
                                onClick={() => setConfirming(confirming === s.id ? null : s.id)}
                                title={t("session.delete")}
                                className="rounded p-1 text-faint hover:bg-err-soft hover:text-err"
                              >
                                <Trash2 size={11} />
                              </button>
                            </div>

                            {confirming === s.id ? (
                              <div
                                className="anim-rise absolute right-1 top-9 z-20 w-44 rounded-lg border border-line bg-surface p-2 shadow-pop"
                                onClick={(e) => e.stopPropagation()}
                              >
                                <p className="mb-2 text-[11.5px] leading-snug text-muted">{t("session.confirmDelete")}</p>
                                <div className="flex justify-end gap-1.5">
                                  <button
                                    onClick={() => setConfirming(null)}
                                    className="rounded-md px-2 py-1 text-[11.5px] text-muted hover:bg-raised"
                                  >
                                    {t("common.cancel")}
                                  </button>
                                  <button
                                    onClick={() => {
                                      setConfirming(null);
                                      void deleteSession(s.id);
                                    }}
                                    className="rounded-md bg-err px-2 py-1 text-[11.5px] text-white hover:opacity-90"
                                  >
                                    {t("common.delete")}
                                  </button>
                                </div>
                              </div>
                            ) : null}
                          </>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          );
        })}

        {missingFailedTasks.length ? (
          <div className="group relative mb-2" data-group="ambient:failed">
            <div className="flex items-center gap-1 rounded-md bg-group-bg px-2 py-1 text-[10px] font-medium uppercase tracking-wider text-group">
              <XCircle size={12} className="shrink-0 text-err" />
              <span className="min-w-0 truncate">{t("tasks.failedTasks")}</span>
              <span className="ml-auto font-mono">{missingFailedTasks.length}</span>
            </div>
            <div className="space-y-0.5">
              {missingFailedTasks.map((task) => (
                <div
                  key={task.id}
                  className="group/failed relative rounded-lg transition-colors hover:bg-raised/60"
                >
                  <button
                    type="button"
                    onClick={() => void ambientOpenTasks()}
                    title={t("tasks.title")}
                    className="w-full cursor-pointer rounded-lg px-2.5 py-2 pr-8 text-left"
                  >
                    <div className="flex items-center gap-1.5">
                      <XCircle size={13} className="shrink-0 text-err" />
                      <span className="min-w-0 flex-1 truncate text-[12.5px] text-muted">{task.input || task.sessionID || task.id}</span>
                      <span className="shrink-0 text-[10px] text-faint">{fmtWhen(task.updatedAt)}</span>
                    </div>
                    <div className="mt-0.5 truncate pl-3 text-[10.5px] text-faint">
                      {task.resultBrief || task.progress || t("tasks.statusFailed")}
                    </div>
                  </button>
                  <button
                    type="button"
                    onClick={() => setConfirmingFailedTask(confirmingFailedTask === task.id ? null : task.id)}
                    title={t("tasks.delete")}
                    aria-label={t("tasks.delete")}
                    disabled={deletingFailedTask !== null}
                    className={cn(
                      "absolute right-1 top-1/2 -translate-y-1/2 rounded p-1 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err focus:opacity-100 group-hover/failed:opacity-100 disabled:cursor-not-allowed",
                      (confirmingFailedTask === task.id || deletingFailedTask === task.id) && "opacity-100",
                    )}
                  >
                    {deletingFailedTask === task.id ? <Loader size={11} className="animate-spin" /> : <Trash2 size={11} />}
                  </button>
                  {confirmingFailedTask === task.id ? (
                    <div
                      className="anim-rise absolute right-1 top-8 z-30 w-48 rounded-lg border border-line bg-surface p-2 shadow-pop"
                      onClick={(e) => e.stopPropagation()}
                    >
                      <p className="mb-2 text-[11.5px] leading-snug text-muted">{t("tasks.confirmDelete")}</p>
                      <div className="flex justify-end gap-1.5">
                        <button
                          onClick={() => setConfirmingFailedTask(null)}
                          className="rounded-md px-2 py-1 text-[11.5px] text-muted hover:bg-raised"
                        >
                          {t("common.cancel")}
                        </button>
                        <button
                          onClick={() => void deleteFailedTask(task)}
                          className="rounded-md bg-err px-2 py-1 text-[11.5px] text-white hover:opacity-90"
                        >
                          {t("common.delete")}
                        </button>
                      </div>
                    </div>
                  ) : null}
                </div>
              ))}
            </div>
          </div>
        ) : null}
      </div>
    </aside>
  );
}

function isInView(el: Element): boolean {
  const parent = el.closest(".overflow-y-auto");
  if (!parent) return true;
  const r = el.getBoundingClientRect();
  const p = parent.getBoundingClientRect();
  return r.top >= p.top && r.bottom <= p.bottom;
}

export function SidebarSkeleton() {
  return (
    <div className="space-y-2 p-3">
      {[0, 1, 2].map((i) => (
        <div key={i} className="h-9 animate-pulse rounded-lg bg-raised/60" />
      ))}
      <Spin className="mx-auto text-faint"><Loader size={14} /></Spin>
    </div>
  );
}
