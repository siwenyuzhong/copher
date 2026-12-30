"use client";

import { useEffect, useState } from "react";
import { CircleAlert, Eye, ShieldCheck, X } from "lucide-react";
import { cn, inputCls } from "./ui";
import { useStore } from "@/store/useStore";
import type { FormRequest, PermissionRequest } from "@/lib/types";

export function PermissionStack() {
  const permissions = useStore((s) => s.permissions);
  if (!permissions.length) return null;
  return (
    <div className="space-y-2 px-3 pb-2">
      {permissions.slice(0, 3).map((p, i) => (
        <PermissionCard key={p.id} req={p} index={i} />
      ))}
      {permissions.length > 3 ? (
        <div className="text-center text-[11px] text-faint">+{permissions.length - 3}</div>
      ) : null}
    </div>
  );
}

function PermissionCard({ req, index }: { req: PermissionRequest; index: number }) {
  const t = useStore((s) => s.t);
  const reply = useStore((s) => s.replyPermission);
  const animate = index === 0 ? "anim-rise" : "";

  // 成品预览不是审批请求：浏览器已经打开，等用户看完点「验证完毕」才关闭。
  if (req.action === "preview") {
    const previewURL = req.resources?.[0] || "";
    return (
      <div className={cn("rounded-panel border border-accent/40 bg-surface px-3 py-2.5 shadow-raise", animate)}>
        <div className="mb-1.5 flex items-center gap-2">
          <Eye size={14} className="shrink-0 text-accent" />
          <span className="text-[12.5px] font-medium text-fg">{req.title || t("previewGate.title")}</span>
          <span className="ml-auto rounded-md border border-line bg-sunken px-1.5 py-0.5 font-mono text-[10.5px] text-muted">
            {t("previewGate.waiting")}
          </span>
        </div>
        <div className="mb-2 text-[11.5px] leading-relaxed text-muted">{t("previewGate.hint")}</div>
        {previewURL ? (
          <div className="mb-2 truncate font-mono text-[11px] text-faint" title={previewURL}>
            {previewURL}
          </div>
        ) : null}
        <div className="flex flex-wrap justify-end gap-1.5">
          <button
            onClick={() => void reply(req.id, "once")}
            className="flex items-center gap-1 rounded-lg bg-accent px-3 py-1.5 text-[12px] font-medium text-accent-fg transition-colors hover:bg-accent-hover"
          >
            <Eye size={12} />
            {t("previewGate.verified")}
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className={cn("rounded-panel border border-warn/40 bg-surface px-3 py-2.5 shadow-raise", animate)}>
      <div className="mb-1.5 flex items-center gap-2">
        <ShieldCheck size={14} className="shrink-0 text-warn" />
        <span className="text-[12.5px] font-medium text-fg">{req.title || t("permission.title")}</span>
        <span className="ml-auto rounded-md border border-line bg-sunken px-1.5 py-0.5 font-mono text-[10.5px] text-muted">
          {req.action}
        </span>
      </div>

      {req.resources?.length ? (
        <div className="mb-2 space-y-0.5">
          <div className="text-[10.5px] uppercase tracking-wider text-faint">{t("permission.resources")}</div>
          <ul className="max-h-24 overflow-y-auto space-y-0.5">
            {req.resources.slice(0, 30).map((r, i) => (
              <li key={i} className="truncate font-mono text-[11.5px] text-muted" title={r}>
                {r}
              </li>
            ))}
            {req.resources.length > 30 ? <li className="text-[11px] text-faint">…{req.resources.length - 30}</li> : null}
          </ul>
        </div>
      ) : null}

      <div className="flex flex-wrap justify-end gap-1.5">
        <button
          onClick={() => void reply(req.id, "reject")}
          className="flex items-center gap-1 rounded-lg border border-line bg-surface px-2.5 py-1 text-[12px] text-err transition-colors hover:bg-err-soft"
        >
          <X size={12} />
          {t("permission.reject")}
        </button>
        <button
          onClick={() => void reply(req.id, "once")}
          className="rounded-lg border border-line bg-surface px-2.5 py-1 text-[12px] text-muted transition-colors hover:border-line-strong hover:text-fg"
        >
          {t("permission.once")}
        </button>
        <button
          onClick={() => void reply(req.id, "always")}
          className="rounded-lg bg-accent px-2.5 py-1 text-[12px] font-medium text-accent-fg transition-colors hover:bg-accent-hover"
        >
          {t("permission.always")}
        </button>
      </div>
      <div className="mt-1.5 text-right text-[10.5px] leading-relaxed text-faint">{t("permission.alwaysScope")}</div>
    </div>
  );
}

export function FormDialog() {
  const t = useStore((s) => s.t);
  const forms = useStore((s) => s.forms);
  const replyForm = useStore((s) => s.replyForm);
  const form = forms[0] as FormRequest | undefined;

  const [answers, setAnswers] = useState<Record<string, unknown>>({});
  // 自定义答案：有选项的题目也留一条自己写的口子。输入非空时以它为准，选项选择失效；
  // 与 answers 分开存，选项与自填互不污染，清空自填即回到选项。
  const [custom, setCustom] = useState<Record<string, string>>({});
  useEffect(() => {
    setAnswers({});
    setCustom({});
  }, [form?.id]);

  if (!form) return null;

  // 每题的最终答案：自定义文本优先，否则用选中的选项。
  const finalAnswers: Record<string, unknown> = { ...answers };
  for (const [id, text] of Object.entries(custom)) {
    if (text.trim()) finalAnswers[id] = text.trim();
  }

  const complete = form.questions.every((q) => {
    const v = finalAnswers[q.id];
    return Array.isArray(v) ? v.length > 0 : typeof v === "string" ? v.length > 0 : v !== undefined;
  });

  return (
    <div className="anim-fade fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4" onClick={() => void replyForm(form.id, {})}>
      <div
        className="anim-rise w-full max-w-[540px] overflow-hidden rounded-panel border border-line bg-surface shadow-pop"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center gap-2 border-b border-line px-4 py-2.5">
          <CircleAlert size={14} className="text-accent" />
          <span className="text-[13px] font-medium">{form.title || t("permission.title")}</span>
          <button onClick={() => void replyForm(form.id, {})} className="ml-auto text-faint transition-colors hover:text-fg">
            <X size={14} />
          </button>
        </div>

        <div className="max-h-[60vh] space-y-4 overflow-y-auto px-4 py-3.5">
          {form.questions.map((q) => {
            const value = answers[q.id];
            return (
              <div key={q.id}>
                {q.header ? <div className="mb-1 text-[11px] font-medium uppercase tracking-wider text-faint">{q.header}</div> : null}
                <div className="mb-2 text-[13px] leading-relaxed text-fg">{q.prompt}</div>
                {q.options?.length ? (
                  <div className="space-y-1.5">
                    {q.options.map((o, i) => {
                      const oval = o.value ?? o.label;
                      // 写了自定义答案时，选项在视觉上让位：不再显示选中态。
                      const customOn = !!custom[q.id]?.trim();
                      const selected = !customOn && (q.multiple
                        ? Array.isArray(value) && value.includes(oval)
                        : value === oval);
                      return (
                        <button
                          key={i}
                          onClick={() =>
                            setAnswers((prev) => {
                              if (!q.multiple) return { ...prev, [q.id]: oval };
                              const list = Array.isArray(prev[q.id]) ? (prev[q.id] as string[]) : [];
                              return {
                                ...prev,
                                [q.id]: list.includes(oval) ? list.filter((x) => x !== oval) : [...list, oval],
                              };
                            })
                          }
                          className={cn(
                            "flex w-full items-start gap-2.5 rounded-[10px] border px-3 py-2 text-left transition-colors",
                            selected ? "border-accent/60 bg-accent-soft" : "border-line bg-canvas hover:border-line-strong",
                          )}
                        >
                          <span
                            className={cn(
                              "mt-1 shrink-0 border",
                              q.multiple ? "h-3 w-3 rounded-[3px]" : "h-3 w-3 rounded-full",
                              selected ? "border-accent bg-accent" : "border-line-strong",
                            )}
                          />
                          <span className="min-w-0">
                            <span className="block text-[12.5px] font-medium text-fg">{o.label}</span>
                            {o.description ? <span className="block text-[11.5px] text-muted">{o.description}</span> : null}
                          </span>
                        </button>
                      );
                    })}
                    {/* 自定义答案：以上选项都不是时，在这里写下自己的答案。
                        与选项互斥 —— 写了文字就以它为准，选项的选中态会让位。 */}
                    <div className="pt-0.5">
                      <input
                        value={custom[q.id] || ""}
                        onChange={(e) => setCustom((prev) => ({ ...prev, [q.id]: e.target.value }))}
                        placeholder={t("form.customAnswer")}
                        aria-label={t("form.customAnswer")}
                        className={cn(inputCls, "h-9")}
                      />
                    </div>
                  </div>
                ) : (
                  <input
                    value={typeof value === "string" ? value : ""}
                    onChange={(e) => setAnswers((prev) => ({ ...prev, [q.id]: e.target.value }))}
                    className={cn(inputCls, "h-9")}
                  />
                )}
              </div>
            );
          })}
        </div>

        <div className="flex justify-end gap-2 border-t border-line px-4 py-2.5">
          <button
            onClick={() => void replyForm(form.id, {})}
            className="rounded-lg border border-line px-3 py-1.5 text-[12.5px] text-muted transition-colors hover:text-fg"
          >
            {t("form.skip")}
          </button>
          <button
            disabled={!complete}
            onClick={() => void replyForm(form.id, finalAnswers)}
            className="rounded-lg bg-accent px-3 py-1.5 text-[12.5px] font-medium text-accent-fg transition-colors hover:bg-accent-hover disabled:opacity-40"
          >
            {t("form.submit")}
          </button>
        </div>
      </div>
    </div>
  );
}
