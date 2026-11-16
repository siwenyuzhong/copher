"use client";

import { useEffect, useMemo, useState } from "react";
import {
  Archive,
  Check,
  ChevronDown,
  ChevronRight,
  GitBranch,
  Loader,
  MessageSquarePlus,
  Pencil,
  Pin,
  Search,
  Trash2,
  X,
} from "lucide-react";
import { cn } from "./ui";
import { baseName, commonAncestor, fmtWhen, shortRef } from "@/lib/format";
import { COLLAPSED_KEY, readJSON, useStore } from "@/store/useStore";
import type { Session } from "@/lib/types";

const STATUS_DOT: Record<string, string> = {
  running: "bg-accent animate-pulse",
  waiting: "bg-warn",
  error: "bg-err",
  idle: "bg-line-strong",
};

// 侧栏上摆的三摞：置顶、各项目、已归档。形状一样，所以渲染只走一条路。
interface ShownGroup {
  key: string;
  label: string;
  title: string;
  list: Session[];
}

const ARCHIVED = "archived";

function byNewest(a: Session, b: Session): number {
  return b.updatedAt > a.updatedAt ? 1 : b.updatedAt < a.updatedAt ? -1 : 0;
}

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
  const forkSession = useStore((s) => s.forkSession);
  const setView = useStore((s) => s.setView);

  const [query, setQuery] = useState("");
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState("");
  const [confirming, setConfirming] = useState<string | null>(null);
  const [showArchived, setShowArchived] = useState(false);
  const [collapsed, setCollapsed] = useState<string[]>([]);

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

  const groups = useMemo(() => {
    const q = query.trim().toLowerCase();
    const filtered = q
      ? sessions.filter(
          (s) => (s.title || "").toLowerCase().includes(q) || s.id.toLowerCase().includes(q) || (s.model || "").toLowerCase().includes(q),
        )
      : sessions;

    const pinned: Session[] = [];
    const archived: Session[] = [];
    // 归档优先于置顶：一条被收起来的会话同时出现在顶上那摞里，等于没归档。
    const byProject = new Map<string, Session[]>();
    for (const s of filtered) {
      const v = views[s.id];
      if (v?.archived) {
        archived.push(s);
        continue;
      }
      if (v?.pinned) {
        pinned.push(s);
        continue;
      }
      const key = s.projectID || s.location || "default";
      const list = byProject.get(key);
      if (list) list.push(s);
      else byProject.set(key, [s]);
    }

    // 组名要让人看出是哪个项目，而 projectID 是一串哈希：优先用会话自带的目录，
    // 一个项目横跨几个子目录时命名到它们共同的祖先上。
    function nameOf(key: string, list: Session[]): { label: string; title: string } {
      const ancestor = commonAncestor(list.map((s) => s.location));
      if (ancestor) return { label: baseName(ancestor) || ancestor, title: ancestor };
      if (workdir) return { label: baseName(workdir), title: workdir };
      return { label: shortRef(key) || key, title: key };
    }

    const projects: ShownGroup[] = [];
    for (const [key, list] of byProject) {
      list.sort(byNewest);
      projects.push({ key, list, ...nameOf(key, list) });
    }
    // 组之间也按最新一条倒排，不然刚聊过的项目会卡在列表中间。
    projects.sort((a, b) => byNewest(a.list[0], b.list[0]));

    const out: ShownGroup[] = [];
    if (pinned.length) {
      pinned.sort(byNewest);
      out.push({ key: "pinned", label: t("session.pinned"), title: "", list: pinned });
    }
    out.push(...projects);
    // 归档这一摞始终只有一个头：点开是它自己展开，平时收着只显示条数。
    if (archived.length) {
      archived.sort(byNewest);
      out.push({ key: ARCHIVED, label: t("session.archived"), title: "", list: archived });
    }
    return out;
  }, [sessions, query, views, workdir, t]);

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
          onClick={beginDraft}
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

      {/* 会话列表：滚动条静置收起，鼠标进到这列才现形（样式在 globals.css，全局） */}
      <div className="min-h-0 flex-1 overflow-y-auto pb-3 pl-2 pr-3">
        {groups.length === 0 ? (
          <div className="px-2 py-8 text-center text-[12px] text-faint">{t("session.empty")}</div>
        ) : null}
        {groups.map((g) => {
          const folded = isFolded(g.key);
          return (
            <div key={g.key} data-group={g.key} className="mb-2">
              <div
                onClick={() => toggleGroup(g.key)}
                title={g.title || undefined}
                className="flex cursor-pointer items-center gap-1 rounded-md px-2 py-1 text-[10px] font-medium uppercase tracking-wider text-faint transition-colors hover:bg-raised/60 hover:text-muted"
              >
                {folded ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
                <span className="min-w-0 truncate">{g.label}</span>
                <span className="ml-auto shrink-0 font-mono">{g.list.length}</span>
              </div>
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
                                <Loader size={12} className="shrink-0 animate-spin text-accent" />
                              ) : (
                                <span className={cn("h-1.5 w-1.5 shrink-0 rounded-full", STATUS_DOT[s.status] || STATUS_DOT.idle)} />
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
      <Loader className="mx-auto animate-spin text-faint" size={14} />
    </div>
  );
}
