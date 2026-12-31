"use client";

import type { RefObject } from "react";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { cn } from "./ui";

/**
 * 删除确认浮层。挂到 document.body 上，用 fixed 定位贴在触发按钮旁边。
 *
 * 为什么不用 inline absolute：侧栏的「当前任务 / 历史任务」各自是
 * overflow-y-auto 的滚动容器，再往外 A 区还套了一层 overflow-hidden。
 * absolute 浮层无论 z-index 多大都会被这些祖先裁掉，z-index 只在各自的
 * stacking context 里比大小，挡不住相邻容器。Portal 到 body 才能彻底
 * 脱离这些祖先，直接浮在整个应用页面之上。
 */
export function ConfirmPopover({
  anchorRef,
  anchorEl,
  message,
  onCancel,
  onConfirm,
  cancelLabel,
  deleteLabel,
  confirmLabel,
  confirmTone = "danger",
  width = 224,
  placement = "auto",
  className,
  boxRef: externalBoxRef,
}: {
  anchorRef?: RefObject<HTMLElement | null>;
  anchorEl?: HTMLElement | null;
  message: React.ReactNode;
  onCancel: () => void;
  onConfirm: () => void;
  cancelLabel: string;
  deleteLabel: string;
  /** 非破坏性确认可改写确认按钮文案；不传则沿用 deleteLabel。 */
  confirmLabel?: string;
  confirmTone?: "danger" | "accent";
  width?: number;
  /** auto：优先锚点下方、放不下翻上方；top：强制贴锚点上方（菜单向上翻时跟着走）。 */
  placement?: "auto" | "top";
  className?: string;
  /** 外部持有的浮层根元素 ref：让触发它的菜单浮层（AnchoredPopover 的 keepOpenRefs）
   *  能把这一层认作「自己」。不传则确认浮层内部的点击会被菜单的外点关闭判成
   *  「点在外面」，菜单一关、跟着挂在它 JSX 里的本组件也一起卸载，确认按钮的
   *  click 落空 —— 点了没反应。 */
  boxRef?: RefObject<HTMLDivElement | null>;
}) {
  const boxRef = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null);

  const place = () => {
    const anchor = anchorEl ?? anchorRef?.current ?? null;
    const box = boxRef.current;
    if (!anchor || !box) return;
    const a = anchor.getBoundingClientRect();
    const h = box.offsetHeight;
    const w = box.offsetWidth || width;
    const pad = 8;
    // 优先贴在按钮下方、右对齐；下方放不下就翻到上方。
    // placement=top 时直接贴在锚点上方：菜单向上翻到行上方时，确认跟着菜单走，
    // 不再隔着一整行掉到行下面去。
    let top = a.bottom + 6;
    if (placement === "top") top = a.top - h - 6;
    else if (top + h > window.innerHeight - pad) top = a.top - h - 6;
    if (top < pad) {
      // 目标方向放不下就退回反方向贴锚点，仍放不下再收进视口。
      const opposite = placement === "top" ? a.bottom + 6 : a.top - h - 6;
      top = opposite >= pad && opposite + h <= window.innerHeight - pad ? opposite : Math.max(pad, window.innerHeight - h - pad);
    }
    let left = a.right - w;
    if (left < pad) left = pad;
    if (left + w > window.innerWidth - pad) left = window.innerWidth - w - pad;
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
      if ((anchorEl ?? anchorRef?.current)?.contains(target)) return;
      onCancel();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onCancel();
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
  }, [onCancel]);

  return createPortal(
    <div
      ref={(el) => {
        // 内部定位用 boxRef；外部传了 boxRef 就同步给它，触发它的菜单浮层靠它把
        // 这一层认作「自己」。
        boxRef.current = el;
        if (externalBoxRef) externalBoxRef.current = el;
      }}
      // 给 portal 出来的浮层留一个可识别标记：那些在 document 上监听 mousedown、
      // "点到 row 外面就关菜单"的地方据此跳过浮层内部的点击，否则确认按钮会在
      // mousedown 阶段被卸载，click 到不了 onConfirm（点了没反应）。
      data-copher-confirm-popover=""
      className={cn(
        "anim-rise fixed z-[100] rounded-lg border border-line bg-surface p-2 shadow-pop",
        className,
      )}
      style={{
        width,
        top: pos?.top ?? -9999,
        left: pos?.left ?? -9999,
        visibility: pos ? "visible" : "hidden",
      }}
      onClick={(e) => e.stopPropagation()}
    >
      {message}
      <div className="mt-2 flex justify-end gap-1.5">
        <button
          onClick={onCancel}
          className="rounded-md px-2 py-1 text-[11.5px] text-muted hover:bg-raised"
        >
          {cancelLabel}
        </button>
        <button
          onClick={onConfirm}
          className={cn(
            "rounded-md px-2 py-1 text-[11.5px] hover:opacity-90",
            confirmTone === "accent" ? "bg-accent text-accent-fg" : "bg-err text-white",
          )}
        >
          {confirmLabel ?? deleteLabel}
        </button>
      </div>
    </div>,
    document.body,
  );
}
