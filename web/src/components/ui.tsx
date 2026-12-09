"use client";

type ClassValue = string | number | null | undefined | false | ClassValue[];

function flat(out: string[], v: ClassValue) {
  if (!v && v !== 0) return;
  if (typeof v === "string" || typeof v === "number") out.push(String(v));
  else if (Array.isArray(v)) for (const x of v) flat(out, x);
}

export function cn(...inputs: ClassValue[]): string {
  const out: string[] = [];
  for (const v of inputs) flat(out, v);
  return out.join(" ");
}

export const btn =
  "inline-flex select-none items-center gap-1.5 rounded-lg border border-transparent px-2.5 text-[12.5px] font-medium transition-all duration-150 disabled:cursor-not-allowed disabled:opacity-40";
export const btnPrimary = cn(btn, "bg-accent text-accent-fg hover:bg-accent-hover active:scale-[0.98]");
export const btnGhost = cn(btn, "text-muted hover:bg-raised hover:text-fg");
export const btnOutline = cn(btn, "border-line bg-surface text-fg hover:border-line-strong hover:bg-raised");
export const btnDanger = cn(btn, "border-line bg-surface text-err hover:bg-err-soft");

export const inputCls =
  "h-8 w-full rounded-lg border border-line bg-sunken px-2.5 text-[13px] outline-none transition-colors placeholder:text-faint focus:border-accent";

export const panelCls = "rounded-panel border border-line bg-surface";

export function Pill({
  tone = "muted",
  children,
  className,
}: {
  tone?: "muted" | "accent" | "ok" | "warn" | "err";
  children: React.ReactNode;
  className?: string;
}) {
  const tones: Record<string, string> = {
    muted: "text-muted bg-raised border-line",
    accent: "text-accent bg-accent-soft border-transparent",
    ok: "text-ok bg-raised border-line",
    warn: "text-warn bg-raised border-line",
    err: "text-err bg-err-soft border-transparent",
  };
  return (
    <span
      className={cn(
        "inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 font-mono text-[10.5px] leading-none",
        tones[tone],
        className,
      )}
    >
      {children}
    </span>
  );
}

// 旋转必须落在普通盒子上：WKWebView 滚动时只续跑合成层上的 transform，
// 直接转 <svg> 会退回主线程、鼠标一滚就停。SVG 交给这层外壳转。
export function Spin({ children, className }: { children: React.ReactNode; className?: string }) {
  return <span className={cn("anim-spin inline-flex shrink-0 items-center justify-center", className)}>{children}</span>;
}

// 滑动开关：复用 JobsPanel 的视觉，抽成一个可复用的控件。
export function Switch({
  checked,
  onChange,
  disabled,
  title,
}: {
  checked: boolean;
  onChange: (v: boolean) => void;
  disabled?: boolean;
  title?: string;
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      disabled={disabled}
      title={title}
      onClick={() => onChange(!checked)}
      className={cn(
        "relative h-5 w-9 shrink-0 rounded-full border transition-colors disabled:cursor-not-allowed disabled:opacity-50",
        checked ? "border-accent/60 bg-accent-soft" : "border-line bg-sunken",
      )}
    >
      <span
        className={cn(
          "absolute top-0.5 h-4 w-4 rounded-full shadow transition-all",
          checked ? "left-[18px] bg-accent" : "left-0.5 bg-line-strong",
        )}
      />
    </button>
  );
}

export function Spinner({ size = 12, className }: { size?: number; className?: string }) {
  return (
    <span
      className={cn("anim-spin inline-block rounded-full border-2 border-line-strong border-t-accent", className)}
      style={{ width: size, height: size }}
    />
  );
}

export function Field({ label, children, hint }: { label: string; children: React.ReactNode; hint?: string }) {
  return (
    <label className="block space-y-1">
      <span className="text-[11.5px] font-medium uppercase tracking-wider text-faint">{label}</span>
      {children}
      {hint ? <span className="block text-[11.5px] text-faint">{hint}</span> : null}
    </label>
  );
}

export function EmptyState({ icon, text, compact }: { icon?: React.ReactNode; text: string; compact?: boolean }) {
  return (
    <div
      className={cn(
        "flex flex-col items-center justify-center gap-1 text-center text-faint",
        compact ? "py-1.5 text-[11px]" : "gap-2 py-10 text-[12.5px]",
      )}
    >
      {icon}
      <span>{text}</span>
    </div>
  );
}
