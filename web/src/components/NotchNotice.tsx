"use client";

// 任务完成的通知小窗：从屏幕顶部中间垂下的一张四角椭圆玻璃卡片。
// 整窗是一体式玻璃、铺满透明 webview，窗口原生也裁成同样的圆角，四角不会露白。
// 现在不只显示一条结果：卡片带「N 项」计数，点正文打开任务中心看全部任务。
//
// 停留时长要「够读完、又不碍事」：指针悬在卡片上就暂停倒计时（计时器与进度条
// 一起停），移开后接着走剩下的时间——用户正在读的时候卡片不会自己溜走。

import { Check, ChevronRight, CircleAlert, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "@/lib/api";
import { ambientClose, ambientOpenTasks, onAmbientNotice } from "@/lib/desktop";
import { useStore } from "@/store/useStore";
import { type WakeWatchdogReport } from "./AmbientTasks";

// 9 秒：两行概览够读完，又不至于一直挂在屏幕顶上碍事。
const HOLD_MS = 9000;

export function NotchNotice() {
  const t = useStore((s) => s.t);
  const [title, setTitle] = useState(() => new URL(location.href).searchParams.get("title") || "Copher");
  const [body, setBody] = useState(() => new URL(location.href).searchParams.get("body") || "");
  const [count, setCount] = useState(0);
  const [leaving, setLeaving] = useState(false);
  const [paused, setPaused] = useState(false);
  // 换一条通知时用来重启倒计时：内容变了，停留时间也该重新算。
  const [seq, setSeq] = useState(0);
  const closed = useRef(false);
  // 剩余停留时间。暂停时把已走过的一段扣掉，恢复后从剩下的时间接着走。
  const remaining = useRef(HOLD_MS);
  const startedAt = useRef(0);
  const failed = /失败|fail|error/i.test(title);

  const close = useCallback(() => {
    if (closed.current) return;
    closed.current = true;
    setLeaving(true);
    // 与壳侧 DISMISS_SEC 对齐：整窗一起淡出，这里只控制何时让壳真正销毁窗口。
    window.setTimeout(() => void ambientClose("notifier"), 260);
  }, []);

  // 停留倒计时。暂停即清掉定时器并把剩余时间存下来，恢复时重新起一段。
  useEffect(() => {
    if (closed.current) return;
    if (paused) {
      remaining.current = Math.max(0, remaining.current - (Date.now() - startedAt.current));
      return;
    }
    startedAt.current = Date.now();
    const timer = window.setTimeout(close, remaining.current);
    return () => window.clearTimeout(timer);
  }, [paused, seq, close]);

  const refreshCount = useCallback(async () => {
    try {
      const res = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog?done=1");
      setCount((res.completed || []).length + (res.failed || []).length);
    } catch {
      // 计数拿不到不影响这条通知本身，继续显示最新摘要。
    }
  }, []);

  const openAll = useCallback(() => {
    if (closed.current) return;
    void ambientOpenTasks();
    close();
  }, [close]);

  useEffect(() => {
    void refreshCount();
    const off = onAmbientNotice((p) => {
      setTitle(String(p?.title ?? "Copher"));
      setBody(String(p?.body ?? ""));
      void refreshCount();
      // 新内容重新计一轮停留时间。悬停暂停中就不动，恢复时自然按新时长走。
      remaining.current = HOLD_MS;
      setSeq((v) => v + 1);
    });
    return () => off?.();
  }, [refreshCount]);

  return (
    <div
      className={`notch-shell ${leaving ? "notch-shell-leave" : ""} ${paused ? "notch-shell-paused" : ""}`}
      data-tauri-drag-region="deep"
      onPointerEnter={() => setPaused(true)}
      onPointerLeave={() => setPaused(false)}
    >
      <span aria-hidden className="notch-aurora" />

      <div className={`notch-card ${failed ? "notch-card-failed" : ""}`}>
        <button
          type="button"
          onClick={openAll}
          className="notch-open"
          data-tauri-drag-region="deep"
          aria-label={t("notice.viewAll")}
        >
          <span aria-hidden className="notch-icon">
            {failed ? <CircleAlert size={13} strokeWidth={2.4} /> : <Check size={13} strokeWidth={2.8} />}
          </span>

          <span className="notch-copy">
            <span className="notch-title-row">
              <span className="notch-title">{title}</span>
              {count > 0 ? <span className="notch-count">{t("notice.items", { n: count })}</span> : null}
            </span>
            <span className="notch-body">{body || t("notice.finished")}</span>
          </span>

          <span aria-hidden className="notch-more">
            {t("notice.all")} <ChevronRight size={11} />
          </span>
        </button>

        <button type="button" onClick={close} className="notch-close" aria-label={t("notice.close")}>
          <X size={12} />
        </button>

        {/* 停留倒计时：悬停时进度条原地停住，和上面的计时器同一个开关。 */}
        <span aria-hidden className="notch-timer" style={{ ["--hold" as any]: `${HOLD_MS}ms` }} />
      </div>
    </div>
  );
}
