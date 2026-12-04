"use client";

import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { cn } from "./ui";
import { setWindowFullscreen } from "@/lib/desktop";

// 预览的全屏遮罩：文件预览面板与【文件】页抽屉共用这一份，两种格式走同一条退出路径。
//
// 遮罩必须 portal 到 body：右侧那一列 <aside> 的入场动画是 fill:both（PanelHost.tsx），
// 动画跑完 Computed transform 仍是单位矩阵，而 Chrome 认它有 transform，会把里面的
// position:fixed 圈在 440px 那一列里 —— 看着就像"窗口全屏了，文档没全屏"。
//
// 全屏要占满整个应用窗口，所以进壳要一次窗口级全屏；浏览器里没有壳，退回 DOM 全屏，
// 两边都失败时遮罩本身仍然铺满视口（lib/desktop.ts: setWindowFullscreen）。
export function useFullscreenPreview(
  resetKey?: string | null,
  opts?: { exitOnEsc?: boolean; windowFullscreen?: boolean },
) {
  const [full, setFull] = useState(false);
  const exitOnEsc = opts?.exitOnEsc ?? true;
  // 终端这类「只把面板摊满 webview」的场景不走系统级全屏：调用窗口全屏会把整个
  // 应用窗口推进 macOS 全屏空间，用户要的只是终端区域变大。默认 true 保持预览/流水线语义。
  const windowFullscreen = opts?.windowFullscreen ?? true;

  // 换文件不带着上一份的全屏跑：预览另一页时先回到侧栏尺寸
  useEffect(() => setFull(false), [resetKey]);

  const fullRef = useRef(full);
  fullRef.current = full;
  // 首次挂载不动，免得把用户自己开好的系统全屏顶掉
  const mounted = useRef(false);
  useEffect(() => {
    if (!mounted.current) {
      mounted.current = true;
      return;
    }
    if (windowFullscreen) void setWindowFullscreen(full);
  }, [full, windowFullscreen]);
  // 关抽屉、切面板时这一列整个没了，没人替它还窗口：全屏状态得自己收回去
  useEffect(
    () => () => {
      if (fullRef.current && windowFullscreen) void setWindowFullscreen(false);
    },
    [],
  );

  useEffect(() => {
    if (!full || !exitOnEsc) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setFull(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [full, exitOnEsc]);

  return {
    full,
    toggle: () => setFull((v) => !v),
    exit: () => setFull(false),
  };
}

export function FullscreenOverlay({ children, className }: { children: React.ReactNode; className?: string }) {
  if (typeof document === "undefined") return null;
  return createPortal(
    <div className={cn("fixed inset-0 z-50 flex flex-col gap-2 overflow-hidden bg-canvas p-4 sm:p-6", className)}>
      {children}
    </div>,
    document.body,
  );
}
