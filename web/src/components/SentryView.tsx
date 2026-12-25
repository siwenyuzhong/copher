"use client";

import { useCallback, useEffect, useState } from "react";
import { Radar, ShieldCheck, ShieldOff, Trash2 } from "lucide-react";
import { cn, EmptyState, Pill, Spinner } from "./ui";
import { ConfirmPopover } from "./ConfirmPopover";
import { api } from "@/lib/api";
import { isDesktopNative } from "@/lib/desktop";
import { fmtWhen } from "@/lib/format";
import { fetchAllTenants } from "@/store/useStore";
import type { Key } from "@/lib/i18n";
import { useStore } from "@/store/useStore";
import type { SentryEvent, SentryState } from "@/lib/types";

// 哨兵Bot 页：与「模型」「定时任务」一样是 C 区的一列（panel === "sentry"），从 A 区
// 「定时任务」下面点开。标题、关闭、巡逻开关都在 C 区那条标题带上（桌面壳里在顶栏的
// 面板槽位里），这里只管内容。
//
// 它回答的是「我不在的时候它做了什么」：上面是开关与上一次巡逻，往下是逐条留痕。
// 记录读自服务端而非本地：进程重启过、会话被删掉之后，这份账仍然查得到，那正是
// 这个入口存在的理由。

const KIND_TONE: Record<string, "accent" | "ok" | "err" | "muted"> = {
  nudged: "accent",
  resolved: "ok",
  failed: "err",
};

const KIND_KEY: Record<string, Key> = {
  nudged: "sentry.kind.nudged",
  resolved: "sentry.kind.resolved",
  failed: "sentry.kind.failed",
};

// 一次巡逻在空闲的库上 20ms 就回来了。转圈只闪一帧，看起来像点了没反应，
// 所以「巡逻中」这段状态给它一个最小停留：真实的几秒巡逻不受影响，快的补足。
const MIN_SCAN_MS = 700;

// 一次巡逻的报告只在这里出现：它是"刚刚看了一眼"的即时答案，不进留痕表。
function reportLine(rep: NonNullable<SentryState["last"]>, t: (k: Key, v?: Record<string, string | number>) => string): string {
  const parts = [t("sentry.scanned", { n: rep.scanned })];
  if (rep.nudged?.length) parts.push(t("sentry.nudged", { n: rep.nudged.length }));
  if (rep.skipped?.length) parts.push(t("sentry.skipped", { n: rep.skipped.length }));
  return parts.join(" · ");
}

// 这一页的开关真值在 store 的 sentryEnabled 上：C 区标题带那颗按钮（PanelHost 里
// 画的）与正文里的滑块读它写它，面板层的 fetch 负责把它对齐服务端。两处各存一份
// 就一定会有一天一边说"巡逻中"一边说"已暂停"。
// 初值是 null：还没读到服务端时标题带不画开关，免得先闪一个错的。
// 巡逻那面旗（sentryScanning）同在 store 上，正文那颗与标题带那颗同时亮起。
function SentrySwitch() {
  const t = useStore((s) => s.t);
  const enabled = useStore((s) => s.sentryEnabled);
  const toggleSentry = useStore((s) => s.toggleSentry);
  // 还没读到服务端、或当前这份服务没构建哨兵：不给一颗会动但不知真值的开关。
  if (enabled === null) return null;
  return (
    <button
      role="switch"
      aria-checked={enabled}
      onClick={() => void toggleSentry(!enabled)}
      title={enabled ? t("sentry.off") : t("sentry.on")}
      className={cn(
        "relative h-5 w-9 shrink-0 rounded-full border transition-colors",
        enabled ? "border-accent/60 bg-accent-soft" : "border-line bg-sunken",
      )}
    >
      <span
        className={cn(
          "absolute top-0.5 h-4 w-4 rounded-full shadow transition-all",
          enabled ? "left-[18px] bg-accent" : "left-0.5 bg-line-strong",
        )}
      />
    </button>
  );
}

export function SentryPanel() {
  const t = useStore((s) => s.t);
  const openSession = useStore((s) => s.openSession);
  const sessions = useStore((s) => s.sessions);
  const enabled = useStore((s) => s.sentryEnabled);
  const setSentryEnabled = useStore((s) => s.setSentryEnabled);
  const scanning = useStore((s) => s.sentryScanning);
  const setScanning = useStore((s) => s.setSentryScanning);
  const reloadTick = useStore((s) => s.sentryReload);

  const [state, setState] = useState<SentryState | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  // 桌面原生壳里标题与开关都上顶栏那颗槽位（与 C 区面板标题同一水平），
  // 这一页就不自带宽 40px 的那条。浏览器与手机壳没有槽位，仍用自带的那条。
  const [desktop, setDesktop] = useState(false);
  const [confirmID, setConfirmID] = useState<string | null>(null);
  const [confirmEl, setConfirmEl] = useState<HTMLElement | null>(null);
  const [deleting, setDeleting] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);

  const reload = useCallback(async () => {
    setLoading(true);
    try {
      const next = await fetchAllTenants<SentryState>("/api/sentry");
      setState(next);
      setError(null);
      // 服务端这一份是权威的：开关状态带回来给 C 区标题带用。
      setSentryEnabled(next?.available === false ? null : next?.enabled ?? null);
    } catch (e) {
      setError(String((e as Error)?.message || e));
    } finally {
      setLoading(false);
    }
  }, [setSentryEnabled]);

  // 每开一次刷新一次，标题带发了「立即巡逻」也刷新一次：这一页全部的价值在"最新"，
  // 缓存的账目没有意义。
  useEffect(() => {
    void reload();
    // 离开这一页（关掉面板、切到别处）时把开关状态收回去：下次打开是刚拉的新账。
    return () => setSentryEnabled(null);
  }, [reload, reloadTick, setSentryEnabled]);

  // 巡逻期间锁住两个入口（正文按钮与标题带按钮）：放连点会把好几轮巡逻堆在队列
  // 里。锁放在 store 上，因为按钮在 PanelHost 里画。
  const scan = useCallback(async () => {
    const started = Date.now();
    setScanning(true);
    try {
      await api("/api/sentry/run", { method: "POST" });
      await reload();
    } catch (e) {
      useStore.getState().toast(String((e as Error)?.message || e), "error");
    } finally {
      const held = Date.now() - started;
      if (held < MIN_SCAN_MS) await new Promise((r) => setTimeout(r, MIN_SCAN_MS - held));
      setScanning(false);
    }
  }, [reload, setScanning]);

  // 留痕里的会话可能已经删了：那时不跳转，但仍要把当时的标题留着当凭证。
  const known = new Set(sessions.map((s) => s.id));
  const events = state?.events ?? [];

  const removeEvent = useCallback(async (id: string) => {
    setDeleting(true);
    setConfirmID(null);
    try {
      await api(`/api/sentry/events/${encodeURIComponent(id)}`, { method: "DELETE" });
      await reload();
      useStore.getState().toast(t("sentry.deleted"));
    } catch (e) {
      useStore.getState().toast(String((e as Error)?.message || e), "error");
    } finally {
      setDeleting(false);
    }
  }, [reload, t]);

  return (
    <section data-wallpaper-zone="c" className="wallpapered flex h-full min-h-0 flex-col bg-zone-b" aria-label={t("nav.sentry")}>
      {/* 浏览器壳没有顶栏槽位，标题与开关留在这一条；桌面壳里它们上了顶栏，
          这条整根不画，免得正文顶上多出一行空白与一道分隔线。 */}
      {desktop ? null : (
        <header className="flex h-10 shrink-0 items-center gap-2 border-b border-line bg-zone-b px-3.5">
          <Radar size={15} className={cn("shrink-0", enabled ? "text-accent" : "text-faint")} />
          <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-fg">{t("nav.sentry")}</span>
          <SentrySwitch />
        </header>
      )}

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto w-full max-w-[860px] px-4 py-4">
          {state?.available === false ? (
            <EmptyState icon={<ShieldOff size={22} />} text={t("sentry.unavailable")} />
          ) : !state ? (
            <div className="flex justify-center py-10">
              <Spinner size={14} />
            </div>
          ) : (
            <>
              <p className="text-[12.5px] leading-relaxed text-muted">{t("sentry.intro")}</p>

              <div className="mt-3 flex flex-wrap items-center gap-2">
                <span className="min-w-0 flex-1 truncate text-[11.5px] text-faint">
                  {state.last
                    ? `${t("sentry.lastPass")} · ${fmtWhen(state.last.at)} · ${reportLine(state.last, t)}`
                    : t("sentry.never")}
                </span>

                {/* 「立即巡逻」与开关都在标题带上（桌面壳在顶栏槽位、浏览器在下面那条），
                    正文里不重复：这一页只有一个动作，它属于那一列的头。这里只报
                    「上次巡逻」——那是正文自己的信息。 */}
                <SentrySwitch />
              </div>

              <div className="mt-5 flex items-center gap-2 border-t border-line pt-3">
                <ShieldCheck size={13} className="shrink-0 text-faint" />
                <span className="text-[11.5px] font-medium uppercase tracking-wider text-faint">{t("sentry.trail")}</span>
                {events.length ? <span className="font-mono text-[11px] text-faint">{events.length}</span> : null}
              </div>

              {error ? (
                <EmptyState text={`${t("sentry.loadFailed")}: ${error}`} />
              ) : loading && !state ? (
                <div className="flex justify-center py-8">
                  <Spinner size={14} />
                </div>
              ) : events.length === 0 ? (
                <div className="flex flex-col items-center justify-center gap-1.5 py-12 text-center text-[12.5px] text-faint">
                  <Radar size={22} />
                  <span>{t("sentry.trailEmpty")}</span>
                  <span className="max-w-[360px] text-[11.5px] leading-relaxed">{t("sentry.trailEmptyHint")}</span>
                </div>
              ) : (
                <ul className="mt-2 space-y-1">
                  {events.map((e: SentryEvent) => (
                    <li
                      key={e.id}
                      className={cn(
                        "group relative rounded-lg border border-line px-2.5 py-2 transition-colors",
                        known.has(e.sessionID) ? "hover:bg-raised/60" : "opacity-70",
                      )}
                    >
                      <div className="flex items-end gap-1.5">
                      <button
                        onClick={() => {
                          if (!known.has(e.sessionID)) return;
                          // 点的是会话：那一列该让位了。openSession 自己会关掉哨兵这一列，
                          // 这里不再多一句。
                          void openSession(e.sessionID);
                        }}
                        title={known.has(e.sessionID) ? t("sentry.openSession") : t("sentry.sessionGone")}
                        className={cn(
                          "min-w-0 flex-1 text-left",
                          known.has(e.sessionID) ? "" : "cursor-default",
                        )}
                      >
                        <div className="flex items-center gap-1.5">
                          <Pill tone={KIND_TONE[e.kind] ?? "muted"}>
                            {KIND_KEY[e.kind] ? t(KIND_KEY[e.kind]) : e.kind}
                          </Pill>
                          {e.round > 0 ? (
                            <span className="font-mono text-[10.5px] text-faint">{t("sentry.round", { n: e.round })}</span>
                          ) : null}
                          <span className="min-w-0 flex-1 truncate text-[12.5px] text-fg">
                            {e.sessionTitle || e.sessionID}
                          </span>
                          <span className="shrink-0 font-mono text-[10.5px] text-faint">{fmtWhen(e.createdAt)}</span>
                        </div>
                        {e.text ? (
                          <div className="mt-1 line-clamp-2 pl-0.5 text-[11.5px] leading-snug text-muted">{e.text}</div>
                        ) : null}
                        {e.open?.length ? (
                          <div className="mt-1 flex flex-wrap items-center gap-1 pl-0.5">
                            <span className="font-mono text-[10.5px] text-faint">
                              {t("sentry.openTasks", { n: e.open.length })}
                            </span>
                            {e.open.slice(0, 4).map((k) => (
                              <span
                                key={k.id}
                                className="max-w-[180px] truncate rounded border border-line bg-sunken px-1 py-0.5 text-[10.5px] text-muted"
                              >
                                {k.subject}
                              </span>
                            ))}
                            {e.open.length > 4 ? <span className="text-[10.5px] text-faint">…</span> : null}
                          </div>
                        ) : null}
                      </button>
                      <button
                        type="button"
                        disabled={deleting}
                        onClick={(ev) => {
                          setConfirmID(e.id);
                          setConfirmEl(ev.currentTarget);
                        }}
                        title={t("sentry.delete")}
                        aria-label={t("sentry.delete")}
                        className="mb-0.5 shrink-0 rounded p-1 text-faint opacity-0 transition-opacity hover:bg-raised hover:text-err group-hover:opacity-100 focus:opacity-100"
                      >
                        <Trash2 size={12} />
                      </button>
                      </div>
                      {confirmID === e.id ? (
                        <ConfirmPopover
                          anchorEl={confirmEl}
                          message={<p className="mb-2 text-[11.5px] leading-snug text-muted">{t("sentry.confirmDelete")}</p>}
                          onCancel={() => setConfirmID(null)}
                          onConfirm={() => void removeEvent(e.id)}
                          cancelLabel={t("common.cancel")}
                          deleteLabel={t("common.delete")}
                          width={224}
                        />
                      ) : null}
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
        </div>
      </div>
    </section>
  );
}
