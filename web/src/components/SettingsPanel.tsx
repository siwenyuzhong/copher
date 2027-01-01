"use client";

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ChevronDown, Download, EyeOff, ImagePlus, KeyRound, RefreshCw, RotateCcw, RotateCw, Server, Trash2 } from "lucide-react";
import { btn, btnGhost, btnOutline, btnPrimary, cn, inputCls, panelCls, Pill, Switch } from "./ui";
import { api, getBase, getToken } from "@/lib/api";
import { APP_VERSION } from "@/lib/appVersion";
import {
  ambientClose,
  ambientCollapse,
  ambientGetMode,
  ambientRestore,
  ambientSetMode,
  chooseWallpaper,
  isDesktopNative,
  isMyGoShell,
  relaunch,
} from "@/lib/desktop";
import { useFetch } from "@/lib/useFetch";
import { fmtTokens } from "@/lib/format";
import { api as adminApi } from "./freetokens/api";
import { AgentSettings } from "./AgentSettings";
import { FONT_SIZE_DEFAULT, FONT_SIZE_MAX, FONT_SIZE_MIN, fontStack, useStore, type Theme } from "@/store/useStore";

// fmtBytes 把人读不懂的字节数说成一个量级：这是「释放了多少」的一句话，
// 一位小数够用，不需要精确到字节。
function fmtBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i += 1;
  }
  return `${v.toFixed(1)} ${units[i]}`;
}

// 设置面板集中放「这个界面怎么显示」与「这个界面连的是谁」两类信息；
// 桌面端额外提供 Agent 参数编辑（写回本机 copher.json）。
export function SettingsPanel() {
  const t = useStore((s) => s.t);
  const theme = useStore((s) => s.theme);
  const setTheme = useStore((s) => s.setTheme);
  const lang = useStore((s) => s.lang);
  const setLang = useStore((s) => s.setLang);
  const sound = useStore((s) => s.sound);
  const setSound = useStore((s) => s.setSound);
  const goldBadge = useStore((s) => s.goldBadge);
  const setGoldBadge = useStore((s) => s.setGoldBadge);
  const splashEnabled = useStore((s) => s.splashEnabled);
  const setSplashEnabled = useStore((s) => s.setSplashEnabled);
  const tagline = useStore((s) => s.tagline);
  const setTagline = useStore((s) => s.setTagline);
  const flowAuto = useStore((s) => s.flowAuto);
  const setFlowAuto = useStore((s) => s.setFlowAuto);
  const wallpaper = useStore((s) => s.wallpaper);
  const setWallpaper = useStore((s) => s.setWallpaper);
  const welcomePersistent = useStore((s) => s.welcomePersistent);
  const setWelcomePersistent = useStore((s) => s.setWelcomePersistent);
  const workgroupEnabled = useStore((s) => s.workgroupEnabled);
  const setWorkgroupEnabled = useStore((s) => s.setWorkgroupEnabled);
  const [wallpaperZone, setWallpaperZone] = useState<"a" | "b" | "c">("a");
  const fontUI = useStore((s) => s.fontUI);
  const setFontUI = useStore((s) => s.setFontUI);
  const fontUISize = useStore((s) => s.fontUISize);
  const setFontUISize = useStore((s) => s.setFontUISize);
  const fontCode = useStore((s) => s.fontCode);
  const setFontCode = useStore((s) => s.setFontCode);
  const fontCodeSize = useStore((s) => s.fontCodeSize);
  const setFontCodeSize = useStore((s) => s.setFontCodeSize);
  const version = useStore((s) => s.version);
  const workdir = useStore((s) => s.workdir);
  const project = useStore((s) => s.project);
  const serverUp = useStore((s) => s.serverUp);
  const connectionBase = useStore((s) => s.connectionBase);
  const notConfigured = !connectionBase;
  const boot = useStore((s) => s.boot);
  const clearToken = useStore((s) => s.clearToken);
  const toast = useStore((s) => s.toast);

  const token = getToken();

  const { data: feedbackState, reload: reloadFeedback } = useFetch<{
    enabled: boolean;
    consent: boolean;
    redact: boolean;
    canSend: boolean;
    blockedBy: string;
  }>("/api/feedback");
  const [feedbackSaving, setFeedbackSaving] = useState(false);
  const [feedbackSending, setFeedbackSending] = useState(false);
  const saveFeedbackConsent = async (consent: boolean) => {
    setFeedbackSaving(true);
    try {
      await api("/api/feedback/consent", { method: "PATCH", body: { consent } });
      toast(consent ? t("settings.on") : t("settings.off"), "success");
      await reloadFeedback();
    } catch {
      toast(t("settings.saveFailed"), "error");
    } finally {
      setFeedbackSaving(false);
    }
  };
  const sendFeedbackReports = async () => {
    setFeedbackSending(true);
    try {
      const res = await api<{ sent: number }>("/api/feedback/send", { method: "POST" });
      toast(t("settings.feedbackSent").replace("{n}", String(res.sent)), "success");
      await reloadFeedback();
    } catch {
      toast(t("settings.feedbackSendFailed"), "error");
    } finally {
      setFeedbackSending(false);
    }
  };

  // 数据库瘦身：VACUUM 要独占锁，桌面壳的 WKWebView 不弹 window.confirm，
  // 所以用行内二次确认。点击后由后端先判断有无运行中任务，再执行原地 VACUUM。
  const [compactConfirming, setCompactConfirming] = useState(false);
  const [compactRunning, setCompactRunning] = useState(false);
  // 最近一次清理释放了多少（null = 还没清理过）。数字留在按钮旁边，而不是只
  // 闪一个 toast：人点完想知道「到底清掉了什么」，再回设置页也还看得到。
  const [compactFreed, setCompactFreed] = useState<number | null>(null);
  const runCompact = async () => {
    setCompactRunning(true);
    setCompactConfirming(false);
    try {
      const res = await api<{ ok: boolean; freed?: number }>("/api/maintenance/compact", { method: "POST" });
      const freed = Math.max(0, Number(res?.freed) || 0);
      setCompactFreed(freed);
      toast(
        freed > 0
          ? t("settings.compactDone").replace("{size}", fmtBytes(freed))
          : t("settings.compactNothing"),
        "success",
      );
    } catch (e) {
      const msg = e instanceof Error ? e.message : "";
      toast(msg.includes("任务") ? t("settings.compactBusy") : t("settings.compactFailed"), "error");
    } finally {
      setCompactRunning(false);
    }
  };

  // 今日 Tokens 统计：Copher 会话用量（sidecar 按本地午夜起算）加上 FreeTokens
  // 网关按 sk 记录的当日用量。两者数据源独立：外部客户端用 sk 消耗的 token 不会
  // 出现在 Copher 的 message.updated 事件里，所以设置页要把网关那部分也并进来。
  const { data: usage, loading: usageLoading, reload: reloadUsage } = useFetch<{
    input: number;
    output: number;
    cacheRead: number;
    cacheWrite: number;
    total: number;
  }>("/api/usage/today?projectID=*");
  const [gatewayUsage, setGatewayUsage] = useState<number | null>(null);
  const reloadGatewayUsage = useCallback(() => {
    if (!isDesktopNative()) return;
    void adminApi<{ keys: { secret: string; used_today: number }[] }>("GET", "/admin/usage")
      .then((u) =>
        setGatewayUsage(
          (u?.keys ?? []).reduce((sum, k) => sum + (Number(k.used_today) || 0), 0),
        ),
      )
      .catch(() => setGatewayUsage(null));
  }, []);
  useEffect(() => {
    reloadGatewayUsage();
  }, [reloadGatewayUsage]);
  const reloadAllUsage = useCallback(() => {
    void reloadUsage();
    reloadGatewayUsage();
  }, [reloadGatewayUsage, reloadUsage]);
  const totalUsage = (usage?.total ?? 0) + (gatewayUsage ?? 0);

  // 本机字体清单：桌面壳的 WKWebView 拿不到 Local Font Access，列表由 sidecar
  // 读本机字体文件给出（读一次缓存住，字体没装就不在列表里）。
  const fontList = useFetch<{ fonts: string[] }>("/api/fonts");
  const fontOptions = fontList.data?.fonts ?? [];

  const pickWallpaper = useCallback(async () => {
    try {
      const data = await chooseWallpaper();
      if (data === null) return;
      setWallpaper(wallpaperZone, { image: data });
      toast(t("settings.wallpaperSet"), "success");
    } catch {
      toast(t("settings.wallpaperFailed"), "error");
    }
  }, [setWallpaper, t, toast, wallpaperZone]);

  return (
    <div className="space-y-3.5">
      <Group label={t("settings.theme")}>
        <Segmented
          options={[
            { value: "dark", label: t("settings.dark") },
            { value: "light", label: t("settings.light") },
            { value: "monokai", label: t("settings.monokai") },
            { value: "beige", label: t("settings.beige") },
            { value: "pink", label: t("settings.pink") },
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

      <Group label={t("settings.tagline")}>
        <input
          value={tagline}
          onChange={(e) => setTagline(e.target.value)}
          placeholder={t("welcome.tagline")}
          spellCheck={false}
          maxLength={80}
          className={inputCls}
        />
        <p className="text-[11px] leading-relaxed text-faint">{t("settings.taglineHint")}</p>
      </Group>

      {isDesktopNative() ? (
        <>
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

          {/* 紧跟在「执行流水线自动弹出」下方：两者管的是同一件事——C 区在没点功能页时
              到底留给谁（流水线还是欢迎页），隔着一堆外观设置会看不出它们是邻居。 */}
          <Group label={t("settings.welcomePersistent")}>
            <div className="flex items-center justify-between rounded-[10px] border border-line bg-sunken px-2.5 py-2">
              <span className="text-[12px] text-muted">{t("settings.welcomePersistentHint")}</span>
              <Switch
                checked={welcomePersistent}
                onChange={setWelcomePersistent}
                title={t("settings.welcomePersistent")}
              />
            </div>
          </Group>

          {/* Bot群工作 入口开关：仅 MyGo 桌面版可切换，关闭后侧栏不再显示入口并收起该面板。 */}
          {isMyGoShell() ? (
            <Group label={t("settings.workgroup")}>
              <div className="flex items-center justify-between rounded-[10px] border border-line bg-sunken px-2.5 py-2">
                <span className="text-[12px] text-muted">{t("settings.workgroupHint")}</span>
                <Switch
                  checked={workgroupEnabled}
                  onChange={setWorkgroupEnabled}
                  title={t("settings.workgroup")}
                />
              </div>
            </Group>
          ) : null}
        </>
      ) : null}

      {/* 金标徽章放在流水线那两项之后：它是 A 区品牌行上的装饰，桌面壳才有的位置，
          跟外观设置里的语言/声音/开屏不是一类。浏览器里没有这几项，单独成组挂在外面。 */}
      <Group label={t("settings.goldBadge")}>
        <input
          value={goldBadge}
          onChange={(e) => setGoldBadge(e.target.value)}
          placeholder={t("settings.goldBadgeHint")}
          spellCheck={false}
          maxLength={24}
          className={inputCls}
        />
      </Group>

      {isDesktopNative() ? (
        <Group label={t("settings.wallpaper")}>
          <div className="rounded-[10px] border border-line bg-sunken p-2.5">
            <Segmented
              options={[
                { value: "a", label: t("settings.wallpaperZoneA") },
                { value: "b", label: t("settings.wallpaperZoneB") },
                { value: "c", label: t("settings.wallpaperZoneC") },
              ]}
              value={wallpaperZone}
              onChange={(v) => setWallpaperZone(v as "a" | "b" | "c")}
            />
            {(() => {
              const cfg = wallpaper[wallpaperZone];
              const [px, py] = cfg.position;
              return (
                <>
                  <div
                    className="relative mb-2 mt-2 h-28 w-full cursor-crosshair overflow-hidden rounded-md border border-line bg-cover"
                    style={cfg.image ? { backgroundImage: `url("${cfg.image}")`, backgroundSize: "cover", backgroundPosition: `${px}% ${py}%` } : undefined}
                    onPointerDown={(e) => {
                      if (!cfg.image) return;
                      const rect = e.currentTarget.getBoundingClientRect();
                      const x = Math.max(0, Math.min(100, Math.round(((e.clientX - rect.left) / rect.width) * 100)));
                      const y = Math.max(0, Math.min(100, Math.round(((e.clientY - rect.top) / rect.height) * 100)));
                      setWallpaper(wallpaperZone, { position: [x, y] });
                    }}
                    title={t("settings.wallpaperPositionHint")}
                  >
                    {cfg.image ? (
                      <span
                        className="pointer-events-none absolute h-3 w-3 -translate-x-1/2 -translate-y-1/2 rounded-full border-2 border-white bg-accent shadow-pop"
                        style={{ left: `${px}%`, top: `${py}%` }}
                      />
                    ) : null}
                  </div>
                  <p className="mb-2 text-[11px] leading-relaxed text-faint">{t("settings.wallpaperHint")}</p>
                  <div className="mb-2.5">
                    <div className="mb-1 flex items-center justify-between text-[11px] text-muted">
                      <span>{t("settings.wallpaperClarity")}</span>
                      <span className="font-mono text-fg">{cfg.clarity}%</span>
                    </div>
                    <input
                      type="range"
                      min={0}
                      max={100}
                      step={1}
                      value={cfg.clarity}
                      onChange={(e) => setWallpaper(wallpaperZone, { clarity: Number(e.target.value) })}
                      className="range-thin"
                      style={{ ["--range-pct" as string]: `${cfg.clarity}%` } as React.CSSProperties}
                      aria-label={t("settings.wallpaperClarity")}
                    />
                  </div>
                  <div className="flex gap-1.5">
                    <button onClick={() => void pickWallpaper()} className={cn(btn, "flex-1 justify-center gap-1.5")}>
                      <ImagePlus size={13} />
                      {cfg.image ? t("settings.wallpaperChange") : t("settings.wallpaperPick")}
                    </button>
                    {cfg.image ? (
                      <button
                        onClick={() => {
                          setWallpaper(wallpaperZone, { image: null });
                          toast(t("settings.wallpaperCleared"), "success");
                        }}
                        className={cn(btnGhost, "justify-center gap-1.5")}
                        title={t("settings.wallpaperClear")}
                      >
                        <Trash2 size={13} />
                      </button>
                    ) : null}
                  </div>
                </>
              );
            })()}
          </div>
        </Group>
      ) : null}


      <Group label={t("settings.feedback")}>
        <div className="space-y-2 rounded-[10px] border border-line bg-sunken px-2.5 py-2">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] text-muted">{t("settings.feedbackConsent")}</span>
            <Switch
              checked={feedbackState?.consent ?? false}
              onChange={(v) => void saveFeedbackConsent(v)}
              disabled={feedbackSaving}
              title={t("settings.feedbackConsent")}
            />
          </div>
          <div className="text-[10.5px] leading-relaxed text-faint">{t("settings.feedbackHint")}</div>
          {feedbackState?.blockedBy ? (
            <div className="text-[10.5px] leading-relaxed text-warn">{feedbackState.blockedBy}</div>
          ) : null}
          <div className="flex items-center gap-2">
            <button
              onClick={() => void sendFeedbackReports()}
              disabled={feedbackSending || !serverUp || !(feedbackState?.canSend ?? false)}
              className={cn(btnOutline, "px-2 py-1 text-[11px]")}
            >
              {feedbackSending ? t("settings.feedbackSending") : t("settings.feedbackSend")}
            </button>
          </div>
        </div>
      </Group>

      <Group label={t("settings.compact")}>
        <div className="space-y-2 rounded-[10px] border border-line bg-sunken px-2.5 py-2">
          <div className="text-[10.5px] leading-relaxed text-faint">{t("settings.compactHint")}</div>
          <div className="flex items-center gap-2">
            {compactConfirming ? (
              <>
                <button
                  onClick={() => void runCompact()}
                  disabled={compactRunning}
                  className={cn(btn, "bg-err px-2 py-1 text-[11px] text-white hover:bg-err/90 active:scale-[0.98] disabled:opacity-50")}
                >
                  {compactRunning ? t("settings.compactRunning") : t("settings.compactBtn")}
                </button>
                <button
                  onClick={() => setCompactConfirming(false)}
                  disabled={compactRunning}
                  className={cn(btnOutline, "px-2 py-1 text-[11px]")}
                >
                  {t("settings.compactCancel")}
                </button>
              </>
            ) : (
              <button
                onClick={() => setCompactConfirming(true)}
                disabled={compactRunning}
                className={cn(btnOutline, "px-2 py-1 text-[11px]")}
              >
                {compactRunning ? t("settings.compactRunning") : t("settings.compactBtn")}
              </button>
            )}
          </div>
          {/* 释放量留在这里，不只在 toast 里闪一下：清理是低频动作，人下次
              回到设置页还应该看得到上一次的结果。 */}
          {compactFreed !== null ? (
            <div className="text-[10.5px] text-muted">
              {t("settings.compactLast").replace("{size}", fmtBytes(compactFreed))}
            </div>
          ) : null}
        </div>
      </Group>

      {isDesktopNative() ? <AmbientSection toast={toast} /> : null}

      {/* Agent 参数编辑是桌面端设置页的能力：写入本机 copher.json，留空即回落内置默认。
          MyGo 桌面版不允许改 Agent 参数，统一使用内置默认，只保留 Tauri 桌面端的入口。 */}
      {isDesktopNative() && !isMyGoShell() ? <AgentSettings toast={toast} /> : null}

      <Group label={t("settings.fontUI")}>
        <FontField
          value={fontUI}
          onChange={setFontUI}
          size={fontUISize}
          onSizeChange={setFontUISize}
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
          size={fontCodeSize}
          onSizeChange={setFontCodeSize}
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
            onClick={() => reloadAllUsage()}
            className={cn(btnGhost, "px-1.5")}
            title={t("files.refresh")}
          >
            <RefreshCw size={12} className={usageLoading ? "anim-spin" : undefined} />
          </button>
        }
      >
        {usageLoading && !usage && gatewayUsage === null ? (
          <div className="flex items-center justify-center py-3 text-[11.5px] text-faint">
            {t("settings.usageLoading")}
          </div>
        ) : usage || gatewayUsage !== null ? (
          <div className="space-y-2">
            <div className="flex items-baseline gap-2">
              <span className="font-mono text-[22px] font-medium leading-none text-accent">
                {fmtTokens(totalUsage)}
              </span>
              <span className="text-[11px] text-faint">{t("settings.usageTotal")}</span>
            </div>
            <div className="grid grid-cols-3 gap-1.5">
              <UsageCell label={t("settings.usageInput")} value={usage?.input ?? 0} />
              <UsageCell label={t("settings.usageOutput")} value={usage?.output ?? 0} />
              <UsageCell label={t("settings.usageCache")} value={(usage?.cacheRead ?? 0) + (usage?.cacheWrite ?? 0)} />
            </div>
            {gatewayUsage !== null ? (
              <div className="text-[10.5px] text-faint">
                {t("settings.usageGateway")} {fmtTokens(gatewayUsage)}
              </div>
            ) : null}
          </div>
        ) : (
          <div className="py-3 text-center text-[11.5px] text-faint">—</div>
        )}
      </Group>

      <div className={cn(panelCls, "space-y-2 px-3 py-2.5")}>
        <div className="flex items-center gap-2 text-[12px]">
          <span className="text-faint">{t("common.version")}</span>
          <span className="font-mono text-fg">
            {notConfigured ? APP_VERSION : version || "—"}
          </span>
          {!notConfigured ? (
            <Pill tone={serverUp ? "ok" : "err"} className="ml-auto">
              {serverUp ? t("common.connected") : t("common.error")}
            </Pill>
          ) : (
            <span className="ml-auto text-[10.5px] text-faint">
              {t("settings.versionNotConfigured")}
            </span>
          )}
        </div>
        {project ? (
          <div className="flex items-center gap-2 text-[12px]">
            <span className="text-faint">project</span>
            <span className="truncate font-mono text-muted">{project}</span>
          </div>
        ) : null}
        {connectionBase ? (
          <div className="flex items-center gap-2 text-[12px]">
            <span className="flex min-w-0 items-center gap-1.5 text-faint">
              <Server size={11} />
              server
            </span>
            <span className="truncate font-mono text-muted">{connectionBase}</span>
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
        {connectionBase ? (
          <p className="text-[10.5px] leading-relaxed text-faint">{t("settings.connectionHint")}</p>
        ) : null}
      </div>

      {!notConfigured ? <UpdateSection /> : null}

      {!serverUp ? (
        <p className="rounded-[10px] border border-err/40 bg-err-soft px-3 py-2 text-[11.5px] leading-relaxed text-err">
          {t("common.offlineHint")}
        </p>
      ) : null}
    </div>
  );
}

// 唤醒模式：桌面壳专属。开关同时写入壳的设置（窗口形态与快捷键）和 sidecar 的
// /api/ambient（模式状态、任务目录）。也可以在对话里用「开启唤醒模式」让 Agent
// 调用同名工具打开，这里是手动入口。
function AmbientSection({ toast }: { toast: (msg: string) => void }) {
  const t = useStore((s) => s.t);
  const [wake, setWake] = useState(false);
  const [wakeModel, setWakeModel] = useState("");
  const [hotkey, setHotkey] = useState("CommandOrControl+Shift+W");
  const [saving, setSaving] = useState(false);
  const models = useStore((s) => s.models);
  const pickable = useMemo(
    () => models.filter((m) => m.ref && !m.hidden),
    [models],
  );
  const label = (ref: string) => {
    const m = models.find((x) => x.ref === ref);
    return m?.name || ref;
  };

  useEffect(() => {
    let alive = true;
    void ambientGetMode().then((s) => {
      if (!alive || !s) return;
      setWake(!!s.wake);
      if (s.wake_hotkey) setHotkey(s.wake_hotkey);
    });
    // 模型只存在 sidecar 的 ambient 状态里，壳的设置里没有。
    void api<{
      modes?: Record<string, { enabled?: boolean; model?: string; hotkey?: string }>;
    }>("/api/ambient")
      .then((s) => {
        if (!alive) return;
        if (s.modes?.wake?.model) setWakeModel(s.modes.wake.model);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, []);

  const toggle = useCallback(
    async (enabled: boolean) => {
      setSaving(true);
      try {
        const shell = await ambientSetMode("wake", enabled, hotkey);
        setWake(!!shell.wake);
        if (shell.wake_hotkey) setHotkey(shell.wake_hotkey);
        await api("/api/ambient", {
          method: "PATCH",
          body: { mode: "wake", enabled },
        });
        if (enabled) await ambientCollapse("wake");
        else {
          // 关掉唤醒模式时把已经弹出的输入框一起收掉：wake 窗平时是隐藏的，
          // 但用户可能正开着它来设置里点「关」，只恢复主窗会让它一直挂在屏幕上。
          await ambientClose("wake");
          await ambientRestore();
        }
        toast(enabled ? t("settings.wakeOn") : t("settings.wakeOff"));
      } catch (e) {
        toast(`${t("settings.saveFailed")}: ${e instanceof Error ? e.message : String(e)}`);
      } finally {
        setSaving(false);
      }
    },
    [hotkey, toast, t]
  );

  const saveModel = useCallback(
    async (model: string) => {
      setWakeModel(model);
      try {
        await api("/api/ambient", {
          method: "PATCH",
          body: { mode: "wake", model },
        });
        toast(t("settings.wakeModelSaved"));
      } catch (e) {
        toast(`${t("settings.saveFailed")}: ${e instanceof Error ? e.message : String(e)}`);
      }
    },
    [toast, t]
  );

  const saveHotkey = useCallback(async () => {
    setSaving(true);
    try {
      const shell = await ambientSetMode("wake", wake, hotkey);
      if (shell.wake_hotkey) setHotkey(shell.wake_hotkey);
      toast(t("settings.wakeHotkeySaved"));
    } catch (e) {
      toast(`${t("settings.saveFailed")}: ${e instanceof Error ? e.message : String(e)}`);
    } finally {
      setSaving(false);
    }
  }, [wake, hotkey, toast, t]);

  const rowCls = "flex items-center gap-2.5 text-[12px]";

  return (
    <Group label={t("settings.wakeMode")}>
      <div className="space-y-2.5">
        <div className={rowCls}>
          <Segmented
            options={[
              { value: "on", label: t("settings.on") },
              { value: "off", label: t("settings.off") },
            ]}
            value={wake ? "on" : "off"}
            onChange={(v) => {
              if (v !== (wake ? "on" : "off")) void toggle(v === "on");
            }}
          />
          {wake ? (
            <button
              type="button"
              title={t("settings.wakeHide")}
              aria-label={t("settings.wakeHide")}
              disabled={saving}
              onClick={() => void ambientCollapse("wake")}
              className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-line bg-sunken text-muted transition-colors hover:border-accent/50 hover:text-accent disabled:cursor-not-allowed disabled:opacity-50"
            >
              <EyeOff size={13} />
            </button>
          ) : null}
        </div>

        {/* 任务模型：标题一行、选择器另起一行并占满宽度。选项名（供应商 + 模型全名）
            动辄二三十个字符，和标题挤在同一行时下拉会被压到只剩一两个字的宽度。 */}
        <div className="space-y-1.5">
          <label htmlFor="wake-model" className="block text-[11px] text-faint">
            {t("settings.wakeModel")}
          </label>
          <span className="relative flex h-7 w-full items-center">
            <select
              id="wake-model"
              value={wakeModel}
              disabled={saving}
              onChange={(e) => void saveModel(e.target.value)}
              className="h-full w-full appearance-none truncate rounded-md border border-line bg-surface pr-7 pl-2 text-[11.5px] text-fg outline-none transition-colors hover:border-line-strong focus:border-accent disabled:opacity-50"
            >
              <option value="">{t("settings.wakeModelDefault")}</option>
              {pickable.map((m) => (
                <option key={m.ref} value={m.ref} title={label(m.ref)}>
                  {label(m.ref)}
                </option>
              ))}
            </select>
            <ChevronDown size={11} className="pointer-events-none absolute right-2 text-faint" />
          </span>
        </div>

        <div className="space-y-1.5">
          <label htmlFor="wake-hotkey" className="block text-[11px] text-faint">
            {t("settings.wakeHotkey")}
          </label>
          <div className="flex items-center gap-2">
            <input
              id="wake-hotkey"
              value={hotkey}
              onChange={(e) => setHotkey(e.target.value)}
              disabled={saving || !wake}
              className="min-w-0 flex-1 rounded-[7px] border border-line bg-sunken px-2 py-1 font-mono text-[11.5px] text-fg"
              placeholder="CommandOrControl+Shift+W"
            />
            <button onClick={() => void saveHotkey()} disabled={saving || !wake} className={cn(btn, "px-2")}>
              {t("common.save")}
            </button>
          </div>
        </div>
      </div>
    </Group>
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
          {isDesktopNative() ? (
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
  size,
  onSizeChange,
  placeholder,
  hint,
  sample,
  mono,
  options,
  loading,
}: {
  value: string;
  onChange: (v: string) => void;
  size: number;
  onSizeChange: (v: number) => void;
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

      {/* 字号调节：一条连续百分比滑条，1%–150%，100% 是默认字号，样本实时跟着缩放 */}
      <div className="space-y-1">
        <div className="flex items-center justify-between text-[11px] text-muted">
          <span>{t("settings.fontSize")}</span>
          <span className="flex items-center gap-1.5">
            <span className="font-mono text-fg">{size}%</span>
            {size !== FONT_SIZE_DEFAULT ? (
              <button
                onClick={() => onSizeChange(FONT_SIZE_DEFAULT)}
                title={t("settings.fontSizeReset")}
                className="rounded p-0.5 text-faint transition-colors hover:text-fg"
              >
                <RotateCcw size={11} />
              </button>
            ) : null}
          </span>
        </div>
        <input
          type="range"
          min={FONT_SIZE_MIN}
          max={FONT_SIZE_MAX}
          step={1}
          value={size}
          onChange={(e) => onSizeChange(Number(e.target.value))}
          className="range-thin"
          style={
            {
              ["--range-pct" as string]: `${((size - FONT_SIZE_MIN) / (FONT_SIZE_MAX - FONT_SIZE_MIN)) * 100}%`,
            } as React.CSSProperties
          }
          aria-label={t("settings.fontSize")}
        />
        <div className="flex items-center justify-between font-mono text-[10px] text-faint">
          <span>{FONT_SIZE_MIN}%</span>
          <span>{FONT_SIZE_MAX}%</span>
        </div>
      </div>

      {/* 实时样本：写的是字体名、调的是字号，看到的就该是这笔字落在这套界面上的样子 */}
      <div
        className={cn("truncate rounded-[10px] border border-line bg-sunken px-2.5 py-2 text-[12.5px] text-muted", mono && !custom && "font-mono")}
        style={{
          ...(custom ? { fontFamily: fontStack(value, mono ? "code" : "ui") } : null),
          fontSize: `calc(${size / 100} * 12.5px)`,
        }}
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
