"use client";

// 唤醒模式的页面侧（主窗口）：只负责收起动画。
//
// 唤醒输入框已经改成桌面壳的独立透明小窗（WakeBar.tsx），主窗口不再画模糊遮罩。
// 任务状态与完成通知由原生 wakewatchdog 常驻监听，不依赖隐藏 webview 里的 SSE。

import { useCallback, useEffect, useRef, useState } from "react";
import { ambientGetMode, ambientHide, isDesktopNative, onAmbientForm } from "@/lib/desktop";
import { useStore } from "@/store/useStore";

// 收起是一场有观赏性的「坍缩」：慢一些才看得清光环收束和扫描光带。
// 壳会等这个时长结束再 hide() 主窗口，所以动画与隐藏时机共用这一个常量。
const COLLAPSE_MS = 1400;

export function Ambient() {
  const t = useStore((s) => s.t);
  const [on, setOn] = useState(false);
  const [collapsing, setCollapsing] = useState(false);
  const [hidden, setHidden] = useState(false);
  const collapseTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  // 收起动画收尾：立刻撤掉遮罩，再让壳把主窗口藏掉。壳侧还有一道兜底定时器，
  // 页面计时被系统节流打断也能收得回去（见 desktop/src-tauri/src/ambient.rs）。
  const finishCollapse = useCallback(() => {
    if (collapseTimer.current) {
      clearTimeout(collapseTimer.current);
      collapseTimer.current = null;
    }
    setCollapsing(false);
    setHidden(true);
    // 窗口马上要被藏起来：会话流和心跳在这里就停掉。隐藏的 webview 里它们既收不到
    // 事件（连接被系统掐断而页面不知道），又一直在被降频的计时器上排队；恢复时
    // resumeSession 会重新拉一遍并从 lastSeq 续读，一条增量都不会漏。
    useStore.getState().suspendSession();
    void ambientHide();
  }, []);

  useEffect(() => {
    if (!isDesktopNative()) return;
    let alive = true;
    void ambientGetMode().then((s) => {
      if (!alive || !s) return;
      if (s.wake) setOn(true);
    });
    return () => {
      alive = false;
    };
  }, []);

  useEffect(() => {
    const off = onAmbientForm((f) => {
      if (collapseTimer.current) {
        clearTimeout(collapseTimer.current);
        collapseTimer.current = null;
      }
      if (f === "full") {
        setCollapsing(false);
        setHidden(false);
        return;
      }
      setOn(true);
      setHidden(false);
      setCollapsing(true);
      collapseTimer.current = setTimeout(finishCollapse, COLLAPSE_MS);
    });
    return () => {
      off?.();
      if (collapseTimer.current) clearTimeout(collapseTimer.current);
    };
  }, [finishCollapse]);

  // 收起动画期间按 Esc 等同于「跳过」：动画只是过场，不该拦住想立刻回到托盘的人。
  useEffect(() => {
    if (!collapsing) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        finishCollapse();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [collapsing, finishCollapse]);

  if (hidden) {
    return <div className="pointer-events-none fixed inset-0 z-[9999] opacity-0" />;
  }
  if (collapsing) {
    return (
      <div
        className="amb-veil fixed inset-0 z-[9999] flex items-center justify-center overflow-hidden"
        style={{ ["--amb-ms" as any]: `${COLLAPSE_MS}ms` }}
        onClick={finishCollapse}
        onDragStart={(e) => e.preventDefault()}
      >
        {/* 整页坍缩成一枚冷蓝能量核：深空玻璃幕布 + 极光 + 透视网格 + 扫描光带，
            同心光环旋着收束到中心的灵感球，最后闪一线白光隐去。配色与唤醒弹窗同源。 */}
        <span aria-hidden className="amb-aurora" />
        <span aria-hidden className="amb-grid" />
        <span aria-hidden className="amb-scan" />
        <div className="amb-collapse" data-form="orb">
          <span aria-hidden className="amb-ring amb-ring-1" />
          <span aria-hidden className="amb-ring amb-ring-2" />
          <span aria-hidden className="amb-ring amb-ring-3" />
          <span aria-hidden className="amb-halo" />
          <Orb />
        </div>
        {/* 一句话说明这一屏在干什么：遮罩铺满整个窗口，没有文案就只是一次莫名其妙的全屏动画。 */}
        <div className="amb-caption">
          <span className="amb-caption-title">{t("ambient.enabling")}</span>
          <span className="amb-caption-hint">{t("ambient.skip")}</span>
        </div>
        <span aria-hidden className="amb-flash" />
      </div>
    );
  }
  return null;
}

function Orb() {
  return (
    <span className="amb-orb relative block h-4 w-4 rounded-full">
      <span aria-hidden className="amb-orb-core" />
    </span>
  );
}
