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
  zIndex,
  keepOpenRefs,
  boxRef: externalBoxRef,
}: {
  anchorRef?: RefObject<HTMLElement | null>;
  anchorEl?: HTMLElement | null;
  children: ReactNode;
  onClose: () => void;
  width?: number;
  className?: string;
  /** 默认 auto（下方放不下就翻到上方）；top 强制向上弹出，用于贴近面板底部的触发器。 */
  placement?: "auto" | "top";
  /** 默认层级是 z-[100]。叠在另一定位浮层（如用户设置弹窗 z-[200]）之上时传更大
   *  的值——类名上的 z-* 会被这里的 inline style 覆盖，所以用内联样式传。 */
  zIndex?: number;
  /** 视作「自己」的兄弟浮层（每个元素是那层浮层的根元素 ref）：点它们不关闭本层。
   *  给二级菜单用的——头像菜单和「更多」菜单是两个独立 portal，点的目标落在对方
   *  浮层里时不算「点在外面」，否则点「更多」按钮的 mousedown 会先关掉头像菜单，
   *  二级菜单跟着卸载，click 永远到不了入口。 */
  keepOpenRefs?: RefObject<HTMLElement | null>[];
  /** 外部持有的浮层根元素 ref：让兄弟浮层的 keepOpenRefs 能认到这一层。 */
  boxRef?: RefObject<HTMLDivElement | null>;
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
      // 兄弟浮层（如「更多」二级菜单）也算自己的一部分：点它不关闭本层。
      for (const ref of keepOpenRefs || []) {
        if (ref.current?.contains(target)) return;
      }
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
  }, [anchor, onClose, keepOpenRefs]);

  return createPortal(
    <div
      ref={(el) => {
        // 内部定位用 boxRef；外部传了 boxRef 就同步给它，兄弟浮层的外点关闭监听
        // 靠它把这一层认作「自己」。
        boxRef.current = el;
        if (externalBoxRef) externalBoxRef.current = el;
      }}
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
        ...(zIndex ? { zIndex } : {}),
      }}
      onClick={(e) => e.stopPropagation()}
    >
      {children}
    </div>,
    document.body,
  );
}
