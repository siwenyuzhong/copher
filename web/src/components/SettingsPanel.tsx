"use client";

import { useState } from "react";
import { Download, KeyRound, RefreshCw, RotateCw } from "lucide-react";
import { btn, btnPrimary, cn, panelCls, Pill } from "./ui";
import { api, getToken } from "@/lib/api";
import { isDesktop, relaunch } from "@/lib/desktop";
import { useStore, type Theme } from "@/store/useStore";

// 设置面板集中放「这个界面怎么显示」与「这个界面连的是谁」两类信息，
// 服务端的模型/agent 配置只读展示 —— 改配置属于 CLI 的职责。
export function SettingsPanel() {
  const t = useStore((s) => s.t);
  const theme = useStore((s) => s.theme);
  const setTheme = useStore((s) => s.setTheme);
  const lang = useStore((s) => s.lang);
  const setLang = useStore((s) => s.setLang);
  const sound = useStore((s) => s.sound);
  const setSound = useStore((s) => s.setSound);
  const version = useStore((s) => s.version);
  const workdir = useStore((s) => s.workdir);
  const project = useStore((s) => s.project);
  const serverUp = useStore((s) => s.serverUp);
  const boot = useStore((s) => s.boot);
  const clearToken = useStore((s) => s.clearToken);
  const toast = useStore((s) => s.toast);

  const token = getToken();

  return (
    <div className="space-y-3.5">
      <Group label={t("settings.theme")}>
        <Segmented
          options={[
            { value: "dark", label: t("settings.dark") },
            { value: "light", label: t("settings.light") },
            { value: "monokai", label: t("settings.monokai") },
          ]}
          value={theme}
          onChange={(v) => setTheme(v as Theme)}
        />
      </Group>

      <Group label={t("settings.language")}>
        <Segmented
          options={[
            { value: "zh", label: "中文" },
            { value: "en", label: "English" },
          ]}
          value={lang}
          onChange={setLang}
        />
      </Group>

      <Group label={t("settings.sound")}>
        <Segmented
          options={[
            { value: "on", label: t("settings.on") },
            { value: "off", label: t("settings.off") },
          ]}
          value={sound ? "on" : "off"}
          onChange={(v) => setSound(v === "on")}
        />
      </Group>

      <Group label={t("common.workdir")}>
        <div className="rounded-[10px] border border-line bg-sunken px-2.5 py-2 font-mono text-[11.5px] leading-relaxed break-all text-muted">
          {workdir || "—"}
        </div>
      </Group>

      <div className={cn(panelCls, "space-y-2 px-3 py-2.5")}>
        <div className="flex items-center gap-2 text-[12px]">
          <span className="text-faint">{t("common.version")}</span>
          <span className="font-mono text-fg">{version || "—"}</span>
          <Pill tone={serverUp ? "ok" : "err"} className="ml-auto">
            {serverUp ? t("common.connected") : t("common.error")}
          </Pill>
        </div>
        {project ? (
          <div className="flex items-center gap-2 text-[12px]">
            <span className="text-faint">project</span>
            <span className="truncate font-mono text-muted">{project}</span>
          </div>
        ) : null}
        <div className="flex items-center gap-2 text-[12px]">
          <span className="flex min-w-0 items-center gap-1.5 text-faint">
            <KeyRound size={11} />
            token
          </span>
          <span className="truncate font-mono text-muted">{token ? `${token.slice(0, 4)}…${token.slice(-4)}` : "—"}</span>
          <button
            onClick={() => {
              clearToken();
              toast(t("auth.clear"), "info");
            }}
            className={cn(btn, "ml-auto border border-line text-err hover:bg-err-soft")}
          >
            {t("auth.clear")}
          </button>
        </div>
      </div>

      <UpdateSection />

      <button
        onClick={() => void boot()}
        className={cn(btn, "w-full justify-center border border-line bg-surface text-muted hover:bg-raised hover:text-fg")}
      >
        <RefreshCw size={12} />
        {t("panel.retry")}
      </button>

      {!serverUp ? (
        <p className="rounded-[10px] border border-err/40 bg-err-soft px-3 py-2 text-[11.5px] leading-relaxed text-err">
          {t("common.offlineHint")}
        </p>
      ) : null}
    </div>
  );
}

// 更新区块：检查版本 → 发现新版本时一键下载安装 → 桌面壳里一键重启。
// 下载与替换都在 sidecar 进程里完成，这里只发起和等待；跑着的进程用的是旧
// 二进制 inode，所以装完必须重启才生效。
type UpdateCheck = {
  current: string;
  latest: string;
  notes?: string;
  newer: boolean;
  platform?: { url: string; sha256?: string };
};

function UpdateSection() {
  const t = useStore((s) => s.t);
  const serverUp = useStore((s) => s.serverUp);
  const [busy, setBusy] = useState<"" | "check" | "install">("");
  const [check, setCheck] = useState<UpdateCheck | null>(null);
  const [done, setDone] = useState(false);
  const [error, setError] = useState("");
  // pct is the download fraction off the apply stream; null while there is no
  // total to divide by (chunked transfer) and the bar degrades to a spinner
  // label instead of a fake percentage.
  const [pct, setPct] = useState<number | null>(null);

  const runCheck = async () => {
    setBusy("check");
    setError("");
    setCheck(null);
    setDone(false);
    try {
      setCheck(await api<UpdateCheck>("/api/update/check"));
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy("");
    }
  };

  const runApply = async () => {
    setBusy("install");
    setError("");
    setPct(null);
    try {
      // apply is an NDJSON stream: one {progress:{done,total}} line per
      // downloaded chunk, then a final {updated} or {error}. Reading it line by
      // line is what turns the button's wait into a bar.
      const res = await fetch("/api/update/apply", {
        method: "POST",
        headers: getToken() ? { Authorization: "Bearer " + getToken() } : undefined,
      });
      if (res.status === 401) {
        throw new Error("unauthorized");
      }
      if (!res.ok || !res.body) {
        throw new Error(`HTTP ${res.status}`);
      }
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      for (;;) {
        const { done, value } = await reader.read();
        if (value) buf += dec.decode(value, { stream: true });
        let nl: number;
        while ((nl = buf.indexOf("\n")) >= 0) {
          const line = buf.slice(0, nl).trim();
          buf = buf.slice(nl + 1);
          if (!line) continue;
          const msg = JSON.parse(line) as {
            progress?: { done: number; total: number };
            updated?: boolean;
            version?: string;
            error?: string;
          };
          if (msg.progress) {
            setPct(msg.progress.total > 0 ? Math.min(100, Math.round((msg.progress.done / msg.progress.total) * 100)) : null);
          }
          if (msg.error) throw new Error(msg.error);
          if (msg.updated) setDone(true);
        }
        if (done) break;
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy("");
      setPct(null);
    }
  };

  return (
    <div className={cn(panelCls, "space-y-2 px-3 py-2.5")}>
      <div className="flex items-center gap-2">
        <button
          onClick={() => void runCheck()}
          disabled={!serverUp || busy !== ""}
          className={cn(btn, "border border-line bg-surface text-muted hover:bg-raised hover:text-fg")}
        >
          <RefreshCw size={12} className={busy === "check" ? "anim-spin" : undefined} />
          {busy === "check" ? t("settings.updateChecking") : t("settings.checkUpdate")}
        </button>
        {check && !check.newer && !done ? (
          <Pill tone="ok">{t("settings.updateLatest")}</Pill>
        ) : null}
        {check?.newer && !done ? (
          <button
            onClick={() => void runApply()}
            disabled={busy !== "" || !check.platform}
            className={cn(btnPrimary, "ml-auto")}
          >
            <Download size={12} />
            {busy === "install"
              ? pct !== null
                ? `${t("settings.updateInstalling")} ${pct}%`
                : t("settings.updateInstalling")
              : t("settings.updateNow")}
          </button>
        ) : null}
      </div>

      {check?.newer && !done ? (
        <div className="space-y-1.5 text-[12px]">
          <div className="flex items-center gap-2">
            <span className="text-faint">{t("settings.updateFound")}</span>
            <span className="font-mono text-fg">{check.latest}</span>
            <span className="font-mono text-faint">← {check.current}</span>
          </div>
          {busy === "install" ? (
            // The bar: track on sunken, fill on accent. pct===null (no
            // Content-Length) keeps the track but lets the fill breathe with an
            // indeterminate sweep instead of a frozen zero.
            <div className="h-1.5 overflow-hidden rounded-full bg-sunken">
              <div
                className={cn(
                  "h-full rounded-full bg-accent transition-[width] duration-200",
                  pct === null && "w-1/3 animate-pulse",
                )}
                style={pct !== null ? { width: `${pct}%` } : undefined}
              />
            </div>
          ) : null}
          {!check.platform ? (
            <p className="leading-relaxed text-err">{t("settings.updateFailed")}: no build for this platform</p>
          ) : null}
        </div>
      ) : null}

      {done ? (
        <div className="flex items-center gap-2 text-[12px]">
          <Pill tone="ok">{t("settings.updateDone")}</Pill>
          {isDesktop() ? (
            <button
              onClick={() => void relaunch()}
              className={cn(btnPrimary, "ml-auto")}
            >
              <RotateCw size={12} />
              {t("settings.updateRestart")}
            </button>
          ) : (
            <span className="text-faint">{t("settings.updateRestartServer")}</span>
          )}
        </div>
      ) : null}

      {error ? (
        <p className="rounded-[10px] border border-err/40 bg-err-soft px-2.5 py-1.5 text-[11.5px] leading-relaxed text-err">
          {t("settings.updateFailed")}: {error}
        </p>
      ) : null}
    </div>
  );
}

function Group({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <div className="text-[11px] font-medium uppercase tracking-wider text-faint">{label}</div>
      {children}
    </div>
  );
}

function Segmented({
  options,
  value,
  onChange,
}: {
  options: { value: string; label: string }[];
  value: string;
  onChange: (v: string) => void;
}) {
  return (
    <div className="inline-flex rounded-lg border border-line bg-sunken p-0.5">
      {options.map((o) => (
        <button
          key={o.value}
          onClick={() => onChange(o.value)}
          className={cn(
            "rounded-[7px] px-2.5 py-1 text-[12px] transition-colors",
            o.value === value ? "bg-raised text-fg shadow-raise" : "text-faint hover:text-muted",
          )}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}
