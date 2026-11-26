"use client";

import {
  ArrowLeft,
  ChevronRight,
  Cpu,
  FolderTree,
  GitBranch,
  Plug,
  ScrollText,
  Server,
  Settings,
  Sparkles,
  SquareTerminal,
  Timer,
  Workflow,
  Wrench,
} from "lucide-react";
import { SettingsPanel } from "@/components/SettingsPanel";
import { AuditPanel } from "@/components/panels/AuditPanel";
import { ModelsPanel, SkillsPanel, ToolsPanel, McpPanel } from "@/components/panels/Catalog";
import { FilesPanel } from "@/components/panels/FilesPanel";
import { JobsPanel } from "@/components/panels/JobsPanel";
import { RemotePanel } from "@/components/panels/RemotePanel";
import { FlowPanel } from "@/components/panels/lazy";
import { TerminalPanel } from "@/components/panels/TerminalPanel";
import { VcsPanel } from "@/components/panels/VcsPanel";
import { cn } from "@/components/ui";
import type { Key } from "@/lib/i18n";
import { isDesktop } from "@/lib/desktop";
import { useStore, type Panel } from "@/store/useStore";

// 手机端的「设置」页：把顶部栏原来那批面板入口收进底部 tab。入口与桌面顶栏共用
// 同一份清单（含 desktop-only 的终端/流水线只在桌面壳里露出），点开后用同一套
// 面板组件在全屏里渲染，保证模型添加等入口在手机上也能用。
type Entry = { id: Exclude<Panel, null>; label: Key; icon: React.ComponentType<{ size?: number; className?: string }>; desktop?: boolean };

const ENTRIES: Entry[] = [
  { id: "models", label: "nav.models", icon: Cpu },
  { id: "skills", label: "nav.skills", icon: Sparkles },
  { id: "tools", label: "nav.tools", icon: Wrench },
  { id: "mcp", label: "nav.mcp", icon: Plug },
  { id: "jobs", label: "nav.jobs", icon: Timer },
  { id: "audit", label: "nav.audit", icon: ScrollText },
  { id: "files", label: "nav.files", icon: FolderTree },
  { id: "vcs", label: "nav.vcs", icon: GitBranch },
  { id: "terminal", label: "nav.terminal", icon: SquareTerminal, desktop: true },
  { id: "remote", label: "nav.remote", icon: Server },
  { id: "flow", label: "flow.title", icon: Workflow, desktop: true },
  { id: "settings", label: "settings.title", icon: Settings },
];

// 与 PanelHost 的 TITLES 保持一致；移动端标题栏显示同一份文案。
const TITLES: Record<Entry["id"], Key> = Object.fromEntries(
  ENTRIES.map((e) => [e.id, e.label]),
) as Record<Entry["id"], Key>;

function Body({ panel }: { panel: Entry["id"] }) {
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
    case "flow":
      return <FlowPanel full={false} onToggleFull={() => {}} />;
    case "settings":
      return <SettingsPanel />;
  }
}

export function MobileSettings() {
  const t = useStore((s) => s.t);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);
  const desktop = isDesktop();

  const open = ENTRIES.find((e) => e.id === panel && (!e.desktop || desktop));

  if (open) {
    return (
      <div className="flex h-full min-h-0 flex-col md:hidden">
        <div className="flex h-11 shrink-0 items-center gap-2 border-b border-line bg-surface px-3">
          <button
            onClick={() => setPanel(null)}
            className="rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
            aria-label={t("mobile.settingsBack")}
            title={t("mobile.settingsBack")}
          >
            <ArrowLeft size={16} />
          </button>
          <span className="text-[13px] font-medium">{t(TITLES[open.id])}</span>
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto p-3">
          <Body panel={open.id} />
        </div>
      </div>
    );
  }

  return (
    <div className="h-full overflow-y-auto px-3 py-4 md:hidden">
      <div className="mb-4">
        <h1 className="text-[17px] font-semibold tracking-tight">{t("settings.title")}</h1>
        <p className="mt-1 text-[12px] text-faint">{t("mobile.settingsHint")}</p>
      </div>
      <div className="grid grid-cols-2 gap-2">
        {ENTRIES.filter((e) => !e.desktop || desktop).map(({ id, label, icon: Icon }) => (
          <button
            key={id}
            onClick={() => setPanel(id)}
            className={cn(
              "flex min-h-[72px] flex-col items-start justify-center gap-2 rounded-xl border border-line bg-surface px-3 py-2.5 text-left transition-colors active:bg-raised",
            )}
          >
            <Icon size={18} className="text-accent" />
            <span className="flex w-full items-center justify-between gap-1 text-[12.5px] font-medium text-fg">
              {t(label)}
              <ChevronRight size={13} className="text-faint" />
            </span>
          </button>
        ))}
      </div>
    </div>
  );
}
