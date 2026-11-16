"use client";

import { CheckCircle2, CircleAlert, Info, X } from "lucide-react";
import { cn } from "./ui";
import { useStore } from "@/store/useStore";

export function Toasts() {
  const toasts = useStore((s) => s.toasts);
  const dismiss = useStore((s) => s.dismissToast);
  if (!toasts.length) return null;
  return (
    <div className="pointer-events-none fixed bottom-4 right-4 z-[60] flex w-[320px] flex-col gap-2">
      {toasts.map((x) => (
        <div
          key={x.id}
          className={cn(
            "anim-slide pointer-events-auto flex items-start gap-2 rounded-[10px] border bg-surface px-3 py-2 shadow-pop",
            x.kind === "error" ? "border-err/40" : x.kind === "success" ? "border-ok/40" : "border-line",
          )}
        >
          {x.kind === "error" ? (
            <CircleAlert size={13} className="mt-0.5 shrink-0 text-err" />
          ) : x.kind === "success" ? (
            <CheckCircle2 size={13} className="mt-0.5 shrink-0 text-ok" />
          ) : (
            <Info size={13} className="mt-0.5 shrink-0 text-accent" />
          )}
          <span className="min-w-0 flex-1 break-words text-[12px] leading-snug text-muted">{x.text}</span>
          <button onClick={() => dismiss(x.id)} className="shrink-0 text-faint hover:text-fg">
            <X size={12} />
          </button>
        </div>
      ))}
    </div>
  );
}
