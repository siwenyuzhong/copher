"use client";

import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Loader, Maximize2, Minimize2, Play, Radar, X } from "lucide-react";
import { cn, Spin } from "./ui";
import { useFullscreenPreview } from "./FullscreenPreview";
import { SettingsPanel } from "./SettingsPanel";
import { SentryPanel } from "./SentryView";
import { WorkgroupPanel } from "./panels/WorkgroupPanel";
import { AuditPanel } from "./panels/AuditPanel";
import { ModelsPanel, SkillsPanel, ToolsPanel, McpPanel } from "./panels/Catalog";
import { FilesPanel } from "./panels/FilesPanel";
import { JobsPanel } from "./panels/JobsPanel";
import { TerminalPanel } from "./panels/TerminalPanel";
import { RemotePanel } from "./panels/RemotePanel";
import { ChainPanel } from "./panels/ChainPanel";
import { PreviewPanel } from "./panels/PreviewPanel";
import { VcsPanel } from "./panels/VcsPanel";
import { WelcomePanel } from "./panels/WelcomePanel";
import { BrowserPanel } from "./panels/BrowserPanel";
import { TreePanel } from "./panels/TreePanel";
import { FreeTokensPanel } from "./freetokens";
import { FlowPanel } from "./panels/lazy";
import type { Key } from "@/lib/i18n";
import { useStore, type Panel } from "@/store/useStore";
import { api } from "@/lib/api";
import { useFetch } from "@/lib/useFetch";
import { isDesktopLayout, isDesktopNative } from "@/lib/desktop";

// 一次巡逻在空闲的库上 20ms 就回来了。转圈只闪一帧，看起来像点了没反应，所以
// 「巡逻中」这段状态给它一个最小停留：真实的几秒巡逻不受影响，快的补足。正文那颗
// 按钮与标题带那颗共用这一个值。
const MIN_SCAN_MS = 700;

const TITLES: Record<Exclude<Panel, null>, Key> = {
  models: "nav.models",
  skills: "nav.skills",
  tools: "nav.tools",
  mcp: "nav.mcp",
  jobs: "nav.jobs",
  sentry: "nav.sentry",
  workgroup: "nav.workgroup",
  audit: "nav.audit",
  files: "nav.files",
  vcs: "nav.vcs",
  terminal: "nav.terminal",
  remote: "nav.remote",
  freetokens: "nav.freetokens",
  settings: "settings.title",
  chain: "chain.title",
  preview: "preview.title",
  welcome: "nav.welcome",
  tree: "tree.title",
  flow: "flow.title",
  browser: "nav.browser",
};

function Body({ panel, flowFull, toggleFlowFull }: { panel: Exclude<Panel, null>; flowFull: boolean; toggleFlowFull: () => void }) {
  switch (panel) {
    case "models":
      return <ModelsPanel />;
    case "skills":
      return <SkillsPanel />;
    case "tools":
      return <ToolsPanel />;
    case "mcp":
      return <McpPanel />;
    case "jobs":
      return <JobsPanel />;
    case "sentry":
      return <SentryPanel />;
    case "workgroup":
      return <WorkgroupPanel />;
    case "audit":
      return <AuditPanel />;
    case "files":
      return <FilesPanel />;
    case "vcs":
      return <VcsPanel />;
    case "terminal":
      return <TerminalPanel />;
    case "remote":
      return <RemotePanel />;
    case "freetokens":
      return <FreeTokensPanel />;
    case "settings":
      return <SettingsPanel />;
    case "chain":
      return <ChainPanel />;
    case "preview":
      return <PreviewPanel />;
    case "welcome":
      return <WelcomePanel />;
    case "tree":
      return <TreePanel />;
    case "flow":
      return <FlowPanel full={flowFull} onToggleFull={toggleFlowFull} />;
    case "browser":
      return <BrowserPanel />;
  }
}

type PanelTitleProps = {
  panel: NonNullable<ReturnType<typeof useStore.getState>["panel"]> | string;
  badge: number | null;
  doneN: number;
  total: number;
  running: boolean;
  flowFull: { full: boolean; toggle: () => void };
  termFull: { full: boolean; toggle: () => void };
};

// 功能区的标题与它自己的那几颗按钮。抽成一块是因为它有两处落点：浏览器壳里留在
// 面板顶上的标题带里，桌面壳里整块送上顶栏（PanelTitleSlot），两处必须是同一份，
// 否则全屏按钮、进度数字迟早会有一边忘了改。
function PanelTitle({ panel, badge, doneN, total, running, flowFull, termFull }: PanelTitleProps) {
  const t = useStore((s) => s.t);
  return (
    <>
      {/* 面板标题在手机上是多余的：那时 C 区铺满整屏，MobileSettings 自己画了一条标题栏，
          再留一份会把巡逻、开关、关闭三颗按钮挤出 440px 之外。桌面壳与浏览器都用 C 区那一列，
          标题要占满剩余宽度并截断，好让右边那几颗按钮始终在列内。 */}
      <span className="topbar-title-text hidden min-w-0 flex-1 truncate text-[13px] font-medium text-fg md:inline">
        {t(TITLES[panel as keyof typeof TITLES])}{badge !== null ? ` · ${badge}` : null}
      </span>
      <div className="ml-auto flex shrink-0 items-center gap-1">
        {panel === "sentry" ? <SentryTitleActions /> : null}
        {panel === "terminal" ? (
          <button
            onClick={termFull.toggle}
            className="rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
            title={t(termFull.full ? "terminal.exitFull" : "terminal.full")}
          >
            {termFull.full ? <Minimize2 size={13} /> : <Maximize2 size={13} />}
          </button>
        ) : null}
        {panel === "flow" && total ? (
          <>
            <span className="font-mono text-[11.5px] text-fg">{doneN}/{total}</span>
            {running ? (
              <span className="flex items-center gap-1 text-[11.5px] text-accent">
                <Spin><Loader size={11} /></Spin>
                {t("flow.running")}
              </span>
            ) : (
              <span className="text-[11.5px] text-faint">{t("flow.idle")}</span>
            )}
            <button
              onClick={flowFull.toggle}
              className="rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
              title={t(flowFull.full ? "flow.exitFull" : "flow.full")}
            >
              {flowFull.full ? <Minimize2 size={13} /> : <Maximize2 size={13} />}
            </button>
          </>
        ) : null}
        <button
          onClick={() => useStore.getState().setPanel(useStore.getState().welcomePersistent ? "welcome" : null)}
          className="mr-1 rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("panel.close")}
        >
          <X size={14} />
        </button>
      </div>
    </>
  );
}

// 工作群模式下的 C 区关闭钮（浏览器壳）。
//
// 那时 C 区不是 PanelHost，而是那条对话框本身，「关掉这个面板」这颗钮原本长在
// PanelHost 的标题带上，于是切进 Bot群工作后用户找不到出路。桌面壳那颗已经放进
// 顶栏的群列槽位（见 TopBar），浏览器壳没有那颗槽位，就在这里给对话框头顶补一条
// 与 PanelHost 标题带同高的条，钮落在右端，位置与其它面板的关闭钮对得上。
export function WorkgroupPanelClose() {
  const t = useStore((s) => s.t);
  return (
    <div className="flex h-10 shrink-0 items-center justify-end border-b border-line bg-zone-b px-3.5">
      <button
        onClick={() => useStore.getState().setPanel(useStore.getState().welcomePersistent ? "welcome" : null)}
        className="rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        title={t("panel.close")}
        aria-label={t("panel.close")}
      >
        <X size={14} />
      </button>
    </div>
  );
}

// 送达顶栏的版本：槽位由 TopBar 在第一帧之后挂到 store 上，没到位就先什么都不画。
function PanelTitleSlot(props: PanelTitleProps) {
  const slot = useStore((s) => s.topbarSlots.panel);
  if (!slot) return null;
  return createPortal(<PanelTitle {...props} />, slot);
}

// 哨兵那一列的两颗按钮：巡逻与开关。开关真值在 store 上（正文里的滑块读同一份），
// 「正在巡逻」也放在 store 上 —— 按钮在这里、状态在 SentryPanel 里，两边得看同一面旗。
function SentryTitleActions() {
  const t = useStore((s) => s.t);
  const enabled = useStore((s) => s.sentryEnabled);
  const scanning = useStore((s) => s.sentryScanning);
  const toggleSentry = useStore((s) => s.toggleSentry);
  const setSentryScanning = useStore((s) => s.setSentryScanning);

  const scan = async () => {
    if (scanning) return;
    const started = Date.now();
    setSentryScanning(true);
    try {
      await api("/api/sentry/run", { method: "POST" });
      // 巡逻完让那一列重拉一次账目：记账是它的，刷新口令从这里发。
      useStore.getState().bumpSentryReload();
    } catch (e: any) {
      useStore.getState().toast(String(e?.message || e), "error");
    } finally {
      const held = Date.now() - started;
      if (held < MIN_SCAN_MS) await new Promise((r) => setTimeout(r, MIN_SCAN_MS - held));
      setSentryScanning(false);
    }
  };

  return (
    <>
      <button
        onClick={() => void scan()}
        disabled={scanning}
        aria-busy={scanning}
        title={scanning ? t("sentry.scanning") : t("sentry.scanNow")}
        aria-label={t("sentry.scanNow")}
        className={cn(
          "flex h-6 items-center gap-1 rounded-lg border px-1.5 text-[11.5px] transition-colors",
          scanning
            ? "cursor-default border-accent/50 bg-accent-soft text-accent"
            : "border-line text-faint hover:bg-raised hover:text-fg",
        )}
      >
        {scanning ? <Spin><Loader size={11} /></Spin> : <Play size={11} />}
        <span className="hidden md:inline">{scanning ? t("sentry.scanning") : t("sentry.scanNow")}</span>
      </button>
      {/* null = 还没读到服务端，或这份服务没构建哨兵：给一颗不知真值的开关是骗人。 */}
      {enabled === null ? null : (
        <button
          onClick={() => void toggleSentry(!enabled)}
          title={enabled ? t("sentry.off") : t("sentry.on")}
          aria-label={enabled ? t("sentry.off") : t("sentry.on")}
          aria-pressed={enabled}
          className={cn(
            "flex h-6 items-center gap-1 rounded-lg px-1.5 text-[11.5px] transition-colors",
            enabled ? "text-accent hover:bg-raised" : "text-faint hover:bg-raised hover:text-fg",
          )}
        >
          <Radar size={12} />
          <span className="hidden md:inline">{enabled ? t("sentry.on") : t("sentry.off")}</span>
        </button>
      )}
    </>
  );
}

export function PanelHost() {
  const t = useStore((s) => s.t);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);
  const models = useStore((s) => s.models);
  const tasks = useStore((s) => s.tasks);
  const sid = useStore((s) => s.current?.id ?? null);
  const status = useStore((s) => s.current?.status);
  const flowAuto = useStore((s) => s.flowAuto);
  const welcomePersistent = useStore((s) => s.welcomePersistent);
  const panelWidth = useStore((s) => s.panelWidth);
  const setPanelWidth = useStore((s) => s.setPanelWidth);
  // 桌面壳判定放在 state 里（与服务端预渲染保持一致），它决定标题带画在哪。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopLayout()), []);

  // 拖 C 列左边缘调整宽度。拖动用 pointer capture：鼠标移出细条后仍继续跟踪，
  // 松手（含拖到窗口外）都能结束。宽度变化时 ResizeObserver 会把实测值写回
  // --panel-col-w，顶栏的 B/C 槽位随之对齐。
  const dragRef = useRef<{ startX: number; startW: number } | null>(null);
  const [dragging, setDragging] = useState(false);
  const onResizeDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (termExpanded) return;
    e.preventDefault();
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    dragRef.current = { startX: e.clientX, startW: panelWidth };
    setDragging(true);
  };
  const onResizeMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const d = dragRef.current;
    if (!d) return;
    // 向左拖（clientX 变小）→ 面板变宽，符合「向左拉宽」的直觉。
    setPanelWidth(d.startW + (d.startX - e.clientX));
  };
  const endResize = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragRef.current) return;
    dragRef.current = null;
    setDragging(false);
    if ((e.currentTarget as HTMLElement).hasPointerCapture(e.pointerId)) {
      (e.currentTarget as HTMLElement).releasePointerCapture(e.pointerId);
    }
  };

  // 桌面端：当前会话的任务清单从无到有（agent 刚规划出 todo）时，自动把右侧流水线
  // 面板弹出来，让"打包/传送/安检"的实时动效第一时间可见，不用用户先去点顶栏按钮。
  // 只在面板当前关着时弹；用户手动关过或正看着别的面板就不打扰，切换会话也不抢面板。
  // 设置里可以关掉这个自动弹出：动画本身仍在，任务条上的「执行流水线」按钮随时能看。
  const base = useRef<{ sid: string | null; n: number }>({ sid: null, n: 0 });
  useEffect(() => {
    const n = tasks.length;
    if (base.current.sid !== sid) {
      base.current = { sid, n };
      return;
    }
    const appeared = base.current.n === 0 && n > 0;
    base.current.n = n;
    if (appeared && panel === null && isDesktopNative() && flowAuto) setPanel("flow");
  }, [tasks, sid, panel, setPanel, flowAuto]);
  // 欢迎页面常驻：关掉任意功能页后不再让 B 区独占整窗，而是把 C 区留在欢迎页。
  useEffect(() => {
    if (welcomePersistent && panel === null) setPanel("welcome");
  }, [panel, setPanel, welcomePersistent]);
  // 三个目录页的标题带数量：models 走 store 缓存（随 boot 拉取，增删后同步），
  // skills/tools 仅在面板激活时各拉一次，未激活传 null 不发请求，避免多余流量。
  const skillsFetch = useFetch<{ skills: unknown[] }>(panel === "skills" ? "/api/skills" : null);
  const toolsFetch = useFetch<{ tools: unknown[] }>(panel === "tools" ? "/api/tools" : null);

  // 流水线的全屏开关放在标题行：按钮在框外，状态就得留在这一层，切面板/换会话时
  // resetKey 变化自动收回全屏（hook 内部负责把窗口全屏也退掉）。
  const flowFull = useFullscreenPreview(`${panel ?? ""}:${sid ?? ""}`);
  // 终端的全屏不 portal 也不重挂：xterm 的缓冲区跟着 DOM 走，重挂会抹掉屏幕。
  // 这里只把整列 aside 摊满视口，终端实体原地不动。Esc 是终端自己的按键（vim 等），
  // 所以退出全屏只认标题行那颗按钮，不挂 Esc 监听。
  const termFull = useFullscreenPreview(`${panel ?? ""}:${sid ?? ""}`, { exitOnEsc: false, windowFullscreen: false });
  const termExpanded = panel === "terminal" && termFull.full;
  const doneN = tasks.filter((x) => x.status === "done").length;
  const running = status === "running" || status === "waiting";

  if (!panel) return null;
  const badge = (() => {
    if (panel === "models") return models.length;
    if (panel === "skills") return skillsFetch.data?.skills?.length ?? null;
    if (panel === "tools") return toolsFetch.data?.tools?.length ?? null;
    return null;
  })();

  return (
    <aside
      data-wallpaper-zone="c"
      style={termExpanded ? undefined : { width: panelWidth }}
      className={cn(
        "wallpapered flex h-full min-h-0 shrink-0 flex-col bg-zone-b",
        // 入场动画 fill:both 留下的 transform 会让 fixed 被圈在面板列里，展开时不能带；
        // relative 与 fixed 同属 position 工具，按 CSS 源码顺序会盖掉 fixed，也不能带。
        termExpanded ? "fixed inset-0 z-50 w-full" : "relative anim-slide border-l border-line",
      )}
    >
      {/* 左边缘的拖动把手：只有一条窄缝，鼠标移上去变 col-resize。不占内容宽度，
          绝对定位压在 border 上。 */}
      {!termExpanded ? (
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="调整面板宽度"
          onPointerDown={onResizeDown}
          onPointerMove={onResizeMove}
          onPointerUp={endResize}
          onPointerCancel={endResize}
          className={cn(
            "absolute -left-1 top-0 z-20 h-full w-2 cursor-col-resize touch-none",
            dragging && "bg-accent-soft",
          )}
        />
      ) : null}
      {/* 桌面壳：标题与它自己的那几个按钮送上顶栏，和 B 区的会话标题落在同一水平。
          浏览器壳没有那颗槽位，仍是下面这条 40px 的标题带。全屏终端例外——那时整列
          摊满视口，标题本该跟着它走，不能跑到顶栏去。 */}
      {desktop && !termExpanded ? (
        <PanelTitleSlot
          panel={panel}
          badge={badge}
          doneN={doneN}
          total={tasks.length}
          running={running}
          flowFull={flowFull}
          termFull={termFull}
        />
      ) : null}
      <div
        className={cn(
          "h-10 shrink-0 items-center gap-2 border-b border-line bg-zone-b px-3.5",
          desktop && !termExpanded ? "hidden" : "flex",
        )}
      >
        <PanelTitle
          panel={panel}
          badge={badge}
          doneN={doneN}
          total={tasks.length}
          running={running}
          flowFull={flowFull}
          termFull={termFull}
        />
      </div>
      {/* 流水线要贴着面板边缘铺满；Git/终端/文件自己管理内部滚动、撑满整列高度；
          别的面板仍是常规的内边距可滚动区 */}
      <div
        className={cn(
          "min-h-0 flex-1",
          panel === "flow"
            ? "flex flex-col overflow-hidden"
            : panel === "vcs" || panel === "terminal" || panel === "files"
              ? "flex flex-col overflow-hidden p-3.5"
              : "overflow-y-auto p-3.5",
        )}
      >
        <Body panel={panel} flowFull={flowFull.full} toggleFlowFull={flowFull.toggle} />
      </div>
    </aside>
  );
}
