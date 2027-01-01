"use client";

import { useEffect, useLayoutEffect, useRef, useState } from "react";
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
import { WorkgroupPanel } from "@/components/panels/WorkgroupPanel";
import { WorkgroupPanelClose } from "@/components/PanelHost";
import { Sidebar, SidebarSkeleton } from "@/components/Sidebar";
import { Splash } from "@/components/Splash";
import { Toasts } from "@/components/Toasts";
import { TokenGate } from "@/components/TokenGate";
import { TopBar } from "@/components/TopBar";
import { cn } from "@/components/ui";
import { scrubToken } from "@/lib/api";
import { detectLang } from "@/lib/i18n";
import { isDesktopLayout, isDesktopNative, onAmbientResume, onTasksRefresh, onWindowFullscreen, onWorkspaceChanged, restoreMyGoPrefs, syncMyGoPrefs, syncSystemBars } from "@/lib/desktop";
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

// 桌面壁纸：A/B/C 三区独立配置，分别注入图片、色纱透明度和展示位置 CSS 变量。
// 单独成组件而不挂在 MainApp 上：清晰度滑块每动一格都要更新这些变量，若让 MainApp
// 订阅 wallpaper，整棵应用树（侧栏、会话列表、对话面板）会跟着重渲染，拖动就卡。
// 拆出来之后每次只重渲染这一颗返回 null 的小组件，主线程只剩几条 setProperty。
function WallpaperStyle() {
  const wallpaper = useStore((s) => s.wallpaper);
  // 每帧都把三区 9 个变量统统重设一遍太贵：图片是几 MB 的 base64 URL，
  // 重复 setProperty 会让 WebKit 重解析整条 background-image、重绘 ::after，
  // 拖清晰度滑块就掉帧。按字段分开：只有真正变化的那个字段才写 DOM。
  // 初始为空时也必须写一次（用 null 做哨兵），否则新图片永远推不到 DOM。
  const appliedRef = useRef<Record<string, string | null>>({});
  const applied = appliedRef.current;
  useEffect(() => {
    const root = document.documentElement;
    for (const zone of ["a", "b", "c"] as const) {
      const cfg = wallpaper[zone];
      const flag = `wallpaper${zone.toUpperCase()}` as "wallpaperA" | "wallpaperB" | "wallpaperC";
      const imageVar = `--wallpaper-${zone}`;
      const veilVar = `--wallpaper-${zone}-veil`;
      const posVar = `--wallpaper-${zone}-position`;

      // 图片：只有换图/清图时才重写，拖清晰度时绝不动这个大字符串
      const imageValue = cfg.image ? `url("${cfg.image}")` : null;
      if (applied[imageVar] !== imageValue) {
        if (imageValue) root.style.setProperty(imageVar, imageValue);
        else root.style.removeProperty(imageVar);
        applied[imageVar] = imageValue;
        if (imageValue) root.dataset[flag] = "1";
        else delete root.dataset[flag];
      }

      // 清晰度 -> 色纱不透明度 = 1 - 清晰度（100 时全透明，露出原图）。
      // 只写这一个短数字变量，拖滑块时每帧仅此一次 setProperty。
      const veilValue = String(1 - Math.max(0, Math.min(100, cfg.clarity)) / 100);
      if (applied[veilVar] !== veilValue) {
        root.style.setProperty(veilVar, veilValue);
        applied[veilVar] = veilValue;
      }
      // 展示位置：只有拖图位置时才写
      const posValue = `${cfg.position[0]}% ${cfg.position[1]}%`;
      if (applied[posVar] !== posValue) {
        root.style.setProperty(posVar, posValue);
        applied[posVar] = posValue;
      }
    }
  }, [wallpaper, applied]);
  return null;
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
  const sidebarWidth = useStore((s) => s.sidebarWidth);
  const setSidebarWidth = useStore((s) => s.setSidebarWidth);
  const workgroupColWidth = useStore((s) => s.workgroupColWidth);
  const setWorkgroupColWidth = useStore((s) => s.setWorkgroupColWidth);
  const splash = useStore((s) => s.splash);
  const mobileTab = useStore((s) => s.mobileTab);
  // 工作群是唯一一个不走「右侧面板」字面意义的页面：它把 A 区整个换成群内容，
  // C 区留对话框。其余面板仍然是 A 导航 + B 对话 + C 面板。
  const panel = useStore((s) => s.panel);
  const workgroupMode = panel === "workgroup";
  // 桌面壳判定放在 state 里：首帧读不到 __TAURI__，直接写进样式会导致 hydration 对不上。
  // 关闭钮该落在顶栏群列槽位还是页内标题带，就跟着这个值选。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);
  const currentID = useStore((s) => s.currentID);
  const drafting = useStore((s) => s.drafting);
  const setMobileTab = useStore((s) => s.setMobileTab);
  const closeMobileSession = useStore((s) => s.closeMobileSession);
  const [ready, setReady] = useState(false);

  useEffect(() => {
    startSpinDriver();
  }, []);

  useEffect(() => {
    // MyGo 壳换了 sidecar 端口时，WebView 的 localStorage 是新 origin、空的；
    // 先从壳自己的状态文件把品牌标语等偏好回填，再让 syncPrefs 读它们。
    void restoreMyGoPrefs().then((prefs) => {
      if (prefs) {
        if (typeof prefs.tagline === "string" && localStorage.getItem("copher_tagline") === null) {
          localStorage.setItem("copher_tagline", JSON.stringify(prefs.tagline));
        }
        if (typeof prefs.theme === "string" && localStorage.getItem("copher_theme") === null) {
          localStorage.setItem("copher_theme", JSON.stringify(prefs.theme));
        }
      }
      // syncPrefs 与有没有壳无关：标语、主题这些偏好的真值在本地存储里，store 初值
      // 只是 SSR 用的空串/默认值。浏览器里 prefs 为 null（上面 if 直接跳过）也必须
      // 回读一次，否则设置页填过的品牌标语永远回落到默认文案。
      syncPrefs();
    });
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

  // macOS 全屏时交通灯收进隐藏标题栏，顶栏左侧为它们让出的留白就空着了。
  // 壳在进出全屏时发一次事件，这里把状态挂在 <html> 上，由 globals.css 决定留白大小。
  useEffect(() => {
    const off = onWindowFullscreen((full) => {
      if (full) document.documentElement.dataset.windowFullscreen = "1";
      else delete document.documentElement.dataset.windowFullscreen;
    });
    return () => off?.();
  }, []);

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
    // 桌面原生壳与 MyGo 都把标题收进顶栏（Overlay 布局）；浏览器和手机壳保留普通顶部安全区。
    if (isDesktopLayout()) document.documentElement.dataset.desktopNative = "1";
    else delete document.documentElement.dataset.desktopNative;
    document.documentElement.dataset.theme = theme;
    syncSystemBars(theme);
    syncMyGoPrefs({ theme });
  }, [theme]);


  // 顶栏里的 B、C 两个槽位要知道下面两列各多宽，标题才能与自己的左缘对齐。
  // 用 ResizeObserver 把实测宽度写进根节点的 CSS 变量，而不是在 React 里算
  // 「侧栏 260 + 面板 440」——窗口窄、面板全屏、手机布局都会让这个加法失效。
  // 观察的是 B 列自己（section[data-wallpaper-zone="b"]），不是外面那层 flex-1:
  // 面板一出现，那一层宽度没变（1240），是里面的对话列被挤到 800。看外层的宽度
  // 得到的永远是「面板没开时」的数。
  const chatColRef = useRef<HTMLElement | null>(null);
  const panelColRef = useRef<HTMLDivElement | null>(null);
  useLayoutEffect(() => {
    // colRef 在空态 div 与会话 section 之间换节点（ready/currentID/drafting 切换时），
    // 旧节点被 ResizeObserver 观察着却已脱离文档流，--chat-col-w 就不再更新。
    // 这几个值变化时重新 bind 到当前那颗节点。
    const root = document.documentElement;
    // A 区右缘 = 侧栏当前占宽（收起 0）；工作群模式下 A 区在侧栏右侧还并排一列群内容，
    // 所以右缘要再加上群列宽。顶栏那条 A|B 竖线、A 槽灰带、B 槽标题的起点都读这个值，
    // 少算群列宽时它们会停在侧栏右缘（x=sidebarWidth），比下面真正的 A 区右缘左移一整列：
    // 竖线断开错位、群列头顶露出一条 B 区的白、对话标题被 portal 到群列上方。
    const zoneARight = (sidebarOpen ? sidebarWidth : 0) + (workgroupMode ? workgroupColWidth : 0);
    // 顶栏 B 槽位的内距/宽度公式据此把任务标题推到 A 区右缘；收起侧栏时标题随对话
    // 内容一起贴到最左。拖宽拖窄后这个值跟着变，竖线与槽位都不再停在 260px。
    root.style.setProperty("--sidebar-w", `${zoneARight}px`);
    // 顶栏 A 段那块灰带的宽度（globals.css 里 .topbar-zone-a 的 background-size）。
    // 它和 --sidebar-w 分开写：那里是线/槽位的定位依据，这里是铺色的宽度，
    // 曾经没人写这个变量、只剩 260px 兜底，侧栏拖宽后灰带就停在 260，右边露出一截
    // B 区色，顶部与下方侧栏接不上。工作群模式下同样要把群列算进来，
    // 否则群列头顶那一段顶栏是 B 区的白，和下面群列的 A 区色对不上。
    root.style.setProperty("--c-zone-a-w", `${zoneARight}px`);
    // 侧栏列单独一份宽度（不含工作群模式的群列）：收起/展开任务栏那颗按钮要停在
    // 侧栏这一列的中线，而不是「侧栏 + 群列」整条 A 区的中线 —— 否则一进 Bot群工作
    // 群列把 --c-zone-a-w 撑宽，按钮就滑到群列头顶，压住群列标题。
    root.style.setProperty("--sidebar-col-w", `${sidebarOpen ? sidebarWidth : 0}px`);
    // 群列宽写进 root：顶栏给群列留的那颗标题槽位按它定位（TopBar 的 topbar-group-slot）。
    root.style.setProperty("--workgroup-col-w", `${workgroupColWidth}px`);
    // 工作群模式标记：globals.css 里补顶栏与对话框之间那道横线要用到。
    if (workgroupMode) root.setAttribute("data-workgroup", "");
    else root.removeAttribute("data-workgroup");
    if (sidebarOpen) root.removeAttribute("data-sidebar-closed");
    else root.setAttribute("data-sidebar-closed", "");
    const bind = (el: HTMLElement | null, name: string) => {
      if (!el) {
        return () => {};
      }
      let last = -1;
      const write = () => {
        const w = Math.round(el.getBoundingClientRect().width);
        if (w === last) return;
        last = w;
        root.style.setProperty(name, `${w}px`);
        // 顶栏要在这个值到位之后才把槽位切成定宽，否则首帧会先按「剩余宽度」画一次。
        if (name === "--chat-col-w") useStore.getState().bumpChatColTick();
        // C 区真正占宽时才有 B|C 分割线；面板关闭时宽度归零，去掉顶栏那条孤立边线。
        if (name === "--panel-col-w") {
          if (w > 1) root.setAttribute("data-panel-open", "");
          else root.removeAttribute("data-panel-open");
        }
      };

      write();
      const ro = new ResizeObserver(write);
      ro.observe(el);
      return () => ro.disconnect();
    };
    const a = bind(chatColRef.current, "--chat-col-w");
    // 工作群模式下 C 区那一列（panelColRef 挂着的 div）整块不渲染，面板列宽度必须
    // 当场归零：不归零的话 --panel-col-w 与 data-panel-open 会留着上一个面板的值，
    // 顶栏 C 槽位于是仍按旧宽度画那条 B|C 竖线，直到切回普通面板为止。
    if (workgroupMode) {
      root.style.setProperty("--panel-col-w", "0px");
      root.removeAttribute("data-panel-open");
      return () => {
        a();
      };
    }
    const b = bind(panelColRef.current, "--panel-col-w");
    return () => {
      a();
      b();
    };
  }, [ready, sidebarOpen, sidebarWidth, workgroupColWidth, currentID, drafting, workgroupMode]);

  // A 列的宽度下限只能用一侧定边来算，下面三处共用一个拖动状态。
  const sidebarDrag = useRef<{ startX: number; startW: number } | null>(null);
  const groupLeftDrag = useRef<{ startX: number; startW: number; startSidebarW: number } | null>(null);
  const groupRightDrag = useRef<{ startX: number; startW: number } | null>(null);
  const [sidebarDragging, setSidebarDragging] = useState(false);
  const [groupDragging, setGroupDragging] = useState(false);
  // 三条把手都让本列/本条竖线高亮：拖动中任意一条都是「正在调布局」。
  const anyDragging = sidebarDragging || groupDragging;
  const endSidebarResize = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!sidebarDrag.current) return;
    sidebarDrag.current = null;
    setSidebarDragging(false);
    const el = e.currentTarget as HTMLElement;
    if (el.hasPointerCapture(e.pointerId)) el.releasePointerCapture(e.pointerId);
  };
  const endGroupResize = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!groupLeftDrag.current && !groupRightDrag.current) return;
    groupLeftDrag.current = null;
    groupRightDrag.current = null;
    setGroupDragging(false);
    const el = e.currentTarget as HTMLElement;
    if (el.hasPointerCapture(e.pointerId)) el.releasePointerCapture(e.pointerId);
  };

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
      <WallpaperStyle />
      <TopBar />

      <main className="relative flex min-h-0 flex-1">
        {/* 桌面侧栏：窄屏隐藏，由底部导航承担会话入口 */}
        {ready ? (
          <div
            data-wallpaper-zone="a"
            className={cn(
              // A 区面板本身半透明（DeepSeek 首页那条侧栏的做法），底色由 .zone-a-glass 给；
              // 玻璃层必须挂在这个容器上，Backdrop 才能滤到它背后的页面根。
              // wallpapered 不能丢：globals.css 的壁纸规则命中 [data-wallpaper-zone="a"].wallpapered，
              // 少这一颗 class，配了 A 区壁纸时整列什么都不画（34988bc 重构时曾把它漏掉）。
              "wallpapered zone-a-glass hidden h-full shrink-0 md:relative md:block md:overflow-hidden",
              // 拖拽时去掉 width 过渡：侧栏宽度逐帧跟手，灰带（--c-zone-a-w）也逐帧同步；
              // 否则侧栏宽度有 150ms 过渡而灰带立即到位，顶部背景会跟侧栏错开一段。
              !sidebarDragging && !groupDragging && "md:transition-[width]",
              // 工作群模式下 A 区还承载群列，不受侧栏收起影响。
              workgroupMode ? "md:block" : sidebarOpen && "md:block",
              !workgroupMode && !sidebarOpen && "md:invisible md:w-0 md:border-r-0",
            )}
            // 宽度走内联 style 而不是 w-[260px]：这是拖拽时要逐帧改的那个值。
            // 收起时这里直接给 0 —— mdl:w-0 那条 utility 不带 !important，压不住内联。
            // 工作群模式在侧栏右侧并排放一列群内容，所以总宽 = 侧栏宽 + 群列宽，
            // 且侧栏在群模式下始终保留（用户要一边看导航一边编排群）。
            style={{
              width: workgroupMode
                ? (sidebarOpen ? sidebarWidth : 0) + workgroupColWidth
                : sidebarOpen ? sidebarWidth : 0,
            }}
          >
            <div className="flex h-full min-h-0">
              <div className="h-full shrink-0" style={{ width: sidebarOpen ? sidebarWidth : 0, overflow: "hidden" }}>
                <Sidebar />
              </div>
              {workgroupMode ? (
                <div className="h-full min-h-0 shrink-0 border-l border-line" style={{ width: workgroupColWidth }}>
                  <WorkgroupPanel zone="a" />
                </div>
              ) : null}
            </div>
            {/* 右边缘的拖动把手：一条按在 border 上的窄缝，不占内容宽度。
                群模式下它拖的是群列宽 —— 也就是「Bot群工作与 C 区之间」那道缝。
                它与左侧那道缝都放在 A 区容器外面（见 main 下那两颗），原因见那里。 */}
          </div>
        ) : (
          <div
            data-wallpaper-zone="a"
            className={cn(
              "wallpapered zone-a-glass hidden h-full shrink-0 md:block md:overflow-hidden md:transition-[width]",
              !sidebarOpen && "md:w-0 md:border-r-0",
            )}
            style={{ width: sidebarOpen ? sidebarWidth : 0 }}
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
          {/* 群任务模式下 C 区只有对话框：那颗「关掉面板」的钮原本长在 PanelHost 的
              标题带上，面板一让位，用户在 C 区就找不到出路了（只能回 A 区再点一次菜单）。
              这里把它补回来：桌面壳送进顶栏 C 区槽位，浏览器壳在对话框上方独占
              一条同高的标题带——那条带与对话框是上下两层，所以外头要一层纵向容器。 */}
          <div className={cn("flex h-full min-h-0 min-w-0 flex-1", workgroupMode && "flex-col")}>
            {workgroupMode && !desktop ? <WorkgroupPanelClose /> : null}
            <ChatPanel ready={ready} colRef={chatColRef} />
            {/* 工作群模式下 C 区就是对话框本身，右侧面板让位；其余面板保持 A/B/C 三区。 */}
            {workgroupMode ? null : (
              <div ref={panelColRef} className="hidden h-full min-h-0 md:block">
                <PanelHost />
              </div>
            )}
          </div>
        </div>

        {/* 两条拖宽把手钉在 main 上，而不是钉在 A 区里：A 区容器是 md:overflow-hidden，
            把手若挂进去，它自己的 top-0 会被裁到 main 的起点（顶栏下沿），于是完全落在
            顶栏那条 z-20、横贯整行的 <header> 之下 —— 顶上那四十来像素就永远按不到，
            这正是「鼠标切到 Bot群工作后 A/B/C 顶部拖不动」的由来。
            钉在 main 上以后 top-0 就是真正的零刻度，整条把手从顶栏下沿一直通到底，
            B 区顶部、C 区顶部落到把手上的那几像素也随之可拖（main 是 relative，
            不占 A/B/C 的布局宽度）。
            pointer-events-none 只在窄屏生效：把手本身 md:block，外层是给手机留的透明边界。 */}
        <div className="pointer-events-none absolute inset-0 z-20 hidden md:block">
          {/* 侧栏与群列的分界线。按在右缘（而不是被子元素吃掉）上，宽度变化才与下方群列的起点同步。 */}
          {workgroupMode ? (
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label={sidebarOpen ? "调整侧栏与群列宽度" : "展开侧栏"}
              onPointerDown={(e) => {
                if (!sidebarOpen) return;
                e.preventDefault();
                (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
                groupLeftDrag.current = { startX: e.clientX, startW: workgroupColWidth, startSidebarW: sidebarWidth };
                setGroupDragging(true);
              }}
              onPointerMove={(e) => {
                const d = groupLeftDrag.current;
                if (!d) return;
                // 这条缝右边是群列、左边是侧栏，指针右移就是把群列拉宽、侧栏收窄。
                // 两边同时改，A 区总宽（侧栏+群列）几乎不动，C 区不被推走。
                const dx = e.clientX - d.startX;
                setWorkgroupColWidth(d.startW + dx);
                setSidebarWidth(d.startSidebarW - dx);
              }}
              onPointerUp={endGroupResize}
              onPointerCancel={endGroupResize}
              className={cn(
                "pointer-events-auto absolute z-20 hidden w-2 cursor-col-resize touch-none md:block",
                "top-0 h-full",
                groupDragging && "bg-accent-soft",
              )}
              style={{ left: (sidebarOpen ? sidebarWidth : 0) - 4 }}
            />
          ) : null}
          {/* A 区右缘。群模式下它拖的是群列宽 —— 也就是「Bot群工作与 C 区之间」那道缝。 */}
          {sidebarOpen || workgroupMode ? (
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="调整侧栏宽度"
              onPointerDown={(e) => {
                e.preventDefault();
                (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
                if (workgroupMode) {
                  groupRightDrag.current = { startX: e.clientX, startW: workgroupColWidth };
                  setGroupDragging(true);
                } else {
                  sidebarDrag.current = { startX: e.clientX, startW: sidebarWidth };
                  setSidebarDragging(true);
                }
              }}
              onPointerMove={(e) => {
                if (workgroupMode) {
                  const d = groupRightDrag.current;
                  if (!d) return;
                  // 向右拖 → 群列变宽，C 区右移；与左侧那道缝同向。
                  setWorkgroupColWidth(d.startW + (e.clientX - d.startX));
                  return;
                }
                const d = sidebarDrag.current;
                if (!d) return;
                // 向右拖（clientX 变大）→ 侧栏变宽，与 C 区「向左拉宽」是同一个直觉：
                // 把手跟着指针走。
                setSidebarWidth(d.startW + (e.clientX - d.startX));
              }}
              onPointerUp={workgroupMode ? endGroupResize : endSidebarResize}
              onPointerCancel={workgroupMode ? endGroupResize : endSidebarResize}
              className={cn(
                "pointer-events-auto absolute z-20 hidden w-2 cursor-col-resize touch-none md:block",
                "top-0 h-full",
                anyDragging && "bg-accent-soft",
              )}
              style={{ left: (sidebarOpen ? sidebarWidth : 0) + (workgroupMode ? workgroupColWidth : 0) - 4 }}
            />
          ) : null}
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
