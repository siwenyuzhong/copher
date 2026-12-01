"use client";

import {
  Cpu,
  FolderTree,
  GitBranch,
  ListChecks,
  MessageSquare,
  PanelLeftClose,
  PanelLeftOpen,
  Plug,
  ScrollText,
  Server,
  Settings,
  Sparkles,
  SquareTerminal,
  Timer,
  Volume2,
  VolumeX,
  Workflow,
  Wrench,
} from "lucide-react";
import { useEffect, useState } from "react";
import { cn } from "./ui";
import { useGatewayUp } from "./freetokens";
import { isDesktopNative } from "@/lib/desktop";
import type { Key } from "@/lib/i18n";
import { useStore, type Panel } from "@/store/useStore";

type IconType = React.ComponentType<{ size?: number; className?: string }>;

// desktop: true 的入口只在桌面壳里出现。终端那条路由服务端默认不注册，只有桌面壳
// 会带 -terminals 起服务，浏览器里点了只会拿到一句"没有开放"，不如不给这个按钮。
const PANELS: { id: Panel; icon: IconType; label: Key; desktop?: boolean }[] = [
  { id: "models", icon: Cpu, label: "nav.models" },
  { id: "skills", icon: Sparkles, label: "nav.skills" },
  { id: "tools", icon: Wrench, label: "nav.tools" },
  { id: "mcp", icon: Plug, label: "nav.mcp" },
  { id: "jobs", icon: Timer, label: "nav.jobs" },
  { id: "audit", icon: ScrollText, label: "nav.audit" },
  { id: "files", icon: FolderTree, label: "nav.files" },
  { id: "vcs", icon: GitBranch, label: "nav.vcs" },
  { id: "terminal", icon: SquareTerminal, label: "nav.terminal", desktop: true },
  { id: "remote", icon: Server, label: "nav.remote" },
  // 执行流水线：只读的一层动画展示，画的是 todo 工具已经在推的那份任务清单。它不接管
  // 任何面板的默认位置 —— 用户点它才开，开了也不改变任务本身的跑法。
  // desktop: true 是用户要的那条界：这套动效只为桌面版的等待而做，CLI/TUI 里没有右侧
  // 面板可开（那份界面自己有一套进度条），浏览器和手机壳里也不给这颗按钮。
  // 用 isDesktopNative()：手机壳同样有 __TAURI__，但那是远程客户端，没有这套动效。
  { id: "flow", icon: Workflow, label: "flow.title", desktop: true },
];

export function TopBar() {
  const t = useStore((s) => s.t);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);
  const lang = useStore((s) => s.lang);
  const setLang = useStore((s) => s.setLang);
  const sound = useStore((s) => s.sound);
  const setSound = useStore((s) => s.setSound);
  const sidebarOpen = useStore((s) => s.sidebarOpen);
  const setSidebarOpen = useStore((s) => s.setSidebarOpen);
  const permissions = useStore((s) => s.permissions);
  const welcomePersistent = useStore((s) => s.welcomePersistent);

  // 静态导出的首屏里 __TAURI__ 还不存在，所以只能在挂载后问一次，不能写在模块顶层。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);
  // M 按钮前那颗呼吸绿点只在桌面壳里有意义（手机与浏览器不跑 freetokens sidecar）。
  const gatewayUp = useGatewayUp(desktop);

  return (
    // 这一条是文档流里的顶栏，不是浮在内容之上的浮层：背后只有纯色画布，模糊等于把
    // 纯色再糊一遍，看不出差别，却让 WebKit 为每帧去取背景快照。长会话切换时那一下
    // 卡顿与随之而来的「先模糊后清晰」就是它带来的，桌面端不需要它。
    <header data-wallpaper-zone="a" data-tauri-drag-region className="wallpapered topbar-safe relative z-20 flex min-h-11 shrink-0 items-center gap-3 border-b border-line bg-surface px-3 pt-[env(safe-area-inset-top)]">
      {/* 会话栏收起只在桌面宽度有意义：窄屏下它本来就是浮层，由左下角那个按钮管着 */}
      <button
        onClick={() => setSidebarOpen(!sidebarOpen)}
        className="hidden shrink-0 rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg md:block"
        aria-label={t("nav.toggleSidebar")}
        title={t("nav.toggleSidebar")}
      >
        {sidebarOpen ? <PanelLeftClose size={15} /> : <PanelLeftOpen size={15} />}
      </button>

      <div className="flex items-center gap-2">
        <img src="/icon.svg" alt="Copher" className="h-6 w-6 shrink-0 rounded-[6px]" />
        <span className="text-[14px] font-semibold tracking-tight">Copher</span>
      </div>

      {permissions.length ? (
        <span className="flex items-center gap-1 rounded-md border border-warn/40 bg-err-soft px-1.5 py-0.5 text-[10.5px] text-warn">
          <ListChecks size={11} />
          {t("permission.pending", { n: permissions.length })}
        </span>
      ) : null}

      <div className="ml-auto flex items-center gap-0.5">
        {/* 这些面板在窄屏并不渲染（PanelHost 只 md 以上可见），按钮点了也没反应，
            手机上让位给底部导航，避免顶栏挤成一团。 */}
        <div className="hidden items-center gap-0.5 md:flex">
        <button
          onClick={() => setPanel(useStore.getState().welcomePersistent ? "welcome" : null)}
          className={cn(
            "rounded-lg p-1.5 transition-colors",
            (panel === null || (welcomePersistent && panel === "welcome")) ? "bg-accent-soft text-accent" : "text-faint hover:bg-raised hover:text-fg",
          )}
          title={t("nav.chat")}
        >
          <MessageSquare size={15} />
        </button>
        {PANELS.filter((p) => !p.desktop || desktop).map(({ id, icon: Icon, label }) => (
          <button
            key={id}
            onClick={() => setPanel(panel === id ? (welcomePersistent ? "welcome" : null) : id)}
            className={cn(
              "rounded-lg p-1.5 transition-colors",
              panel === id ? "bg-accent-soft text-accent" : "text-faint hover:bg-raised hover:text-fg",
            )}
            title={t(label)}
          >
            <Icon size={15} />
          </button>
        ))}

          <span className="mx-1 h-5 w-px bg-line" />

          <button
            onClick={() => setSound(!sound)}
            className="rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg"
            title={t("settings.sound")}
          >
            {sound ? <Volume2 size={15} /> : <VolumeX size={15} />}
          </button>
        </div>

        <button
          onClick={() => setLang(lang === "zh" ? "en" : "zh")}
          className="rounded-lg px-1.5 py-1 font-mono text-[11px] font-medium text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("settings.language")}
        >
          {lang === "zh" ? "中" : "EN"}
        </button>
        {/* 呼吸圆点放在 M 按钮内部、文字左侧：它不是 M 之外的装饰，而是按钮状态的一部分，
            选中时 accent 底色方块要把它一起包进去。M 自身用 pl 让出圆点宽度，
            视觉上仍居中于方形按钮。熄灭时不渲染，M 自然回到正中。 */}
        <button
          onClick={() => setPanel(panel === "freetokens" ? null : "freetokens")}
          className={cn(
            // 和旁边的图标按钮同尺寸（15px 图标 + p-1.5 = 27px），选中时的底色方块才一致
            "hidden h-[27px] w-[27px] place-items-center rounded-lg text-[11.5px] font-semibold leading-none transition-colors md:grid",
            gatewayUp ? "grid-cols-[5px_auto] gap-[1px] pl-[3px]" : "grid-cols-[auto]",
            panel === "freetokens" ? "bg-accent-soft text-accent" : "text-faint hover:bg-raised hover:text-fg",
          )}
          title={t("nav.freetokens")}
        >
          {gatewayUp && (
            <span
              aria-hidden
              className="h-[5px] w-[5px] rounded-full bg-[var(--c-ok)]"
              style={{ animation: "breathe 2.4s ease-in-out infinite" }}
            />
          )}
          M
        </button>
        <button
          onClick={() => setPanel("settings")}
          className={cn(
            "hidden rounded-lg p-1.5 transition-colors md:block",
            panel === "settings" ? "bg-accent-soft text-accent" : "text-faint hover:bg-raised hover:text-fg",
          )}
          title={t("settings.title")}
        >
          <Settings size={15} />
        </button>
      </div>
    </header>
  );
}
