"use client";

import { Archive, Check, ChevronRight, Circle, Loader, MoreHorizontal, Pencil, Pin, PinOff, Trash2, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { cn, Spin } from "./ui";
import { fmtWhen } from "@/lib/format";
import { useStore } from "@/store/useStore";
import type { Session, SessionView, Waiting } from "@/lib/types";

export interface SessionRowProps {
  s: Session;
  active: boolean;
  wait: Waiting | undefined;
  view: SessionView | undefined;
  draft: string | null;
  // 删除确认：状态在调用方（Sidebar）手里，因为它同时管列表里和钉住的那一份；
  // 行里自己再存一份，就会出现菜单关了、确认也跟着没了。
  editing: boolean;
  confirming: boolean;
  onOpen: (id: string) => void;
  onStartEdit: (id: string) => void;
  onCommitEdit: (id: string, title: string) => void;
  onCancelEdit: () => void;
  onToggleConfirm: (id: string | null) => void;
  onDelete: (id: string) => void;
  onSetView: (id: string, patch: { pinned?: boolean; archived?: boolean }) => void;
  onFork: (id: string) => void;
}

// 侧栏里一条会话的行。侧栏的各个分组共用这一份，
// 否则两条渲染路径迟早会漂移。操作回调和本地态由调用方传入，因为它是各自的。
export function SessionRow({
  s,
  active,
  wait,
  view,
  draft,
  editing,
  confirming,
  onOpen,
  onStartEdit,
  onCommitEdit,
  onCancelEdit,
  onToggleConfirm,
  onDelete,
  onSetView,
  onFork,
}: SessionRowProps) {
  const t = useStore((s) => s.t);
  const [menuOpen, setMenuOpen] = useState(false);
  // 靠底的行把菜单往上翻：菜单是绝对定位的，往下开会被侧栏的滚动容器裁掉。
  const [menuUp, setMenuUp] = useState(false);
  // 菜单一关就把确认也关掉：留着的话下次点开菜单会直接摆着「删除？」那一问，
  // 而人已经忘了刚才点过删除。取消/关闭就彻底放掉。
  useEffect(() => {
    if (!menuOpen && confirming) onToggleConfirm(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [menuOpen]);
  const [title, setTitle] = useState(s.title || "");
  const rowRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (!editing) return;
    setTitle(s.title || "");
    inputRef.current?.focus();
    inputRef.current?.select();
  }, [editing, s.title]);

  useEffect(() => {
    if (!menuOpen) return;
    const onDocPointer = (e: MouseEvent) => {
      if (rowRef.current && !rowRef.current.contains(e.target as Node)) setMenuOpen(false);
    };
    document.addEventListener("mousedown", onDocPointer);
    return () => document.removeEventListener("mousedown", onDocPointer);
  }, [menuOpen]);

  const waiting = s.status === "waiting" || !!wait;
  const running = s.status === "running";
  // 已结束的历史任务按上一回合结局给点：成功绿、失败红。没有 lastTurnOutcome 的
  // （早先的会话、没跑过回合的）不是「没有状态」，而是「结果未知」——给一个橙黄点，
  // 让它和跑成功的绿点区分开，也不像以前那样干脆什么都不画，看着像漏了一格。
  const outcome =
    s.lastTurnOutcome === "completed" ? "done" : s.lastTurnOutcome === "failed" ? "error" : s.status === "error" ? "error" : "unknown";
  const story = s.title || s.id;

  return (
    <div ref={rowRef} id={`session-${s.id}`} className="group/row relative">
      {editing ? (
        <div className="flex items-center gap-1 rounded-md bg-raised/70 px-1.5 py-1">
          <input
            ref={inputRef}
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") onCommitEdit(s.id, title.trim());
              if (e.key === "Escape") onCancelEdit();
            }}
            className="h-6 min-w-0 flex-1 rounded border border-line bg-surface px-1.5 text-[12px] outline-none focus:border-accent"
          />
          <button
            onClick={() => onCommitEdit(s.id, title.trim())}
            title={t("common.save")}
            aria-label={t("common.save")}
            className="rounded p-0.5 text-faint transition-colors hover:bg-raised hover:text-accent"
          >
            <Check size={12} />
          </button>
          <button
            onClick={onCancelEdit}
            title={t("common.cancel")}
            aria-label={t("common.cancel")}
            className="rounded p-0.5 text-faint transition-colors hover:bg-raised hover:text-fg"
          >
            <X size={12} />
          </button>
        </div>
      ) : (
        // 行分成两块并列的控件，而不是把「任务操作」套在行按钮里。嵌在 button 里的
        // button 是非法结构，点击行为本来就不定，删除确认还会被那一层的关闭逻辑带走。
        // 外层用 items-center 把右侧那两颗控件（名称前的转圈、任务操作按钮）摆到
        // 「名称 + 日期」两行的中线上——它们在视觉上属于整行，而不是某一行的行尾。
        <div
          className={cn(
            "relative flex items-center gap-1 rounded-md px-2 py-1 transition-colors",
            active ? "bg-selected text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
          )}
        >
          {/* 选中标记是标题前一道竖线，而不是把整行文字染成强调色：文字保持正文色更能读。
              竖线与标题首字同列（px-2 之内 0 宽度定位，不挤占行内排版）。 */}
          {active ? <span aria-hidden className="absolute left-0 top-1/2 h-3.5 w-[2px] -translate-y-1/2 rounded-full bg-accent" /> : null}
          {/* 运行中的转圈：锚在整行上而不是标题行里。锚在标题行里时它只能落在标题那行的
              中线上，比标题与日期之间的那条缝高半行；整行里居中正好是那道缝，右侧的
              「任务操作」按钮也在同一条线上。left 让开左侧那道 2px 选中竖条：先在竖条
              右边留出一点空隙，再和标题文字之间留距离，避免转圈贴着竖条挤成一坨。 */}
          {running ? (
            <Spin className="pointer-events-none absolute left-[7px] top-1/2 -translate-y-1/2 text-accent">
              <Loader size={11} />
            </Spin>
          ) : null}
          <button
            onClick={() => onOpen(s.id)}
            title={story}
            // 两行：标题独占第一行（太长就在这一行里截断），时间在第二行。
            // 以前挤成一行时时间贴着右边，正好压在操作按钮上。
            className="flex min-w-0 flex-1 flex-col gap-0.5 text-left text-[12.5px]"
          >
            <span className="flex w-full min-w-0 items-center gap-1.5">
              {/* 正在执行的任务给一个转起来的圆环，一眼看出"还在跑"；等待是静态黄点，
                  结束的任务按结局给绿点（成功）/红点（失败）。
                  转圈不占这一格的布局位：它绝对定位到整行的竖直中线上（标题与日期之间），
                  与右边那颗「任务操作」按钮同高同列。留在 inline 流里会被标题那行的行高
                  往下拽，看着比按钮低半截。 */}
              <span className="flex h-1.5 w-1.5 shrink-0 items-center justify-center">
                {/* 跑起来时这一格留空：转圈挂在整行上（见下面的 Spin），落在标题与日期
                    之间那条水平线上，与右边「任务操作」按钮同高。 */}
                {running ? null : (
                  <span
                    className={cn(
                      "block h-1.5 w-1.5 rounded-full",
                      waiting
                        ? "bg-warn"
                        : outcome === "done"
                          ? "bg-ok"
                          : outcome === "error"
                            ? "bg-err"
                            : "bg-warn/60",
                    )}
                  />
                )}
              </span>
              <span className={cn("min-w-0 flex-1 truncate", (running || waiting) && "text-fg")}>{story}</span>            </span>
            <span className="flex w-full min-w-0 items-center gap-1.5 pl-3">
              {draft === s.id ? (
                <span className="shrink-0 rounded bg-accent-soft px-1 font-mono text-[10px] text-accent">草稿</span>
              ) : (
                <span className="min-w-0 truncate font-mono text-[10px] text-faint">{fmtWhen(s.updatedAt || s.createdAt)}</span>
              )}
            </span>
          </button>
          <button
            onClick={(e) => {
              e.stopPropagation();
              setMenuOpen((v) => {
                const next = !v;
                // 下半屏的行往上开：向下开的话删除确认那几行会被滚动容器裁掉。
                if (next && rowRef.current) {
                  setMenuUp(rowRef.current.getBoundingClientRect().bottom > window.innerHeight * 0.55);
                }
                return next;
              });
            }}
            title={t("session.actions")}
            aria-label={t("session.actions")}
            aria-expanded={menuOpen}
            className={cn(
              // 不上下偏移：外层 items-center 已经把它放在整行中线上，与标题前的转圈
              // 同一条水平线。以前抬这半像素是为了躲开日期行，现在转圈也在这条线上。
              "shrink-0 rounded p-0.5 text-faint transition-opacity hover:bg-raised hover:text-fg",
              menuOpen ? "opacity-100" : "opacity-0 group-hover/row:opacity-100",
            )}
          >
            <MoreHorizontal size={12} />
          </button>
        </div>
      )}

      {menuOpen ? (
        <div
          className={cn(
            "anim-rise absolute right-1 z-30 flex items-center gap-0.5 rounded-lg border border-line bg-surface p-1 shadow-pop",
            menuUp ? "bottom-full mb-1" : "top-full mt-1",
          )}
        >
          <MenuItem
            icon={<Pencil size={12} />}
            label={t("session.rename")}
            onClick={() => {
              setMenuOpen(false);
              onStartEdit(s.id);
            }}
          />
          <MenuItem
            icon={view?.pinned ? <PinOff size={12} /> : <Pin size={12} />}
            label={t(view?.pinned ? "session.unpin" : "session.pin")}
            onClick={() => {
              setMenuOpen(false);
              onSetView(s.id, { pinned: !view?.pinned });
            }}
          />
          <MenuItem
            icon={<ChevronRight size={12} />}
            label={t("session.fork")}
            onClick={() => {
              setMenuOpen(false);
              onFork(s.id);
            }}
          />
          <MenuItem
            icon={view?.archived ? <Check size={12} /> : <Archive size={12} />}
            label={t(view?.archived ? "session.unarchive" : "session.archive")}
            onClick={() => {
              setMenuOpen(false);
              onSetView(s.id, { archived: !view?.archived });
            }}
          />
          <MenuItem
            icon={<Trash2 size={12} />}
            label={t("session.delete")}
            danger
            onClick={() => onToggleConfirm(s.id)}
          />
        </div>
      ) : null}

      {/* 删除确认单独一层：菜单条是横排的图标，塞不下确认这句话。
          它仍贴着菜单出现，且在菜单往上翻时一起翻，否则会被滚动容器裁掉。
          底色用实心的菜单表面（surface）而不是 bg-err-soft：那一档很浅、几乎是透明的，
          叠在侧栏的任务标题上会连下面的字一起看见，确认框像没画出来。危险只由边框
          和那颗红色删除按钮去说。 */}
      {menuOpen && confirming ? (
        <div
          className={cn(
            "anim-rise absolute right-1 z-30 w-40 rounded-md border border-err/50 bg-surface p-1.5 shadow-pop",
            menuUp ? "bottom-full mb-[34px]" : "top-full mt-[34px]",
          )}
        >
          <p className="mb-1.5 text-[11px] leading-snug text-fg">{t("session.confirmDeleteShort")}</p>
          <div className="flex justify-end gap-1">
            <button
              onClick={() => onToggleConfirm(null)}
              className="rounded px-1.5 py-0.5 text-[11px] text-muted hover:bg-raised"
            >
              {t("common.cancel")}
            </button>
            <button
              onClick={() => onDelete(s.id)}
              className="rounded bg-err px-1.5 py-0.5 text-[11px] text-white hover:opacity-90"
            >
              {t("common.delete")}
            </button>
          </div>
        </div>
      ) : null}
    </div>
  );
}

// 菜单项只有图标：横排一条图标带，文字留在 title/aria-label 里给悬停提示与读屏。
function MenuItem({
  icon,
  label,
  onClick,
  danger,
}: {
  icon: React.ReactNode;
  label: string;
  onClick: () => void;
  danger?: boolean;
}) {
  return (
    <button
      onClick={onClick}
      title={label}
      aria-label={label}
      className={cn(
        "flex h-6 w-6 items-center justify-center rounded transition-colors hover:bg-raised",
        danger ? "text-err hover:bg-err-soft" : "text-muted hover:text-fg",
      )}
    >
      {icon}
    </button>
  );
}
