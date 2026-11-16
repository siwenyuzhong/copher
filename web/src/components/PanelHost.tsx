"use client";

import { X } from "lucide-react";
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
import type { Key } from "@/lib/i18n";
import { useStore, type Panel } from "@/store/useStore";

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
  settings: "settings.title",
  chain: "chain.title",
  preview: "preview.title",
  welcome: "nav.welcome",
};

function Body({ panel }: { panel: Exclude<Panel, null> }) {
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
    case "settings":
      return <SettingsPanel />;
    case "chain":
      return <ChainPanel />;
    case "preview":
      return <PreviewPanel />;
    case "welcome":
      return <WelcomePanel />;
  }
}

export function PanelHost() {
  const t = useStore((s) => s.t);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);

  if (!panel) return null;

  return (
    <aside className="anim-slide flex w-[440px] shrink-0 flex-col border-l border-line bg-surface/80">
      <div className="flex h-10 shrink-0 items-center gap-2 border-b border-line px-3.5">
        <span className="text-[13px] font-medium">{t(TITLES[panel])}</span>
        <button
          onClick={() => setPanel(null)}
          className="ml-auto rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
          title={t("panel.close")}
        >
          <X size={14} />
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto p-3.5">
        <Body panel={panel} />
      </div>
    </aside>
  );
}
