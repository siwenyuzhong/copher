"use client";

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { ChevronDown, Download, KeyRound, RefreshCw, RotateCcw, RotateCw } from "lucide-react";
import { btn, btnGhost, btnPrimary, cn, panelCls, Pill } from "./ui";
import { api, getToken } from "@/lib/api";
import { isDesktop, relaunch } from "@/lib/desktop";
import { useFetch } from "@/lib/useFetch";
import { fmtTokens } from "@/lib/format";
import { fontStack, useStore, type Theme } from "@/store/useStore";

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
  const splashEnabled = useStore((s) => s.splashEnabled);
  const setSplashEnabled = useStore((s) => s.setSplashEnabled);
  const flowAuto = useStore((s) => s.flowAuto);
  const setFlowAuto = useStore((s) => s.setFlowAuto);
  const fontUI = useStore((s) => s.fontUI);
  const setFontUI = useStore((s) => s.setFontUI);
  const fontCode = useStore((s) => s.fontCode);
  const setFontCode = useStore((s) => s.setFontCode);
  const version = useStore((s) => s.version);
  const workdir = useStore((s) => s.workdir);
  const project = useStore((s) => s.project);
  const serverUp = useStore((s) => s.serverUp);
  const boot = useStore((s) => s.boot);
  const clearToken = useStore((s) => s.clearToken);
  const toast = useStore((s) => s.toast);

  const token = getToken();

  // 今日 Tokens 统计：只取当天的用量，跨天之后自然归零（后端按本地午夜起算）。
  const { data: usage, loading: usageLoading, reload: reloadUsage } = useFetch<{
    input: number;
    output: number;
    cacheRead: number;
    cacheWrite: number;
    total: number;
  }>("/api/usage/today");

  // 本机字体清单：桌面壳的 WKWebView 拿不到 Local Font Access，列表由 sidecar
  // 读本机字体文件给出（读一次缓存住，字体没装就不在列表里）。
  const fontList = useFetch<{ fonts: string[] }>("/api/fonts");
  const fontOptions = fontList.data?.fonts ?? [];

  return (
    <div className="space-y-3.5">
      <Group label={t("settings.theme")}>
        <Segmented
          options={[
            { value: "dark", label: t("settings.dark") },
            { value: "light", label: t("settings.light") },
            { value: "monokai", label: t("settings.monokai") },
            { value: "beige", label: t("settings.beige") },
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

      <Group label={t("settings.splash")}>
        <Segmented
          options={[
            { value: "on", label: t("settings.on") },
            { value: "off", label: t("settings.off") },
          ]}
          value={splashEnabled ? "on" : "off"}
          onChange={(v) => setSplashEnabled(v === "on")}
        />
      </Group>

      {isDesktop() ? (
        <Group label={t("settings.flowAuto")}>
          <Segmented
            options={[
              { value: "on", label: t("settings.on") },
              { value: "off", label: t("settings.off") },
            ]}
            value={flowAuto ? "on" : "off"}
            onChange={(v) => setFlowAuto(v === "on")}
          />
        </Group>
      ) : null}

      <Group label={t("settings.fontUI")}>
        <FontField
          value={fontUI}
          onChange={setFontUI}
          placeholder={t("settings.fontDefault")}
          hint={t("settings.fontUIHint")}
          sample="Copher · 让任务自己走完"
          options={fontOptions}
          loading={fontList.loading}
        />
      </Group>

      <Group label={t("settings.fontCode")}>
        <FontField
          value={fontCode}
          onChange={setFontCode}
          placeholder={t("settings.fontDefault")}
          hint={t("settings.fontCodeHint")}
          sample={"const plan = await copher.plan(); // 你好"}
          options={fontOptions}
          loading={fontList.loading}
          mono
        />
      </Group>

      <Group label={t("common.workdir")}>
        <div className="rounded-[10px] border border-line bg-sunken px-2.5 py-2 font-mono text-[11.5px] leading-relaxed break-all text-muted">
          {workdir || "—"}
        </div>
      </Group>

      <Group
        label={t("settings.usageToday")}
        action={
          <button
            onClick={() => reloadUsage()}
            className={cn(btnGhost, "px-1.5")}
            title={t("files.refresh")}
          >
            <RefreshCw size={12} className={usageLoading ? "anim-spin" : undefined} />
          </button>
        }
      >
        {usageLoading && !usage ? (
          <div className="flex items-center justify-center py-3 text-[11.5px] text-faint">
            {t("settings.usageLoading")}
          </div>
        ) : usage ? (
          <div className="space-y-2">
            <div className="flex items-baseline gap-2">
              <span className="font-mono text-[22px] font-medium leading-none text-accent">
                {fmtTokens(usage.total)}
              </span>
              <span className="text-[11px] text-faint">{t("settings.usageTotal")}</span>
            </div>
            <div className="grid grid-cols-3 gap-1.5">
              <UsageCell label={t("settings.usageInput")} value={usage.input} />
              <UsageCell label={t("settings.usageOutput")} value={usage.output} />
              <UsageCell label={t("settings.usageCache")} value={usage.cacheRead + usage.cacheWrite} />
            </div>
          </div>
        ) : (
          <div className="py-3 text-center text-[11.5px] text-faint">—</div>
        )}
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

function FontField({
  value,
  onChange,
  placeholder,
  hint,
  sample,
  mono,
  options,
  loading,
}: {
  value: string;
  onChange: (v: string) => void;
  placeholder: string;
  hint: string;
  sample: string;
  mono?: boolean;
  options: string[];
  loading: boolean;
}) {
  const t = useStore((s) => s.t);
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const boxRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (!boxRef.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);

  const q = query.trim().toLowerCase();
  const shown = q ? options.filter((n) => n.toLowerCase().includes(q)) : options;
  const custom = value.trim() !== "";
  const pick = (n: string) => {
    onChange(n);
    setOpen(false);
    setQuery("");
  };
  const item = "flex w-full items-center rounded-md px-2 py-1.5 text-left text-[12.5px] transition-colors hover:bg-raised";

  return (
    <div ref={boxRef} className="relative space-y-1.5">
      <div className="flex items-center gap-1.5">
        <button
          onClick={() => {
            setOpen((v) => !v);
            setQuery("");
          }}
          aria-expanded={open}
          className="flex h-8 min-w-0 flex-1 items-center gap-1.5 rounded-lg border border-line bg-sunken px-2.5 text-left text-[12px] transition-colors hover:border-line-strong"
        >
          <span
            className={cn("min-w-0 flex-1 truncate", custom ? "text-fg" : "text-faint")}
            style={custom ? { fontFamily: fontStack(value, mono ? "code" : "ui") } : undefined}
          >
            {value || placeholder}
          </span>
          <ChevronDown size={12} className={cn("shrink-0 text-faint transition-transform", open && "rotate-180")} />
        </button>
        {custom ? (
          <button
            onClick={() => onChange("")}
            title={placeholder}
            className="rounded-lg border border-line bg-surface p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg"
          >
            <RotateCcw size={12} />
          </button>
        ) : null}
      </div>

      {open ? (
        <div className="anim-rise absolute inset-x-0 top-8 z-30 rounded-lg border border-line bg-surface p-1.5 shadow-pop">
          <input
            autoFocus
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape") {
                setOpen(false);
                setQuery("");
              }
              if (e.key === "Enter" && q && shown.length) pick(shown[0]);
            }}
            placeholder={t("settings.fontSearch")}
            spellCheck={false}
            className="h-7 w-full rounded-md border border-line bg-canvas px-2 text-[12px] outline-none placeholder:text-faint focus:border-accent"
          />
          <div className="mt-1 max-h-60 overflow-y-auto">
            <button onClick={() => pick("")} className={cn(item, custom ? "text-muted" : "text-accent")}>
              <span className="truncate">{placeholder}</span>
            </button>
            {/* 每一项都用它自己的字体写自己的名字：选之前就能看见这笔字长什么样 */}
            {shown.map((n) => (
              <button
                key={n}
                onClick={() => pick(n)}
                title={n}
                className={cn(item, n === value ? "text-accent" : "text-muted")}
              >
                <span className="truncate" style={{ fontFamily: fontStack(n, mono ? "code" : "ui") }}>
                  {n}
                </span>
              </button>
            ))}
            {loading ? <div className="px-2 py-3 text-center text-[11.5px] text-faint">{t("settings.fontLoading")}</div> : null}
            {!loading && shown.length === 0 ? (
              <div className="px-2 py-3 text-center text-[11.5px] text-faint">{t("settings.fontNone")}</div>
            ) : null}
          </div>
        </div>
      ) : null}

      {/* 实时样本：写的是字体名，看到的就该是这笔字体落在这套界面上的样子 */}
      <div
        className={cn("truncate rounded-[10px] border border-line bg-sunken px-2.5 py-2 text-[12.5px] text-muted", mono && !custom && "font-mono")}
        style={custom ? { fontFamily: fontStack(value, mono ? "code" : "ui") } : undefined}
      >
        {sample}
      </div>
      <p className="text-[11px] leading-relaxed text-faint">{hint}</p>
    </div>
  );
}

function Group({
  label,
  action,
  children,
}: {
  label: string;
  action?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <div className="space-y-1.5">
      <div className="flex items-center gap-1.5">
        <span className="flex-1 text-[11px] font-medium uppercase tracking-wider text-faint">{label}</span>
        {action}
      </div>
      {children}
    </div>
  );
}

// 选中的那格是一块滑动的底片：换选项时从旧的格子滑到新的格子，而不是这边亮、那边灭。
// 位置与宽度按按钮实测（主题名、语言文案宽窄不一），ResizeObserver 与文案变化都重新量；
// 量到之前底片不画，免得首帧从左边闪进来。
function Segmented({
  options,
  value,
  onChange,
}: {
  options: { value: string; label: string }[];
  value: string;
  onChange: (v: string) => void;
}) {
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const [thumb, setThumb] = useState<{ left: number; width: number } | null>(null);

  const measure = useCallback(() => {
    const wrap = wrapRef.current;
    if (!wrap) return;
    const el = wrap.querySelector<HTMLElement>(`[data-seg="${value}"]`);
    if (!el) return;
    const next = { left: el.offsetLeft, width: el.offsetWidth };
    setThumb((prev) => (prev && prev.left === next.left && prev.width === next.width ? prev : next));
  }, [value]);

  useLayoutEffect(measure, [measure, options]);

  useEffect(() => {
    const wrap = wrapRef.current;
    if (!wrap || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(wrap);
    wrap.querySelectorAll("button").forEach((el) => ro.observe(el));
    return () => ro.disconnect();
  }, [measure]);

  return (
    <div ref={wrapRef} className="relative inline-flex rounded-lg border border-line bg-sunken p-0.5">
      {thumb ? (
        <span
          aria-hidden
          className="pointer-events-none absolute bottom-0.5 left-0 top-0.5 rounded-[7px] bg-raised shadow-raise transition-[transform,width] duration-200 ease-out"
          style={{ width: thumb.width, transform: `translateX(${thumb.left}px)` }}
        />
      ) : null}
      {options.map((o) => (
        <button
          key={o.value}
          data-seg={o.value}
          onClick={() => onChange(o.value)}
          className={cn(
            "relative z-10 rounded-[7px] px-2.5 py-1 text-[12px] transition-colors",
            o.value === value ? "text-fg" : "text-faint hover:text-muted",
          )}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}

function UsageCell({ label, value }: { label: string; value: number }) {
  return (
    <div className="rounded-lg border border-line bg-sunken px-2 py-1.5">
      <div className="text-[10px] uppercase tracking-wider text-faint">{label}</div>
      <div className="mt-0.5 font-mono text-[13px] text-muted">{fmtTokens(value)}</div>
    </div>
  );
}
