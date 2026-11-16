"use client";

import {
  Cpu,
  FolderTree,
  GitBranch,
  ListChecks,
  MessageSquare,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Plug,
  ScrollText,
  Server,
  Settings,
  Sparkles,
  SquareTerminal,
  Sun,
  Timer,
  Volume2,
  VolumeX,
  Wrench,
} from "lucide-react";
import { useEffect, useState } from "react";
import { cn } from "./ui";
import { isDesktop } from "@/lib/desktop";
import type { Key } from "@/lib/i18n";
import { useStore, type Panel, type Theme } from "@/store/useStore";

type IconType = React.ComponentType<{ size?: number; className?: string }>;

// 那颗按钮仍是深浅两态，Monokai 只从【设置】里那一排分段控件进。三态循环看着更周全，
// 实际会劫持肌肉记忆：一个从没选过 Monokai 的人在深色下点一下，等着的是浅色，得到的
// 却是一套陌生的编辑器配色，再点一下才走掉 —— 而它自己那条路（设置里三个名字并排）本来
// 就在同一个界面上。所以这里只认"当前偏暗吗"：深色与 Monokai 都算暗，点了回浅色。
const nextTheme = (v: Theme): Theme => (v === "light" ? "dark" : "light");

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
];

export function TopBar() {
  const t = useStore((s) => s.t);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);
  const theme = useStore((s) => s.theme);
  const setTheme = useStore((s) => s.setTheme);
  const lang = useStore((s) => s.lang);
  const setLang = useStore((s) => s.setLang);
  const sound = useStore((s) => s.sound);
  const setSound = useStore((s) => s.setSound);
  const sidebarOpen = useStore((s) => s.sidebarOpen);
  const setSidebarOpen = useStore((s) => s.setSidebarOpen);
  const permissions = useStore((s) => s.permissions);

  // 静态导出的首屏里 __TAURI__ 还不存在，所以只能在挂载后问一次，不能写在模块顶层。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktop()), []);

  return (
    <header className="flex h-11 shrink-0 items-center gap-3 border-b border-line bg-surface/70 px-3 backdrop-blur">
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
        <button
          onClick={() => setPanel(null)}
          className={cn(
            "rounded-lg p-1.5 transition-colors",
            panel === null ? "bg-accent-soft text-accent" : "text-faint hover:bg-raised hover:text-fg",
          )}
          title={t("nav.chat")}
        >
          <MessageSquare size={15} />
        </button>
        {PANELS.filter((p) => !p.desktop || desktop).map(({ id, icon: Icon, label }) => (
          <button
            key={id}
            onClick={() => setPanel(panel === id ? null : id)}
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
        <button
          onClick={() => setLang(lang === "zh" ? "en" : "zh")}
          className="rounded-lg px-1.5 py-1 font-mono text-[11px] font-medium text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("settings.language")}
        >
          {lang === "zh" ? "中" : "EN"}
        </button>
        <button
          onClick={() => setTheme(nextTheme(theme))}
          className="rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("settings.theme")}
        >
          {theme === "light" ? <Moon size={15} /> : <Sun size={15} />}
        </button>
        <button
          onClick={() => setPanel("settings")}
          className={cn(
            "rounded-lg p-1.5 transition-colors",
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
