"use client";

import { useEffect } from "react";
import { ShieldCheck, X, Check, ListChecks, Inbox } from "lucide-react";
import { useStore } from "@/store/useStore";
import { cn, btn, btnDanger, btnPrimary, btnGhost, Pill, Spinner } from "@/components/ui";
import { type Key } from "@/lib/i18n";
import type { PermissionRequest } from "@/lib/types";

// 手机端「待办」首页：把所有会话里正在等人审批的权限请求汇总到一屏。
// 桌面端不会渲染这个组件（见 page.tsx 的 md:hidden 守卫），桌面布局不受影响。
export function MobileHome({ ready }: { ready: boolean }) {
  const t = useStore((s) => s.t);
  const mobilePermissions = useStore((s) => s.mobilePermissions);
  const awaiting = useStore((s) => s.awaiting);
  const sessions = useStore((s) => s.sessions);
  const refreshMobilePermissions = useStore((s) => s.refreshMobilePermissions);
  const replyPermissionFor = useStore((s) => s.replyPermissionFor);

  // 进入首页就拉一次；待审批数据也随 awaiting 心跳间接刷新（replyPermissionFor
  // 与 refreshAwaiting 都会触发再拉）。这里只在挂载时补一次首屏，避免空列表闪一下。
  useEffect(() => {
    if (ready) void refreshMobilePermissions();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ready]);

  const waitingSessions = Object.values(awaiting).filter((w) => w.permissions > 0 || w.forms > 0);
  const sessionName = (id: string) => sessions.find((s) => s.id === id)?.title || t("session.untitled");

  return (
    <div className="flex h-full flex-col overflow-y-auto">
      <div className="flex shrink-0 items-center gap-2 border-b border-line bg-surface/60 px-4 py-3">
        <ListChecks size={16} className="text-warn" />
        <span className="text-[14px] font-semibold text-fg">{t("mobile.home")}</span>
        {mobilePermissions.length ? (
          <Pill tone="warn">
            <ShieldCheck size={10} />
            {mobilePermissions.length}
          </Pill>
        ) : null}
      </div>

      <div className="flex-1 px-3 py-3">
        {!ready ? (
          <div className="flex items-center justify-center py-12">
            <Spinner size={18} />
          </div>
        ) : mobilePermissions.length === 0 ? (
          <div className="flex flex-col items-center gap-2 py-14 text-center">
            <div className="flex h-12 w-12 items-center justify-center rounded-2xl border border-line bg-surface">
              <Inbox size={20} className="text-faint" />
            </div>
            <p className="text-[13px] text-muted">{t("mobile.allClear")}</p>
          </div>
        ) : (
          <div className="space-y-2">
            {mobilePermissions.map((req) => (
              <MobilePermissionRow
                key={req.id}
                req={req}
                sessionTitle={sessionName(req.sessionID)}
                onReply={(d) => void replyPermissionFor(req.sessionID, req.id, d)}
                t={t}
              />
            ))}
          </div>
        )}

        {waitingSessions.length > 0 ? (
          <div className="mt-4">
            <div className="mb-1.5 px-1 text-[11px] uppercase tracking-wider text-faint">
              {t("mobile.waitingSessions")}
            </div>
            <div className="space-y-1.5">
              {waitingSessions.map((w) => (
                <div
                  key={w.sessionID}
                  className="flex items-center gap-2 rounded-lg border border-line bg-surface px-3 py-2"
                >
                  <span className="truncate text-[12.5px] text-fg">{sessionName(w.sessionID)}</span>
                  {w.permissions > 0 ? (
                    <Pill tone="warn">
                      {w.permissions} {t("mobile.perm")}
                    </Pill>
                  ) : null}
                  {w.forms > 0 ? (
                    <Pill tone="accent">
                      {w.forms} {t("mobile.form")}
                    </Pill>
                  ) : null}
                </div>
              ))}
            </div>
          </div>
        ) : null}
      </div>
    </div>
  );
}

function MobilePermissionRow({
  req,
  sessionTitle,
  onReply,
  t,
}: {
  req: PermissionRequest;
  sessionTitle: string;
  onReply: (d: string) => void;
  t: (k: Key, vars?: Record<string, string | number>) => string;
}) {
  return (
    <div className="rounded-panel border border-warn/40 bg-surface p-3 shadow-raise">
      <div className="mb-1.5 flex items-center gap-2">
        <ShieldCheck size={14} className="shrink-0 text-warn" />
        <span className="truncate text-[13px] font-medium text-fg">{req.title || t("permission.title")}</span>
      </div>
      <div className="mb-2 flex flex-wrap items-center gap-1.5">
        <Pill tone="muted">{sessionTitle}</Pill>
        <Pill tone="muted">
          <span className="truncate max-w-[160px] block">{req.action}</span>
        </Pill>
      </div>
      {req.resources?.length ? (
        <div className="mb-2.5">
          <div className="text-[10.5px] uppercase tracking-wider text-faint">{t("permission.resources")}</div>
          <ul className="mt-0.5 max-h-20 overflow-y-auto space-y-0.5">
            {req.resources.slice(0, 20).map((r, i) => (
              <li key={i} className="truncate font-mono text-[11px] text-muted" title={r}>
                {r}
              </li>
            ))}
            {req.resources.length > 20 ? (
              <li className="text-[10.5px] text-faint">…{req.resources.length - 20}</li>
            ) : null}
          </ul>
        </div>
      ) : null}
      <div className="flex gap-2">
        <button onClick={() => onReply("reject")} className={cn(btnDanger, "flex-1 justify-center")}>
          <X size={13} />
          {t("permission.reject")}
        </button>
        <button onClick={() => onReply("once")} className={cn(btnGhost, "flex-1 justify-center")}>
          {t("permission.once")}
        </button>
        <button onClick={() => onReply("always")} className={cn(btnPrimary, "flex-1 justify-center")}>
          <Check size={13} />
          {t("permission.always")}
        </button>
      </div>
      <div className="mt-1.5 text-[10.5px] leading-relaxed text-faint">{t("permission.alwaysScope")}</div>
    </div>
  );
}
