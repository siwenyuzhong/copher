"use client";

import { useState } from "react";
import { KeyRound, Loader } from "lucide-react";
import { cn, inputCls } from "./ui";
import { useStore } from "@/store/useStore";

export function TokenGate() {
  const t = useStore((s) => s.t);
  const lang = useStore((s) => s.lang);
  const submit = useStore((s) => s.submitToken);
  const bootError = useStore((s) => s.bootError);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);

  async function go() {
    if (!value.trim()) return;
    setBusy(true);
    await submit(value);
    setBusy(false);
  }

  return (
    <div className="flex min-h-screen items-center justify-center bg-canvas px-4">
      <div className="anim-rise w-full max-w-[400px] rounded-panel border border-line bg-surface p-6 shadow-pop">
        <div className="mb-4 flex items-center gap-2.5">
          <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-accent-soft">
            <KeyRound size={16} className="text-accent" />
          </span>
          <div>
            <h1 className="text-[15px] font-semibold leading-tight">copher</h1>
            <p className="text-[11.5px] text-faint">{t("app.subtitle")}</p>
          </div>
        </div>

        <p className="mb-4 text-[12.5px] leading-relaxed text-muted">{t("auth.body")}</p>

        <div className="space-y-2">
          <input
            autoFocus
            type="password"
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && void go()}
            placeholder={t("auth.placeholder")}
            className={cn(inputCls, "h-9 font-mono")}
          />
          <button
            onClick={() => void go()}
            disabled={!value.trim() || busy}
            className="flex h-9 w-full items-center justify-center gap-1.5 rounded-lg bg-accent text-[13px] font-medium text-accent-fg transition-colors hover:bg-accent-hover disabled:opacity-40"
          >
            {busy ? <Loader size={13} className="anim-spin" /> : null}
            {t("auth.submit")}
          </button>
        </div>

        {bootError ? <p className="mt-3 text-[11.5px] text-err">{t("auth.invalid")} · {bootError}</p> : null}

        <p className="mt-4 text-[11px] leading-relaxed text-faint">
          {lang === "zh"
            ? "提示：token 由启动服务时的 COPHER_TOKEN 提供，只保存在本机浏览器。"
            : "The token is the COPHER_TOKEN the server was started with. It stays in this browser."}
        </p>
      </div>
    </div>
  );
}
