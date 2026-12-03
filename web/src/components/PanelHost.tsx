"use client";

import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Loader, Maximize2, Minimize2, X } from "lucide-react";
import { cn, Spin } from "./ui";
import { useFullscreenPreview } from "./FullscreenPreview";
import { SettingsPanel } from "./SettingsPanel";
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
import { TreePanel } from "./panels/TreePanel";
import { FreeTokensPanel } from "./freetokens";
import { FlowPanel } from "./panels/lazy";
import type { Key } from "@/lib/i18n";
import { useStore, type Panel } from "@/store/useStore";
import { useFetch } from "@/lib/useFetch";
import { isDesktopNative } from "@/lib/desktop";

const TITLES: Record<Exclude<Panel, null>, Key> = {
  models: "nav.models",
  skills: "nav.skills",
  tools: "nav.tools",
  mcp: "nav.mcp",
  jobs: "nav.jobs",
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
      <span className="shrink-0 truncate text-[13px] font-medium text-fg">
        {t(TITLES[panel as keyof typeof TITLES])}{badge !== null ? ` · ${badge}` : null}
      </span>
      <div className="ml-auto flex shrink-0 items-center gap-1">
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

// 送达顶栏的版本：槽位由 TopBar 在第一帧之后挂到 store 上，没到位就先什么都不画。
function PanelTitleSlot(props: PanelTitleProps) {
  const slot = useStore((s) => s.topbarSlots.panel);
  if (!slot) return null;
  return createPortal(<PanelTitle {...props} />, slot);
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
  // 桌面壳判定放在 state 里（与服务端预渲染保持一致），它决定标题带画在哪。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);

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
  const termFull = useFullscreenPreview(`${panel ?? ""}:${sid ?? ""}`, { exitOnEsc: false });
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
      className={cn(
        "wallpapered anim-slide flex h-full min-h-0 shrink-0 flex-col bg-zone-b",
        termExpanded ? "fixed inset-0 z-50 w-full" : "w-[440px] border-l border-line",
      )}
    >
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
      {/* 流水线要贴着面板边缘铺满；Git/终端自己管理内部滚动、撑满整列高度；
          别的面板仍是常规的内边距可滚动区 */}
      <div
        className={cn(
          "min-h-0 flex-1",
          panel === "flow"
            ? "flex flex-col overflow-hidden"
            : panel === "vcs" || panel === "terminal"
              ? "flex flex-col overflow-hidden p-3.5"
              : "overflow-y-auto p-3.5",
        )}
      >
        <Body panel={panel} flowFull={flowFull.full} toggleFlowFull={flowFull.toggle} />
      </div>
    </aside>
  );
}
