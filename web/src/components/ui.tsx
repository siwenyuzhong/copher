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

export function EmptyState({ icon, text }: { icon?: React.ReactNode; text: string }) {
  return (
    <div className="flex flex-col items-center justify-center gap-2 py-10 text-center text-[12.5px] text-faint">
      {icon}
      <span>{text}</span>
    </div>
  );
}
