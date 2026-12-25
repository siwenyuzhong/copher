"use client";

import { useMemo, useRef, useState, type TouchEvent } from "react";
import { ArrowDown, CheckCircle2, ChevronDown, ChevronRight, GitBranch, Loader, MessageSquare, Pin, Plus, Search, Trash2, XCircle } from "lucide-react";
import { cn, btnDanger, btnGhost, Pill, Spin, Spinner } from "@/components/ui";
import { AMBIENT_WAKE_GROUP, JOB_SCHEDULED_GROUP, ARCHIVED, buildSessionGroups } from "@/lib/sessionGroups";
import { useStore } from "@/store/useStore";

// 手机端「任务」tab 在没有打开会话时显示的会话列表。
// 点开某条会话即调用 openSession，ChatPanel 接管对话；返回时回到这个列表。
export function MobileSessionList() {
  const t = useStore((s) => s.t);
  const sessions = useStore((s) => s.sessions);
  const views = useStore((s) => s.views);
  const workdir = useStore((s) => s.workdir);
  const scratchWorkspace = useStore((s) => s.scratchWorkspace);
  const awaiting = useStore((s) => s.awaiting);
  const currentID = useStore((s) => s.currentID);
  const openSession = useStore((s) => s.openSession);
  const beginDraft = useStore((s) => s.beginDraft);
  const deleteSession = useStore((s) => s.deleteSession);
  const forkSession = useStore((s) => s.forkSession);
  // 下拉刷新：桌面端删掉一条会话后，手机不必退出再进来才看到。这里整段手势
  // 只在列表已经滚到顶时才接管，避免和在列表中间的正常滚动打架。
  const refreshAll = useStore((s) => s.refreshSessionsAll);
  const pullStartY = useRef<number | null>(null);
  const pullRef = useRef(0);
  const [pull, setPull] = useState(0);
  const [refreshing, setRefreshing] = useState(false);
  const PULL_THRESHOLD = 64;

  function onTouchStart(e: TouchEvent<HTMLDivElement>) {
    if (refreshing || e.currentTarget.scrollTop > 0) return;
    pullStartY.current = e.touches[0].clientY;
  }

  function onTouchMove(e: TouchEvent<HTMLDivElement>) {
    if (pullStartY.current === null || refreshing) return;
    const delta = e.touches[0].clientY - pullStartY.current;
    // 只有往下拉才响应；往上或微小抖动忽略。阻尼 0.5 让手感不至于太轻飘。
    const next = delta > 0 ? Math.min(delta * 0.5, PULL_THRESHOLD * 1.5) : 0;
    pullRef.current = next;
    setPull(next);
  }

  async function onTouchEnd() {
    if (pullStartY.current === null) return;
    pullStartY.current = null;
    const shouldRefresh = pullRef.current >= PULL_THRESHOLD;
    pullRef.current = 0;
    setPull(0);
    if (!shouldRefresh || refreshing) return;
    setRefreshing(true);
    try {
      await refreshAll();
    } finally {
      setRefreshing(false);
    }
  }

  const [query, setQuery] = useState("");
  const [confirming, setConfirming] = useState<string | null>(null);
  // 归档默认收起，其余默认展开；点组头切换。搜索时让所有组展开，避免搜出来的条目被藏住。
  const [toggled, setToggled] = useState<string[]>([]);
  const searching = query.trim() !== "";
  function isFolded(key: string) {
    if (searching) return false;
    const explicit = toggled.includes(key);
    if (key === ARCHIVED) return explicit ? false : true;
    return explicit;
  }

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
        scheduledLabel: t("nav.jobs"),
        // 与 Sidebar 同因：不传就用那份中文兜底，英文界面下组头会单独变中文。
        currentLabel: t("session.currentTasks"),
        tempLabel: t("session.tempSessions"),
        scratchWorkspace,
      }),
    [sessions, views, workdir, query, t, scratchWorkspace],
  );

  function toggleGroup(key: string) {
    setToggled((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]));
  }

  return (
    <div
      className="flex h-full flex-col overflow-y-auto overscroll-contain [scrollbar-gutter:stable_both-edges]"
      onTouchStart={onTouchStart}
      onTouchMove={onTouchMove}
      onTouchEnd={() => void onTouchEnd()}
      onTouchCancel={() => { pullStartY.current = null; pullRef.current = 0; setPull(0); }}
    >
      {/* 下拉刷新指示器：跟着手指位移，松手超过阈值后转成转圈。 */}
      <div
        className="flex shrink-0 items-center justify-center overflow-hidden text-faint transition-[height] duration-150"
        style={{ height: refreshing ? 36 : pull }}
      >
        {refreshing ? (
          <span className="flex items-center gap-1.5 text-[12px]">
            <Spinner size={13} /> {t("tasks.refreshing")}
          </span>
        ) : pull >= PULL_THRESHOLD ? (
          <span className="flex items-center gap-1.5 text-[12px] text-accent">
            <ArrowDown size={13} /> {t("tasks.release")}
          </span>
        ) : pull > 0 ? (
          <span className="flex items-center gap-1.5 text-[12px]">
            <ArrowDown size={13} /> {t("tasks.pull")}
          </span>
        ) : null}
      </div>
      {/* 不再用 sticky top-0：TopBar 在文档流里，内部容器贴到主区顶部就会盖住它
          （logo 和中英文切换按钮因此消失）。改为普通文档流，滚动时顶栏留在原处。 */}
      <div className="shrink-0 space-y-2 border-b border-line bg-surface/60 px-3 py-3">
        <div className="relative mx-auto w-full max-w-md">
          <Search size={14} className="absolute left-2.5 top-1/2 -translate-y-1/2 text-faint" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={t("session.search")}
            className="h-9 w-full rounded-lg border border-line bg-sunken pl-8 pr-2 text-[13px] outline-none placeholder:text-faint focus:border-accent"
          />
        </div>
      </div>

      <div className="flex-1 px-3 py-3">
        <div className="mx-auto w-full max-w-md">
        {groups.length === 0 ? (
          <div className="flex flex-col items-center gap-2 py-14 text-center">
            <div className="flex h-12 w-12 items-center justify-center rounded-2xl border border-line bg-surface">
              <MessageSquare size={20} className="text-faint" />
            </div>
            <p className="text-[13px] text-muted">{t("session.empty")}</p>
          </div>
        ) : (
          <div className="space-y-3">
            {groups.map((g) => {
              const folded = isFolded(g.key);
              return (
                <div key={g.key}>
                  <div
                    onClick={() => toggleGroup(g.key)}
                    title={g.title || undefined}
                    className="flex cursor-pointer items-center gap-1.5 px-1 py-1 text-[11px] font-semibold uppercase tracking-wide text-faint"
                  >
                    {folded ? <ChevronRight size={12} /> : <ChevronDown size={12} />}
                    <span className="min-w-0 truncate">{g.label}</span>
                    <span className="font-mono">{g.list.length}</span>
                    {/* 只能按分类新建：目录取自该组会话的共同工作目录，确保任务落在电脑上的
                        对应目录，而不是 serve 的当前目录。点 + 不触发展开/折叠。 */}
                    {g.key !== AMBIENT_WAKE_GROUP && g.key !== JOB_SCHEDULED_GROUP ? (
                      <button
                        onClick={(e) => {
                          e.stopPropagation();
                          beginDraft(g.dir || undefined);
                        }}
                        title={t("session.new")}
                        className="ml-auto rounded p-1 text-muted hover:bg-raised hover:text-accent"
                      >
                        <Plus size={14} />
                      </button>
                    ) : null}
                  </div>
                  {folded ? null : (
                    <div className="mt-1 space-y-1.5">
                      {g.list.map((s) => {
                        const waiting = awaiting[s.id];
                        const active = s.id === currentID;
                        return (
                          <div
                            key={s.id}
                            onClick={() => void openSession(s.id)}
                            className={cn(
                              "rounded-lg border bg-surface px-3 py-2.5 transition-colors",
                              active ? "border-accent bg-accent-soft" : "border-line",
                            )}
                          >
                            <div className="flex items-center gap-2">
                              {s.status === "running" ? (
                                // 执行中用转圈：闪烁小点看着像"要点了才动"，转圈才是"正在跑"。
                                <Spin className="text-accent"><Loader size={12} /></Spin>
                              ) : s.status === "error" ? (
                                // 和桌面版一致：上一回合失败给一颗红叉。
                                <span className="flex shrink-0" title={t("session.failed")}>
                                  <XCircle size={13} className="text-err" />
                                </span>
                              ) : s.status === "waiting" ? (
                                <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-warn" />
                              ) : (
                                // 和桌面版一致：空闲即跑完（失败会停在 error），历史里给一颗绿勾。
                                <span className="flex shrink-0" title={t("session.done")}>
                                  <CheckCircle2 size={13} className="text-ok" />
                                </span>
                              )}
                              {views[s.id]?.pinned ? <Pin size={11} className="shrink-0 text-warn" /> : null}
                              <span className="truncate text-[13px] font-medium text-fg">{s.title || t("session.untitled")}</span>
                              {waiting?.permissions > 0 ? (
                                <Pill tone="warn">{waiting.permissions}</Pill>
                              ) : null}
                            </div>
                            <div className="mt-1 flex items-center gap-2 text-[11px] text-faint">
                              <span className="truncate">{s.model}</span>
                              <span className="text-line">·</span>
                              <span className="truncate">{fmtTime(s.updatedAt)}</span>
                            </div>

                            {confirming === s.id ? (
                              <div className="mt-2 flex gap-2" onClick={(e) => e.stopPropagation()}>
                                <button
                                  onClick={() => void deleteSession(s.id)}
                                  className={cn(btnDanger, "flex-1 justify-center")}
                                >
                                  {t("session.delete")}
                                </button>
                                <button onClick={() => setConfirming(null)} className={cn(btnGhost, "flex-1 justify-center")}>
                                  {t("common.cancel")}
                                </button>
                              </div>
                            ) : (
                              <div className="mt-2 flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
                                <button
                                  onClick={() => void forkSession(s.id)}
                                  className={cn(btnGhost, "px-2 py-1")}
                                  title={t("session.fork")}
                                >
                                  <GitBranch size={12} />
                                </button>
                                <button
                                  onClick={() => setConfirming(s.id)}
                                  className={cn(btnGhost, "px-2 py-1 text-err")}
                                  title={t("session.delete")}
                                >
                                  <Trash2 size={12} />
                                </button>
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
        </div>
      </div>
    </div>
  );
}

function fmtTime(iso: string): string {
  try {
    const d = new Date(iso);
    const now = Date.now();
    const diff = now - d.getTime();
    if (diff < 60_000) return "刚刚";
    if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`;
    if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`;
    return `${d.getMonth() + 1}/${d.getDate()}`;
  } catch {
    return "";
  }
}
