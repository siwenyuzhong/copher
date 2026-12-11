"use client";

import type { ReactNode, RefObject } from "react";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { cn } from "./ui";

/**
 * 浮在任何应用面板之上的小配置层。来自 ConfirmPopover 的同一套定位逻辑：
 * portal 到 document.body + fixed 定位，避开工作群面板的 overflow-y-auto 与
 * .zone-a-glass 的 isolation:isolate 独立层叠上下文。
 */
export function AnchoredPopover({
  anchorRef,
  anchorEl,
  children,
  onClose,
  width,
  className,
  placement = "auto",
}: {
  anchorRef?: RefObject<HTMLElement | null>;
  anchorEl?: HTMLElement | null;
  children: ReactNode;
  onClose: () => void;
  width?: number;
  className?: string;
  /** 默认 auto（下方放不下就翻到上方）；top 强制向上弹出，用于贴近面板底部的触发器。 */
  placement?: "auto" | "top";
}) {
  const boxRef = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null);
  const anchor = anchorEl ?? anchorRef?.current ?? null;

  const place = () => {
    const box = boxRef.current;
    if (!anchor || !box) return;
    const a = anchor.getBoundingClientRect();
    const h = box.offsetHeight;
    const w = box.offsetWidth || width || 260;
    const pad = 8;
    let top = a.bottom + 6;
    if (placement === "top") top = a.top - h - 6;
    else if (top + h > window.innerHeight - pad) top = a.top - h - 6;
    // 顶端放不下时，强制向上弹出的贴着顶边（高度已由调用方 max-height 限住，内部滚动），
    // 其余情况沿用旧行为往视口底边兜底。
    if (top < pad) top = placement === "top" ? pad : Math.max(pad, window.innerHeight - h - pad);
    let left = a.left;
    if (width && left + w > window.innerWidth - pad) left = window.innerWidth - w - pad;
    if (left < pad) left = pad;
    setPos({ top, left });
  };

  useLayoutEffect(() => {
    place();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node;
      if (boxRef.current?.contains(target)) return;
      if (anchor?.contains(target)) return;
      onClose();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [anchor, onClose]);

  return createPortal(
    <div
      ref={boxRef}
      className={cn(
        "anim-rise fixed z-[100] rounded-lg border border-line bg-surface p-2 shadow-pop",
        className,
      )}
      style={{
        width,
        top: pos?.top ?? -9999,
        left: pos?.left ?? -9999,
        visibility: pos ? "visible" : "hidden",
        maxWidth: "calc(100vw - 16px)",
      }}
      onClick={(e) => e.stopPropagation()}
    >
      {children}
    </div>,
    document.body,
  );
}
