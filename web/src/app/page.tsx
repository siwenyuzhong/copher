"use client";

import { useEffect, useState } from "react";
import { PanelLeft } from "lucide-react";
import { ChatPanel } from "@/components/ChatPanel";
import { FormDialog } from "@/components/Approvals";
import { PanelHost } from "@/components/PanelHost";
import { Sidebar, SidebarSkeleton } from "@/components/Sidebar";
import { Toasts } from "@/components/Toasts";
import { TokenGate } from "@/components/TokenGate";
import { TopBar } from "@/components/TopBar";
import { cn } from "@/components/ui";
import { scrubToken } from "@/lib/api";
import { onWorkspaceChanged } from "@/lib/desktop";
import { useStore } from "@/store/useStore";

export default function Home() {
  const boot = useStore((s) => s.boot);
  const reloadWorkspace = useStore((s) => s.reloadWorkspace);
  const syncPrefs = useStore((s) => s.syncPrefs);
  const authed = useStore((s) => s.authed);
  const needsToken = useStore((s) => s.needsToken);
  const lang = useStore((s) => s.lang);
  const theme = useStore((s) => s.theme);
  const sidebarOpen = useStore((s) => s.sidebarOpen);
  const [ready, setReady] = useState(false);
  const [navOpen, setNavOpen] = useState(false);

  useEffect(() => {
    syncPrefs();
    // 地址里的 token 只在模块初始化时被 api.ts 收进 localStorage，抹掉地址栏要等
    // hydration 之后：更早的 replaceState 会被 Next 的路由还原
    const url = new URL(location.href);
    if (scrubToken(url)) history.replaceState(null, "", url.toString());
    void boot().finally(() => setReady(true));
  }, [boot, syncPrefs]);

  // 壳换好工作目录后不再导航本页（那会白一下、侧栏重头来一遍，输入框里的正文也没了），
  // 改成发这个事件让本页自己重新取数据。ready 一关，侧栏换成骨架、主区先保持空列：
  // 用户看到的是"内容刷新"，不是"页面重载"。浏览器里收不到事件，注册直接跳过。
  useEffect(() => {
    const off = onWorkspaceChanged(() => {
      setReady(false);
      void reloadWorkspace().finally(() => setReady(true));
    });
    return () => off?.();
  }, [reloadWorkspace]);

  useEffect(() => {
    document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
  }, [lang]);

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);

  if (needsToken) return <TokenGate />;

  return (
    <div className="flex h-dvh flex-col overflow-hidden bg-canvas">
      <TopBar />

      <main className="flex min-h-0 flex-1">
        {ready ? (
          <div
            className={cn(
              "z-40 h-full w-[260px] shrink-0 border-r border-line bg-surface/60 md:relative md:block md:overflow-hidden md:transition-[width]",
              !navOpen && "hidden",
              navOpen && "anim-slide fixed inset-y-0 left-0 top-11 shadow-pop",
              // 桌面收起走宽度而不是 display：窄屏那套 hidden/md:block 已经占了显隐，
              // 两条规则再叠上去就是互相覆盖不定的了。invisible 是为了收起后列表里的
              // 按钮不再被 Tab 到
              !sidebarOpen && "md:invisible md:w-0 md:border-r-0",
            )}
          >
            <Sidebar />
          </div>
        ) : (
          <div
            className={cn(
              "hidden h-full w-[260px] shrink-0 border-r border-line bg-surface/60 md:block md:overflow-hidden",
              !sidebarOpen && "md:w-0 md:border-r-0",
            )}
          >
            <SidebarSkeleton />
          </div>
        )}

        {ready && authed ? (
          <button
            onClick={() => setNavOpen((v) => !v)}
            className="fixed bottom-5 left-4 z-50 flex h-9 w-9 items-center justify-center rounded-full border border-line bg-surface text-muted shadow-pop md:hidden"
            aria-label="sessions"
          >
            <PanelLeft size={15} />
          </button>
        ) : null}

        <ChatPanel ready={ready} />
        <PanelHost />
      </main>

      <FormDialog />
      <Toasts />
    </div>
  );
}
