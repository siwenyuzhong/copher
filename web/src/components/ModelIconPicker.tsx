"use client";

import { useRef, useState } from "react";
import { Cpu, Upload, X } from "lucide-react";
import { cn } from "./ui";
import { useStore } from "@/store/useStore";
import { MODEL_ICONS, MODEL_ICON_BY_ID, readIconFile, resolveModelIcon, type ModelIconOption } from "@/lib/model-icons";

/** 模型 logo 徽标：保留 OpenRouter 原始彩色图标；未配置时显示 Cpu 占位。 */
export function ModelIconBadge({
  src,
  alt,
  size = 16,
  className,
}: {
  src?: string;
  alt?: string;
  size?: number;
  className?: string;
}) {
  return (
    <span
      className={cn(
        "inline-flex shrink-0 items-center justify-center overflow-hidden rounded-[5px]",
        className,
      )}
      style={{ width: size, height: size }}
      title={alt}
    >
      {src ? (
        <img
          src={src}
          alt={alt || ""}
          className="model-icon-img h-full w-full object-contain p-[1px]"
        />
      ) : (
        <Cpu size={Math.max(9, size - 6)} className="text-faint" />
      )}
    </span>
  );
}

/** 模型图标选择器：内置厂商图标网格 + 上传自定义图片 + 清除（回到自动识别）。 */
export function ModelIconPicker({
  value,
  refKey,
  onChange,
  disabled,
}: {
  value: string;
  refKey: string;
  onChange: (v: string) => void;
  disabled?: boolean;
}) {
  const t = useStore((s) => s.t);
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const fileRef = useRef<HTMLInputElement>(null);
  const selected = value
    ? value.startsWith("data:") || value.startsWith("http")
      ? { id: value, label: t("models.iconCustom"), src: value }
      : MODEL_ICON_BY_ID[value]
    : null;
  const auto = resolveModelIcon(refKey, {});
  const preview = selected || auto;

  async function onFile(file?: File) {
    if (!file) return;
    setError("");
    try {
      onChange(await readIconFile(file));
    } catch (e) {
      setError(String((e as Error)?.message || e));
    }
  }

  return (
    <div className="relative">
      <div className="flex items-center gap-1.5">
        <ModelIconBadge src={preview?.src} alt={preview?.label} size={22} />
        <button
          type="button"
          disabled={disabled}
          onClick={() => setOpen((v) => !v)}
          className="flex h-7 min-w-0 flex-1 items-center gap-1.5 rounded-lg border border-line bg-sunken px-2 text-left text-[11.5px] text-fg transition-colors hover:border-line-strong disabled:opacity-60"
          title={t("models.iconPicker")}
        >
          <span className="min-w-0 flex-1 truncate">
            {selected ? selected.label : auto ? `${auto.label}（${t("models.iconAutoTag")}）` : t("models.iconAuto")}
          </span>
          <Upload size={11} className="shrink-0 text-faint" />
        </button>
        {value ? (
          <button
            type="button"
            disabled={disabled}
            onClick={() => onChange("")}
            title={t("models.iconReset")}
            className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-faint transition-colors hover:bg-raised hover:text-err"
          >
            <X size={12} />
          </button>
        ) : null}
      </div>
      {open ? (
        <div className="anim-fade absolute left-0 right-0 top-full z-30 mt-1 rounded-lg border border-line bg-canvas p-2 shadow-raise">
          <div className="mb-1.5 flex items-center justify-between gap-1">
            <span className="text-[10.5px] font-medium text-muted">{t("models.iconBuiltin")}</span>
            <button
              type="button"
              onClick={() => fileRef.current?.click()}
              className="flex items-center gap-1 rounded-md border border-line bg-surface px-1.5 py-0.5 text-[10.5px] text-accent transition-colors hover:border-line-strong"
            >
              <Upload size={10} />
              {t("models.iconUpload")}
            </button>
          </div>
          <div className="grid grid-cols-6 gap-1">
            {(MODEL_ICONS as ModelIconOption[]).map((o) => {
              const active = value === o.id || (!value && auto?.id === o.id);
              return (
                <button
                  key={o.id}
                  type="button"
                  title={o.label}
                  onClick={() => {
                    onChange(o.id);
                    setOpen(false);
                  }}
                  className={cn(
                    "flex h-8 items-center justify-center rounded-md border transition-colors",
                    active ? "border-accent bg-accent-soft" : "border-line bg-surface hover:border-line-strong",
                  )}
                >
                  <ModelIconBadge src={o.src} alt={o.label} size={20} />
                </button>
              );
            })}
          </div>
          {error ? <p className="mt-1.5 text-[10.5px] text-err">{error}</p> : null}
        </div>
      ) : null}
      <input
        ref={fileRef}
        type="file"
        accept="image/*"
        className="hidden"
        onChange={(e) => {
          void onFile(e.target.files?.[0]);
          e.target.value = "";
        }}
      />
    </div>
  );
}
