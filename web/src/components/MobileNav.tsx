"use client";

import { ListChecks, MessageSquare, Settings } from "lucide-react";
import { useStore } from "@/store/useStore";
import { cn, Spin } from "@/components/ui";

// 手机端底部导航：在「待办」（跨会话审批首页）与「任务」（会话列表/对话）之间切换。
// 仅在窄屏下渲染，桌面端不出现。
export function MobileNav() {
  const t = useStore((s) => s.t);
  const mobileTab = useStore((s) => s.mobileTab);
  const setMobileTab = useStore((s) => s.setMobileTab);
  const mobilePermissions = useStore((s) => s.mobilePermissions);
  const awaitingCount = mobilePermissions.length;

  const tabs = [
    {
      id: "home" as const,
      icon: ListChecks,
      label: t("mobile.navHome"),
      badge: awaitingCount,
      running: false,
    },
    {
      id: "tasks" as const,
      icon: MessageSquare,
      label: t("mobile.navTasks"),
      badge: 0,
      // 任务图标保持静止：执行态由列表里的条目和顶栏提示表达，底部图标不再转。
      running: false,
    },
    {
      id: "settings" as const,
      icon: Settings,
      label: t("mobile.navSettings"),
      badge: 0,
      running: false,
    },
  ];

  return (
    <nav className="flex shrink-0 items-center border-t border-line bg-surface/95 px-2 pb-[env(safe-area-inset-bottom)] pt-1.5 backdrop-blur md:hidden">
      {tabs.map((tab) => {
        const active = mobileTab === tab.id;
        const Icon = tab.icon;
        return (
          <button
            key={tab.id}
            onClick={() => setMobileTab(tab.id)}
            className={cn(
              "relative flex flex-1 flex-col items-center gap-0.5 rounded-lg py-1.5 transition-colors",
              active ? "text-accent" : "text-faint",
            )}
          >
            <span className="relative">
              {tab.running ? (
                <Spin className={active ? "text-accent" : "text-faint"}><Icon size={20} /></Spin>
              ) : (
                <Icon size={20} />
              )}
              {tab.badge > 0 ? (
                <span className="absolute -right-2 -top-2 flex h-4 min-w-4 items-center justify-center rounded-full bg-warn px-1 text-[9px] font-bold text-warn-fg">
                  {tab.badge}
                </span>
              ) : null}
            </span>
            <span className="text-[10px] font-medium">{tab.label}</span>
          </button>
        );
      })}
    </nav>
  );
}
