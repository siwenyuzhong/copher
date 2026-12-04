"use client";

import {
  FolderTree,
  GitBranch,
  Globe,
  Plug,
  ScrollText,
  Server,
  Sparkles,
  SquareTerminal,
  Workflow,
  Wrench,
} from "lucide-react";
// 侧栏 icon 列的类型放在这里而不是某个组件文件里：这份清单是入口的唯一来源，
// 类型跟着清单走，别处引用它也不至于为了一个类型把整个组件图拉进来。
export type IconType = React.ComponentType<{ size?: number; className?: string }>;
import type { Key } from "@/lib/i18n";
import type { Panel } from "@/store/useStore";

// A 区「更多」弹窗里的面板入口，也就是原来 C 区顶栏那一排的清单 —— 入口整体搬到
// 侧栏之后，顶栏不再重复一份，这里是唯一的一份。
// desktop: true 的入口只在桌面壳里出现 —— 终端那条路由服务端默认不注册，只有桌面壳
// 会带 -terminals 起服务；执行流水线那套动效也只为桌面版的等待而做。
// 判据用 isDesktopNative()：手机壳同样有 __TAURI__，但那是远程客户端，没有这套动效。
export const PANELS: { id: Panel; icon: IconType; label: Key; desktop?: boolean }[] = [
  { id: "skills", icon: Sparkles, label: "nav.skills" },
  { id: "tools", icon: Wrench, label: "nav.tools" },
  { id: "mcp", icon: Plug, label: "nav.mcp" },
  { id: "audit", icon: ScrollText, label: "nav.audit" },
  { id: "files", icon: FolderTree, label: "nav.files" },
  { id: "vcs", icon: GitBranch, label: "nav.vcs" },
  { id: "terminal", icon: SquareTerminal, label: "nav.terminal", desktop: true },
  { id: "browser", icon: Globe, label: "nav.browser" },
  { id: "remote", icon: Server, label: "nav.remote" },
  { id: "flow", icon: Workflow, label: "flow.title", desktop: true },
];
