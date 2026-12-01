"use client";

import { useEffect, useLayoutEffect, useState } from "react";
import { ArrowLeft } from "lucide-react";
import { Ambient } from "@/components/Ambient";
import { AmbientTasks } from "@/components/AmbientTasks";
import { WakeBar } from "@/components/WakeBar";
import { NotchNotice } from "@/components/NotchNotice";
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
import { detectLang } from "@/lib/i18n";
import { isDesktopNative, onAmbientResume, onTasksRefresh, onWorkspaceChanged, syncSystemBars } from "@/lib/desktop";
import { startSpinDriver } from "@/lib/spin";
import { useStore } from "@/store/useStore";

export default function Home() {
  const [ambientPage] = useState(() => {
    if (typeof window === "undefined") return null;
    const v = new URL(location.href).searchParams.get("ambient");
    // 兼容旧壳直接把窗口 label（ambient-tasks）拼进 URL 的版本。
    const page = v === "ambient-tasks" ? "tasks" : v;
    return page === "wake" || page === "notifier" || page === "tasks" ? page : null;
  });

  // 唤醒窗 / 通知窗 / 任务中心：透明 webview 里只有轻量组件，绝不渲染主界面。
  //
  // 关键：浮窗不能挂载 MainApp。唤醒窗是预热后永久隐藏地活着的，如果它跑主应用
  // 逻辑，boot() 会拉全部会话、建一条会话 SSE 长连接、启动 4s/6s 轮询和 spin
  // rAF 驱动 —— 这些空闲 WinView 在后台持续抢 CPU。用户切回主窗口查看历史会话
  // 时，几个 WebView 各自处理事件和轮询，页面就卡、消息迟迟加载不出来。
  // 浮窗只需要 api.ts 在模块加载时从 URL fragment 收下的 token，别的一点不要。
  if (ambientPage)
    return (
      <div className="h-dvh w-screen overflow-hidden bg-transparent">
        <AmbientLocale />
        {ambientPage === "wake" ? <WakeBar /> : ambientPage === "tasks" ? <AmbientTasks /> : <NotchNotice />}
      </div>
    );

  return <MainApp />;
}

// 浮窗不跑 syncPrefs（那会把整轮 boot 拉起来），但语言偏好必须补上：
// 英文环境下的唤醒条 / 刘海通知也要说英文。
// 用 layout effect 在首帧绘制前改，用户看不到中文闪一下。
function AmbientLocale() {
  useLayoutEffect(() => {
    // React 水合会移除启动脚本写入、但 JSX 未声明的 data-ambient；布局阶段补回，避免圆角外透出主题底色。
    document.documentElement.dataset.ambient = "1";
    const lang = detectLang();
    if (useStore.getState().lang !== lang) useStore.setState({ lang });
    document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
    return () => {
      delete document.documentElement.dataset.ambient;
    };
  }, []);
  return null;
}

// 只有主窗口才挂载：所有副作用（boot/SSE/轮询/spin）都留在这里，浮窗碰不到。
function MainApp() {
  const boot = useStore((s) => s.boot);
  const reloadWorkspace = useStore((s) => s.reloadWorkspace);
  const resumeSession = useStore((s) => s.resumeSession);
  const refreshSessionsAll = useStore((s) => s.refreshSessionsAll);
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
  const wallpaper = useStore((s) => s.wallpaper);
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

  // 唤醒模式收起主窗口时 WKWebView 不触发 visibilitychange，SSE 静默死掉、恢复后
  // 骨架屏卡住。壳在 show_main / restore 恢复主窗口时发 ambient://resume，这里接住
  // 并对当前会话做一次完整自愈（重拉消息 + 重连流 + 撤骨架），比只靠前台自愈兜底可靠。
  useEffect(() => {
    const off = onAmbientResume(() => {
      void resumeSession();
    });
    return () => off?.();
  }, [resumeSession]);

  // 唤醒窗与主窗口不共享 store；任务创建或结束时用壳事件补一次即时列表刷新。
  useEffect(() => {
    const off = onTasksRefresh(() => void refreshSessionsAll());
    return () => off?.();
  }, [refreshSessionsAll]);

  // 手机端审批实时推送由 store 内部的移动端 SSE 长连接统一处理：收到
  // permission.requested 即刷新待审批清单与等待状态，无需在页面层再挂监听。
  // FCM 注册仍在 connectRemote 内作为海外可用时的推送兜底，失败不影响 SSE。


  useEffect(() => {
    document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
  }, [lang]);

  useEffect(() => {
    // 只有桌面原生壳会切到 Overlay 标题栏；浏览器和手机壳保留普通顶部安全区。
    if (isDesktopNative()) document.documentElement.dataset.desktopNative = "1";
    else delete document.documentElement.dataset.desktopNative;
    document.documentElement.dataset.theme = theme;
    syncSystemBars(theme);
  }, [theme]);

  // 桌面壁纸：A/B/C 三区独立配置，分别注入图片、色纱透明度和展示位置 CSS 变量。
  useEffect(() => {
    const root = document.documentElement;
    const cleanup: string[] = [];
    for (const zone of ["a", "b", "c"] as const) {
      const cfg = wallpaper[zone];
      const flag = `wallpaper${zone.toUpperCase()}` as "wallpaperA" | "wallpaperB" | "wallpaperC";
      const imageVar = `--wallpaper-${zone}`;
      const veilVar = `--wallpaper-${zone}-veil`;
      const posVar = `--wallpaper-${zone}-position`;
      if (cfg.image) {
        root.style.setProperty(imageVar, `url("${cfg.image}")`);
        root.dataset[flag] = "1";
        cleanup.push(imageVar);
      } else {
        root.style.removeProperty(imageVar);
        delete root.dataset[flag];
      }
      // 色纱不透明度 = 1 - 清晰度；清晰度 100 时色纱全透明（原图）。
      root.style.setProperty(veilVar, String(1 - Math.max(0, Math.min(100, cfg.clarity)) / 100));
      root.style.setProperty(posVar, `${cfg.position[0]}% ${cfg.position[1]}%`);
      cleanup.push(veilVar, posVar);
    }
    return () => {
      for (const key of cleanup) root.style.removeProperty(key);
      delete root.dataset.wallpaperA;
      delete root.dataset.wallpaperB;
      delete root.dataset.wallpaperC;
    };
  }, [wallpaper]);

  // 手机端是否在看某条会话的对话（或新建任务的草稿输入框）：只有 tasks 页且有会话
  // 打开、或在草稿态时，ChatPanel 才在移动布局里露出来；其余情况（待办首页、
  // 任务列表）由移动组件占主区。
  const mobileInSession = mobileTab === "tasks" && (!!currentID || drafting) && ready && authed;

  // 静态壳在服务端的初值是未认证；boot 完成前只渲染开屏，避免水合或开屏提前结束时闪出连接配置。
  if (ready && (needsToken || !authed)) {
    return (
      <div className="h-dvh overflow-hidden bg-canvas">
        <TokenGate />
        {splash ? <Splash /> : null}
      </div>
    );
  }

  return (
    <div className="flex h-dvh flex-col overflow-hidden bg-canvas">
      <TopBar />

      <main className="flex min-h-0 flex-1">
        {/* 桌面侧栏：窄屏隐藏，由底部导航承担会话入口 */}
        {ready ? (
          <div
            data-wallpaper-zone="a"
            className={cn(
              "wallpapered hidden h-full w-[260px] shrink-0 border-r border-line bg-surface/60 md:relative md:block md:overflow-hidden md:transition-[width]",
              sidebarOpen && "md:block",
              !sidebarOpen && "md:invisible md:w-0 md:border-r-0",
            )}
          >
            <Sidebar />
          </div>
        ) : (
          <div
            data-wallpaper-zone="a"
            className={cn(
              "wallpapered hidden h-full w-[260px] shrink-0 border-r border-line bg-surface/60 md:block md:overflow-hidden",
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

      <Ambient />
      <FormDialog />
      <ImageLightbox />
      <Toasts />
      {splash ? <Splash /> : null}
    </div>
  );
}
