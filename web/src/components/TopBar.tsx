"use client";

import { useCallback, useEffect, useState } from "react";
import { Bot, ListChecks, Maximize2, Minimize2, PanelLeftClose, PanelLeftOpen, X } from "lucide-react";
import { cn } from "./ui";
import { useStore } from "@/store/useStore";
import { isDesktop, isDesktopLayout } from "@/lib/desktop";

// 顶栏。功能区入口全部搬进 Sidebar 的「更多」之后，顶栏右边那一排（含开合功能区的
// 「任务」图标）整排撤掉：同一份入口只留一处。
//
// 这一条只有一行，从左到右是：
//   A 区 —— 交通灯（系统画的）+ 收起/展开任务栏；
//   B 区 —— 当前会话标题与状态（ChatPanel portal 进来）；
//   C 区 —— 功能面板标题与它自己的按钮（PanelHost portal 进来）。
// B、C 两块各自 portal 到下面两颗槽位里，这样窗口顶部真的只剩一行，B 区与 C 区
// 都不再自己占一条 40px 的标题带。槽位的宽度跟着下面那一列走，所以标题自然对齐。
export function TopBar() {
  const t = useStore((s) => s.t);
  const sidebarOpen = useStore((s) => s.sidebarOpen);
  const setSidebarOpen = useStore((s) => s.setSidebarOpen);
  const setPanel = useStore((s) => s.setPanel);
  const welcomePersistent = useStore((s) => s.welcomePersistent);
  const permissions = useStore((s) => s.permissions);
  const panelSlot = useStore((s) => s.topbarSlots.panel);
  // 工作群模式下 A 区右端多出一列群内容，它的标题也上提到顶栏（见下面那颗槽位）。
  const workgroupMode = useStore((s) => s.panel === "workgroup");
  // 桌面壳判定放在 state 里：服务端预渲染时读不到 __TAURI__，两边首帧不一样会让
  // hydration 对不上。挂载后再定，槽位随之出现。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopLayout()), []);
  // 浏览器里给一颗全屏开关：整页进/出全屏（Fullscreen API）。桌面壳的窗口全屏是系统
  // 那套，手机壳没有这块屏幕可退，两边都不画。事件监听是为了在用户按 Esc / F11 退出
  // 全屏时把图标状态跟回来，不至于还显示着「退出全屏」。
  const [browser, setBrowser] = useState(false);
  const [fullscreen, setFullscreen] = useState(false);
  useEffect(() => {
    setBrowser(!isDesktop());
    const sync = () => setFullscreen(Boolean(document.fullscreenElement));
    sync();
    document.addEventListener("fullscreenchange", sync);
    return () => document.removeEventListener("fullscreenchange", sync);
  }, []);
  const toggleFullscreen = useCallback(() => {
    try {
      if (document.fullscreenElement) void document.exitFullscreen();
      else void document.documentElement.requestFullscreen();
    } catch {
      /* 浏览器不允许（缺手势或嵌在 iframe 里）时什么都不做，不弹错 */
    }
  }, []);
  // 槽位的 ref 必须稳定：写成 inline 箭头函数时，TopBar 每渲染一次就是新函数，
  // React 会先拿 null 调旧 ref、再拿元素调新 ref。setTopbarSlot 一更新 store，
  // portal 进来的标题在那一瞬看到 slot=null 就卸载，标题只剩状态标签。
  // 缩放窗口 → ResizeObserver → bumpChatColTick → TopBar 重渲染，正好踩中这条路径。
  const setChatSlot = useCallback((el: HTMLDivElement | null) => {
    useStore.getState().setTopbarSlot("chat", el);
  }, []);
  const setPanelSlot = useCallback((el: HTMLDivElement | null) => {
    useStore.getState().setTopbarSlot("panel", el);
  }, []);

  return (
    // 这一条是文档流里的顶栏，不是浮在内容之上的浮层：背后只有纯色画布，模糊等于把
    // 纯色再糊一遍，看不出差别，却让 WebKit 为每帧去取背景快照。长会话切换时那一下
    // 卡顿与随之而来的「先模糊后清晰」就是它带来的，桌面端不需要它。
    <header data-wallpaper-zone="a" data-tauri-drag-region className="wallpapered topbar-safe topbar-zone-a relative z-20 flex min-h-11 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 pt-[env(safe-area-inset-top)]">
      {/* B、C 两区壁纸的「底片」：顶栏是一整条、只挂在 A 区壁纸上，B/C 两列的壁纸
          于是各铺一张按本列宽度裁剪的底片压在顶栏底色上（z-index:-1 在底色之上、
          内容之下，见 globals.css .topbar-b-wallpaper/.topbar-c-wallpaper）。
          没配壁纸时这两张底片没有背景，什么都不画，主题色照旧由顶栏自己铺。 */}
      <div aria-hidden data-wallpaper-zone="b" className="wallpapered topbar-b-wallpaper" />
      <div aria-hidden data-wallpaper-zone="c" className="wallpapered topbar-c-wallpaper" />

      {/* 会话栏收起只在桌面宽度有意义：窄屏下它本来就是浮层，由左下角那个按钮管着。
          桌面原生壳里它留在 A 区，紧跟在交通灯后面（macOS 的窗口按钮在左上角，收起
          侧栏是同一种「窗口怎么摆」的操作，放一起才顺手）；下面的槽位从它后面接过去。 */}
      <button
        onClick={() => setSidebarOpen(!sidebarOpen)}
        className="topbar-sidebar-toggle shrink-0 rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg"
        aria-label={t("nav.toggleSidebar")}
        title={t("nav.toggleSidebar")}
      >
        {sidebarOpen ? <PanelLeftClose size={15} /> : <PanelLeftOpen size={15} />}
      </button>

      {/* 浏览器与手机壳没有这两个槽位：它们仍是各自面板里的标题行，这里只放产品名，
          把两边剩下的宽度吃掉，免得右侧留一片看不到东西的空白。 */}
      {desktop ? null : (
        <div className="topbar-brand flex min-w-0 flex-1 items-center gap-2">
          <img src="/icon.svg" alt="Copher" className="h-6 w-6 shrink-0 rounded-[6px]" />
          <span className="text-[14px] font-semibold tracking-tight"><span className="brand-aide">Copher Aide</span><span className="brand-pure">Copher <span className="pure-gold">Pure</span></span></span>
        </div>
      )}

      {/* 工作群模式的群列槽位：群列标题从列内整条 40px 的标题带上提到这里，和 B 区的
          会话标题站在同一水平线上，群列内容于是从顶栏下沿直接开始（用户要的「把
          Bot工作群 移到顶部显示」）。位置与宽度都在 globals.css 的 .topbar-group-slot
          里按 --sidebar-w / --workgroup-col-w 写：槽位左缘 = A 区右缘 - 群列宽，
          顶栏那条灰带于是正好铺过群列头顶，与下面群列的 A 区色连成一片。 */}
      {desktop && workgroupMode ? (
        // 这颗槽位是绝对定位、盖在顶栏上的，它自己不带 data-tauri-drag-region 就
        // 会把底下顶栏的拖动区整块遮掉——工作群模式一下窗口就拖不动了。属性必须
        // 挂在这颗元素上（Tauri 只认事件命中的那个元素，子元素同样会挡住）。
        <div data-tauri-drag-region className="topbar-group-slot relative z-10 flex items-center gap-2">
          {/* 整条槽位都是拖动区。Tauri 的 isDragRegion 遍历 composedPath 时遇到
              BUTTON 这类可点元素就停住（CLICKABLE_TAGS），所以右端那颗关闭钮即使
              落在拖动区里也能收到点击——属性挂父层反而保住了按钮。 */}
          <Bot size={15} className="shrink-0 text-accent" />
          <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-fg">{t("nav.workgroup")}</span>
          {/* 「关掉这个面板」那颗钮。工作群模式把 C 区让给了对话框，PanelHost 不渲染，
              钮也就跟着消失，用户切进来找不到出路。放在群列槽位右端：它就在 C 区旁边，
              宽度归群列，不会被顶栏的弹性分配挤走。 */}
          <button
            onClick={() => setPanel(welcomePersistent ? "welcome" : null)}
            className="shrink-0 rounded-lg p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
            title={t("panel.close")}
            aria-label={t("panel.close")}
          >
            <X size={14} />
          </button>
        </div>
      ) : null}

      {/* B 区槽位：宽度就在 globals.css 的 .topbar-chat-slot 里按下面那列写进
          --chat-col-w 的宽度算，这里不再下发 inline width —— inline style 上的宽度
          会盖掉样式表里那条带内距的 calc()，右侧于是差出一截，标题长的时候状态
          标签就贴到 C 区边线上去了。C 区开着时 B 列被挤窄，这个值随之变小，不用
          在这一层重算一遍侧栏 260 + 面板 440 的加减。 */}
      {/* 两颗槽位都带 relative z-10：两者在 CSS 里都是绝对定位（见 globals.css），壁纸
          底片是 z-index:0 的同层兄弟，不给层级的话标题会被那张底片压在下面。 */}
      <div ref={setChatSlot} className="topbar-chat-slot relative z-10 flex min-w-0 flex-none items-center gap-2" />
      {/* C 区槽位：面板开着才有内容，宽度就是面板那一列。 */}
      <div
        ref={setPanelSlot}
        // 槽位宽度就是面板那一列宽，左内距同 14px（见 .topbar-panel-slot）：C 区标题
        // 的起点与面板自己的 px-3.5 对齐，B 区标题在同一条水平线的对话列起点上。
        style={{ width: "var(--panel-col-w, 0px)" }}
        className={cn("topbar-panel-slot relative z-10 flex shrink-0 items-center gap-2", panelSlot ? "" : "hidden")}
      />

      {/* 顶栏放不下的时候，最不该被压掉的是 A 区那三颗：交通灯、收起栏、B 区标题都
          靠 flex 分宽。C 区槽位排到它们后面自然被挤出这一行，不跟着收缩，省下这一截
          给标题与状态标签，B 区在窄窗口里也不会把「运行中」截成半边。 */}
      <span className="min-w-0 flex-1" aria-hidden />

      {browser ? (
        <button
          data-browser-fullscreen
          onClick={toggleFullscreen}
          className="shrink-0 rounded-lg p-1.5 text-faint transition-colors hover:bg-raised hover:text-fg"
          aria-label={fullscreen ? t("preview.exitFullscreen") : t("preview.fullscreen")}
          title={fullscreen ? t("preview.exitFullscreen") : t("preview.fullscreen")}
        >
          {fullscreen ? <Minimize2 size={15} /> : <Maximize2 size={15} />}
        </button>
      ) : null}

      {permissions.length ? (
        <span className="flex shrink-0 items-center gap-1 rounded-md border border-warn/40 bg-err-soft px-1.5 py-0.5 text-[10.5px] text-warn">
          <ListChecks size={11} />
          {t("permission.pending", { n: permissions.length })}
        </span>
      ) : null}
    </header>
  );
}
