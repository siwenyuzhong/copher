"use client";

import { useEffect, useState } from "react";
import { ArrowLeft } from "lucide-react";
import { ChatPanel } from "@/components/ChatPanel";
import { FormDialog } from "@/components/Approvals";
import { ImageLightbox } from "@/components/ImageLightbox";
import { MobileHome } from "@/components/MobileHome";
import { MobileNav } from "@/components/MobileNav";
import { MobileSessionList } from "@/components/MobileSessionList";
import { MobileSettings } from "@/components/MobileSettings";
import { PanelHost } from "@/components/PanelHost";
import { Sidebar, SidebarSkeleton } from "@/components/Sidebar";
import { Splash } from "@/components/Splash";
import { Toasts } from "@/components/Toasts";
import { TokenGate } from "@/components/TokenGate";
import { TopBar } from "@/components/TopBar";
import { cn } from "@/components/ui";
import { scrubToken } from "@/lib/api";
import { onWorkspaceChanged } from "@/lib/desktop";
import { startSpinDriver } from "@/lib/spin";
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
  const splash = useStore((s) => s.splash);
  const mobileTab = useStore((s) => s.mobileTab);
  const currentID = useStore((s) => s.currentID);
  const drafting = useStore((s) => s.drafting);
  const setMobileTab = useStore((s) => s.setMobileTab);
  const closeMobileSession = useStore((s) => s.closeMobileSession);
  const [ready, setReady] = useState(false);

  useEffect(() => {
    startSpinDriver();
  }, []);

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

  // 手机端审批实时推送由 store 内部的移动端 SSE 长连接统一处理：收到
  // permission.requested 即刷新待审批清单与等待状态，无需在页面层再挂监听。
  // FCM 注册仍在 connectRemote 内作为海外可用时的推送兜底，失败不影响 SSE。


  useEffect(() => {
    document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
  }, [lang]);

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);

  if (needsToken)
    return (
      <>
        {splash ? <Splash /> : null}
        <TokenGate />
      </>
    );

  // 手机端是否在看某条会话的对话（或新建任务的草稿输入框）：只有 tasks 页且有会话
  // 打开、或在草稿态时，ChatPanel 才在移动布局里露出来；其余情况（待办首页、任务
  // 列表）由移动组件占主区。
  const mobileInSession = mobileTab === "tasks" && (!!currentID || drafting) && ready && authed;

  return (
    <div className="flex h-dvh flex-col overflow-hidden bg-canvas">
      <TopBar />

      <main className="flex min-h-0 flex-1">
        {/* 桌面侧栏：窄屏隐藏，由底部导航承担会话入口 */}
        {ready ? (
          <div
            className={cn(
              "hidden h-full w-[260px] shrink-0 border-r border-line bg-surface/60 md:relative md:block md:overflow-hidden md:transition-[width]",
              sidebarOpen && "md:block",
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

        {/* 移动内容区：待办首页 或 会话列表。仅窄屏可见，桌面隐藏。
            正在看某条会话的对话时，这块让位给 ChatPanel。 */}
        <div
          className={cn(
            "min-w-0 flex-1 md:hidden",
            (mobileInSession || mobileTab === "settings") && "hidden",
          )}
        >
          {mobileTab === "home" ? (
            <MobileHome ready={ready} />
          ) : (
            <MobileSessionList />
          )}
        </div>

        {/* 手机端设置页：顶部栏那批面板入口在窄屏收进底部「设置」tab，全屏渲染面板。 */}
        {mobileTab === "settings" ? (
          <div className="min-w-0 flex-1 md:hidden">
            <MobileSettings />
          </div>
        ) : null}

        {/* ChatPanel + 右侧面板。桌面始终可见；移动端仅在看某条会话时露出，
            且 PanelHost 在窄屏不渲染（面板是为桌面宽屏设计的）。移动端看会话时，
            顶部浮一个返回按钮回到会话列表。 */}
        <div
          className={cn(
            "relative flex min-w-0 flex-1",
            !mobileInSession && "hidden md:flex",
          )}
        >
          {mobileInSession ? (
            <button
              onClick={() => closeMobileSession()}
              className="absolute left-3 top-11 z-50 flex h-9 items-center gap-1 rounded-full border border-line bg-surface/90 px-3 text-[12px] font-medium text-fg shadow-pop backdrop-blur md:hidden"
              aria-label="back"
            >
              <ArrowLeft size={14} />
              {/* 点返回只关会话、回到列表，不切到待办——用户刚在看的那条任务还在手边 */}
            </button>
          ) : null}
          <ChatPanel ready={ready} />
          <div className="hidden h-full min-h-0 md:block">
            <PanelHost />
          </div>
        </div>
      </main>

      {/* 手机端底部导航：待办 / 任务。桌面隐藏。 */}
      <MobileNav />

      <FormDialog />
      <ImageLightbox />
      <Toasts />
      {splash ? <Splash /> : null}
    </div>
  );
}
