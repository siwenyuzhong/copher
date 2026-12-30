// Tauri 壳（桌面 + 手机）与浏览器的差异只在这里收敛：浏览器里全部是 no-op。
//
// 用 window.__TAURI__ 的全局 invoke 而不是 @tauri-apps/* 包：这份 UI 同时服务
// 浏览器，为一个只有壳里才会走到的调用往打包产物里塞依赖不值得；壳侧
// tauri.conf.json 已开 withGlobalTauri，插件的命令名与权限由 capabilities 约束。
//
// 注意区分两个概念：isDesktop() 只问「是不是 Tauri 壳」，手机 App 也是壳；
// isDesktopNative() 才是「桌面原生」，唤醒模式/流水线等桌面专属功能用它守卫。

function invoke(): (<T>(cmd: string, args?: Record<string, unknown>) => Promise<T>) | null {
  const tauri = (window as any).__TAURI__;
  return typeof tauri?.core?.invoke === "function" ? tauri.core.invoke : null;
}

// MyGo 壳通过 window.mygo.call 暴露绑定的 Go 方法；浏览器与 Tauri 壳里没有这个对象。
// 只在目录选择这类两端都实现了的能力上用它，避免让 MyGo 误以为自己支持所有 Tauri 命令。
function mygoCall(): (<T>(method: string, ...args: unknown[]) => Promise<T>) | null {
  const mygo = (window as any).mygo;
  return typeof mygo?.call === "function"
    ? (method, ...args) => mygo.call(method, ...args)
    : null;
}

// 唤醒模式在 Tauri 里是一组 invoke 命令，在 MyGo 里是一组 Shell 方法。这里把
// 同一个语义收敛成一次调用：调用点不需要知道当前是哪套壳，也不会在 MyGo 里
// 静默变成 no-op。
function ambientCall<T>(cmd: string, args?: Record<string, unknown>): Promise<T> | null {
  const mygo = mygoCall();
  if (mygo) {
    switch (cmd) {
      case "ambient_collapse":
        return mygo<T>("Shell.AmbientCollapse", args ?? {});
      case "ambient_restore":
        return mygo<T>("Shell.AmbientRestore");
      case "ambient_hide":
        return mygo<T>("Shell.AmbientHide");
      case "ambient_set_mode":
        return mygo<T>("Shell.AmbientSetMode", args ?? {});
      case "ambient_get_mode":
        return mygo<T>("Shell.AmbientGetMode");
      case "ambient_close":
        return mygo<T>("Shell.AmbientClose", args ?? {});
      case "ambient_wake_view":
        return mygo<T>("Shell.AmbientWakeView", args ?? {});
      case "ambient_open_tasks":
        return mygo<T>("Shell.AmbientOpenTasks");
    }
  }
  const call = invoke();
  return call ? call<T>(cmd, args) : null;
}

// 两端事件订阅的同一入口：MyGo 用 window.mygo.on，Tauri 用 event.listen。
// 名字与 Go 侧 mygo.NewEvent 保持一致（ambient://wake 等）。
function shellEvent(name: string, cb: (payload: unknown) => void): (() => void) | null {
  const mygo = (window as any).mygo;
  if (typeof mygo?.on === "function") {
    const off = mygo.on(name, (payload: unknown) => cb(payload));
    return typeof off === "function" ? (off as () => void) : () => {};
  }
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen(name, (e: any) => cb(e?.payload))
    .then((dispose: () => void) => {
      if (disposed) dispose();
      else unlisten = dispose;
    })
    .catch(() => {});
  return () => {
    disposed = true;
    unlisten?.();
  };
}

export function isMyGoShell(): boolean {
  if (typeof window === "undefined") return false;
  return mygoCall() !== null || document.documentElement.dataset.mygo === "1";
}

// MyGo 壳把品牌标语等偏好镜像到自己的状态文件：WebView 的 localStorage 属于
// http://127.0.0.1:<port>，更新 App 或端口被占时换了端口就等于换了 origin，旧偏好会全丢。
// 这里在偏好变化时同步给壳，并在页面启动时按需要回填当前 origin 的 localStorage。
export function syncMyGoPrefs(prefs: Record<string, string>): void {
  void mygoCall()?.("Shell.SyncPrefs", prefs).catch(() => {});
}

// 模型图标映射也走同一套镜像：更新 App 后 WebView 换了 origin，localStorage
// 里的 copher_model_icons 会整个消失，配置过的图标全退回默认。壳把这份映射
// 复制到自己的状态文件，新 origin 启动时由 restorePrefsJS 回填。
export function syncModelIcons(prefs: Record<string, string>): void {
  void mygoCall()?.("Shell.SyncModelIcons", prefs).catch(() => {});
}

export async function restoreMyGoPrefs(): Promise<Record<string, string> | null> {
  const mygo = mygoCall();
  if (!mygo) return null;
  try {
    const prefs = await mygo<Record<string, string>>("Shell.StoredPrefs");
    return prefs && typeof prefs === "object" ? prefs : null;
  } catch {
    return null;
  }
}

// 侧栏「新任务」只需要一个原生目录框：Tauri 与 MyGo 都能给，浏览器不能。
export function canPickWorkspaceDir(): boolean {
  return isDesktop() || isMyGoShell();
}

// 在任意 Tauri 壳里（桌面 + 手机）。只用于「壳能力」本身：通知、文件保存、外链、
// FCM 这类两端都有的原生桥。要区分桌面/手机的功能不要用这个 —— 手机壳也是壳。
export function isDesktop(): boolean {
  return typeof window !== "undefined" && invoke() !== null;
}

// 真正的「桌面原生」：在桌面壳里（Tauri 桌面，或 MyGo 桌面壳），且不是手机。唤醒模式、
// 流水线自动弹出、壁纸、终端入口、「欢迎页面常驻」这类只在桌面壳有效的功能用它做守卫，
// 避免在手机壳（远程客户端）里显示点了没反应的按钮。
//
// MyGo 壳没有 window.__TAURI__，但同样是桌面原生：它有自己的窗口、sidecar 和设置
// （见 desktop/mygo）。只认 isDesktop() 会让 MyGo 版把「终端」入口、「欢迎页面常驻」
// 和「壁纸」这几项整个藏掉 —— 设置页看起来就像少了几节。
//
// 手机判据取两个信号，任一命中即视为手机：
//   1. Android 壳注入的 JS 桥 CopherSystemBars（configure-android.mjs 里 addJavascriptInterface），
//      桌面壳与浏览器都没有；
//   2. WebView 的 UA 含 Android / iPhone / iPad，给 iOS 壳和自定义 UA 做兜底。
// 两个信号都不依赖 Tauri 版本，也不需要改壳端代码。
export function isMobileShell(): boolean {
  if (typeof window === "undefined") return false;
  if ((window as any).CopherSystemBars) return true;
  const ua = typeof navigator !== "undefined" ? navigator.userAgent : "";
  return /Android|iPhone|iPad|iPod/i.test(ua);
}

export function isDesktopNative(): boolean {
  return (isDesktop() || isMyGoShell()) && !isMobileShell();
}

// 「顶栏布局」判据：Tauri 原生桌面与 MyGo 桌面都把 B/C 标题收进顶栏，和 A 区
// 收起按钮落在同一水平；浏览器与手机壳保留各自面板里的标题带。
// 它与 isDesktopNative() 同义（两者都已包含 MyGo 桌面壳），保留这个名字是因为
// 布局与能力两处调用点的语义不同，读代码的人不该被混在一起。
export function isDesktopLayout(): boolean {
  return isDesktopNative();
}

export function syncSystemBars(theme: string): void {
  if (typeof window === "undefined") return;
  const bridge = (window as any).CopherSystemBars;
  if (typeof bridge?.setTheme === "function") bridge.setTheme(theme);
  void invoke()?.("set_window_theme_color", { theme });
  // MyGo 的 loading 页是 about:blank，读不到主站 localStorage，由壳自己记一份主题。
  void mygoCall()?.("Shell.SyncTheme", theme).catch(() => {});
}

let permission: Promise<boolean> | null = null;

// macOS 第一次发通知会弹系统授权框，所以只问一次并把结果记住。
function granted(call: NonNullable<ReturnType<typeof invoke>>): Promise<boolean> {
  if (permission === null) {
    permission = (async () => {
      try {
        if (await call("plugin:notification|is_permission_granted")) return true;
        return (await call("plugin:notification|request_permission")) === "granted";
      } catch {
        return false;
      }
    })();
  }
  return permission;
}

export async function notify(title: string, body: string): Promise<void> {
  const call = invoke();
  if (!call) return;
  try {
    if (!(await granted(call))) return;
    await call("plugin:notification|notify", { options: { title, body } });
  } catch {
    // 通知失败不该打扰一轮任务的收尾。
  }
}

// 让壳换一个工作目录：命令会弹原生目录选择器并在新目录上重启 sidecar。壳起来后会发
// workspace-changed 事件通知本页重新取数据，所以这个 promise 通常不会落地（页面不重载了），
// 也不用等它。
export function chooseWorkspace(): Promise<void> {
  const call = invoke();
  if (!call) return Promise.reject(new Error("not running in the desktop shell"));
  return call("choose_workspace");
}

// 弹原生目录选择器，选中的目录只当侧栏里的一个分类，不动 sidecar 的工作区。
//
// 走的是「命令 + 事件」而不是一个直接返回路径的 invoke：页面加载在
// http://127.0.0.1:<port> 这个远端 origin 上，壳只放行 capabilities 里点名的命令，
// 而给远端页面开一条读本机路径的通道不划算。Rust 那边自己弹框，结果从
// workspace_picker_event 发回来；取消视为 null，调用方安静收场。
// 壳侧结果的一条：`dir` 是选中的目录，取消时两者都空。
type PickResult = { dir: string | null; error?: string };

// 一次点击的结果标记。事件和轮询兜底文件都带着它回来，页面只认领自己的那一条：
// 临时文件里的上一次选择，哪怕清空慢了一步，也冒充不了这次的结果。
function newPickRequest(): string {
  try {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") return crypto.randomUUID();
  } catch {
    // 非安全上下文里 randomUUID 不存在，走下面的兜底即可。
  }
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

// 把任何形状的目录值收成一个真目录：空串、非字符串、以及历史的 "cancelled" 都回 null，
// 绝不让非字符串往下传 —— 调用方会对它 trim()。
function dirOf(value: unknown): string | null {
  if (typeof value !== "string") return null;
  const dir = value.trim();
  return dir === "" || dir === "cancelled" ? null : dir;
}

function errorOf(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const msg = value.trim();
  return msg === "" ? undefined : msg;
}

// 壳侧的载荷（当前版本）：{request, dir, error}。request 不匹配就是别人的结果，
// 一律不认领 —— 否则上一次选择残留在文件里会让这次点开一条别的目录。
function fromEnvelope(payload: unknown, request: string): PickResult | null {
  if (!payload || typeof payload !== "object") return null;
  const map = payload as Record<string, unknown>;
  if (typeof map.request !== "string" || map.request !== request) return null;
  const dir = dirOf(map.dir);
  if (dir) return { dir };
  return { dir: null, error: errorOf(map.error) ?? "cancelled" };
}

// 把事件/文件名下的各种历史形状收成一条结果。旧壳没有 request，形状是 serde 的
// `{"Ok": "<路径>"}` / `{"Err": "cancelled"}`；更早的还发过 `{kind, message}`。
function parsePickPayload(payload: unknown, request: string): PickResult | null {
  const own = fromEnvelope(payload, request);
  if (own) return own;
  if (typeof payload === "string") {
    const dir = dirOf(payload);
    return dir ? { dir } : payload.trim().toLowerCase() === "cancelled" ? { dir: null } : null;
  }
  if (payload && typeof payload === "object") {
    const map = payload as Record<string, unknown>;
    const dir = dirOf(map.Ok) ?? (map.kind === "Ok" ? dirOf(map.message) : null);
    if (dir) return { dir };
    if ("Err" in map || map.kind === "Err") return { dir: null };
  }
  return null;
}

// 轮询兜底的响应：content 是壳写进临时文件的那一条（现在的版本是上面的 JSON，
// 旧壳直接写路径），mtime 让没有 request 的旧格式也能按"这是不是这次写的"认领。
function parsePickFile(body: unknown, request: string, started: number): PickResult | null {
  const map = (body && typeof body === "object" ? body : {}) as { content?: unknown; mtime?: unknown };
  const content = typeof map.content === "string" ? map.content.trim() : "";
  if (!content) return null;
  if (content.startsWith("{")) {
    try {
      return fromEnvelope(JSON.parse(content), request);
    } catch {
      return null;
    }
  }
  // 旧壳只在选中时写文件（取消不写），所以路径本身就是"选了"的意思；时间兜住
  // 上一次选择残留在文件里的那一份。
  const mtime = Number(map.mtime);
  if (!Number.isFinite(mtime) || mtime < started - 1500) return null;
  const dir = dirOf(content);
  return dir ? { dir } : null;
}

// 原生目录框是阻塞的，连点两下会弹两个框，第二个的取消又会把第一个的真实结果盖掉。
// 同一时刻只允许一个。
let picking = false;

export function pickFolder(): Promise<string | null> {
  // MyGo 壳的 Shell.PickWorkspace 直接返回选中的目录（取消返回空串），走的是
  // window.mygo.call，不依赖 Tauri 的命令/事件通道。
  const mygo = mygoCall();
  if (mygo) {
    if (picking) return Promise.resolve(null);
    picking = true;
    return mygo<string>("Shell.PickWorkspace")
      .then((dir) => dirOf(dir))
      .catch((e: unknown) => {
        const msg = typeof e === "string" ? e : ((e as Error)?.message ?? "");
        if (msg === "cancelled") return null;
        throw e;
      })
      .finally(() => {
        picking = false;
      });
  }
  const tauri = (window as any).__TAURI__;
  const call = invoke();
  const listen = tauri?.event?.listen;
  if (!call || typeof listen !== "function") return Promise.resolve(null);
  if (picking) return Promise.resolve(null);
  picking = true;
  const request = newPickRequest();
  const started = Date.now();
  return new Promise<string | null>((resolve, reject) => {
    let unlisten: (() => void) | null = null;
    let poll: ReturnType<typeof setInterval> | null = null;
    let done = false;
    const stopPoll = () => {
      if (poll) clearInterval(poll);
      poll = null;
    };
    const finish = (value: string | null, err?: unknown) => {
      if (done) return;
      done = true;
      picking = false;
      stopPoll();
      unlisten?.();
      if (err !== undefined) reject(err);
      else resolve(value);
    };
    // 一条结果到手：取消安静收场，真错误交给调用方 toast —— 不能像以前那样把
    // 认不出来的载荷当成取消吞掉，那正是"选了目录没反应"的来源。
    const settle = (r: PickResult) => {
      if (r.dir) finish(r.dir);
      else if (r.error && r.error !== "cancelled") finish(null, new Error(r.error));
      else finish(null);
    };
    // 有些桌面壳版本 emit 到不了远端 origin（页面停在 127.0.0.1:<port>），事件 listener
    // 会一直沉默。Rust 侧同时把结果写到临时文件，后端只暴露那个固定文件给这个页面
    // 轮询；两边只要有一个通道到得了，添加工作区就不会「点了没反应」。
    void listen("workspace_picker_event", (e: { payload: unknown }) => {
      const r = parsePickPayload(e?.payload, request);
      // 认不出来 / 不是这次点击的结果：继续等事件或轮询，别停下。
      if (r) settle(r);
    }).then((off: () => void) => {
      unlisten = off;
      if (done) {
        off();
        return;
      }
      // 监听器就绪之前的取消事件会丢，所以先等 listen 返回再发命令。命令本身被拒
      // （壳不认识这条、权限没给）也要让 promise 落地，否则调用方永远等下去。
      void call("show_workspace_picker", { request }).catch((e: unknown) => {
        const msg = typeof e === "string" ? e : ((e as Error)?.message ?? "");
        if (msg === "cancelled") finish(null);
        else finish(null, e);
      });
      poll = setInterval(async () => {
        try {
          const { api } = await import("@/lib/api");
          const body = await api<{ content?: unknown; mtime?: unknown }>("/api/fs/pick-result");
          const r = parsePickFile(body, request, started);
          if (r) settle(r);
        } catch {
          // 读不到就继续等事件或下一轮；原生对话框本身是阻塞的，多等一两秒不影响体验。
        }
      }, 400);
    }).catch((e: unknown) => {
      const msg = typeof e === "string" ? e : ((e as Error)?.message ?? "");
      if (msg === "cancelled") finish(null);
      else finish(null, e);
    });
  });
}

// 更新装好后重启整个应用：sidecar 的二进制已被替换，但跑着的进程还是旧 inode，
// 只有壳重启才会拉起新版本。浏览器里没有壳，调用方应改为提示手动重启服务。
export function relaunch(): Promise<void> {
  const call = invoke();
  if (call) return call("restart_app");
  const mygo = mygoCall();
  if (!mygo) return Promise.reject(new Error("not running in the desktop shell"));
  return mygo("Shell.Relaunch");
}

// 设置页「添加壁纸」：壳弹原生图片选择器并把图片读成 data URL 返回。
// 用户取消时壳回 Err("cancelled")，这里吞掉并返回 null，调用方安静收场。
export async function chooseWallpaper(): Promise<string | null> {
  const call = invoke();
  if (call) {
    try {
      return await call<string>("choose_wallpaper");
    } catch (e) {
      const msg = typeof e === "string" ? e : ((e as Error)?.message ?? "");
      if (msg === "cancelled") return null;
      throw e;
    }
  }
  // MyGo 壳：桌面版设置页的「壁纸」在 MyGo 里也要能选图。
  const mygo = mygoCall();
  if (!mygo) return null;
  if (picking) return null;
  picking = true;
  try {
    const data = await mygo<string>("Shell.ChooseWallpaper");
    return data || null;
  } finally {
    picking = false;
  }
}

// 壳在同源换好了工作目录：不发这个事件，页面就得靠整页导航才知道后端换了，那一下白屏正是
// 用户抱怨的"闪"。浏览器里没有壳，返回 null 让调用方跳过注册。
export function onWorkspaceChanged(cb: (dir: string) => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("copher://workspace-changed", (e: any) => cb(String(e?.payload ?? "")))
    .then((dispose: () => void) => {
      // 注册完成前页面已经卸载的话，把手里这份监听立刻退掉：它会一直攥着 cb 的闭包。
      if (disposed) dispose();
      else unlisten = dispose;
    })
    .catch(() => {});
  return () => {
    disposed = true;
    unlisten?.();
  };
}

// 壳在主窗口进出全屏时发的事件。macOS 全屏会把交通灯收进隐藏的标题栏，
// 顶栏左侧那条为它们让出的 78px 留白就变成一片空白，得跟着收回。
// 同样只在状态真的翻转时由壳发一次，不是每帧尺寸变化都发。
export function onWindowFullscreen(cb: (full: boolean) => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("copher://window-fullscreen", (e: any) => cb(Boolean(e?.payload)))
    .then((dispose: () => void) => {
      if (disposed) dispose();
      else unlisten = dispose;
    })
    .catch(() => {});
  return () => {
    disposed = true;
    unlisten?.();
  };
}

// 壳把主窗口从唤醒模式/托盘恢复回来时发的事件。WKWebView 的 visibilitychange
// 在 window.hide()/show() 之间不可靠，所以恢复靠这个显式信号触发数据自愈，
// 而不是等前台自愈兜底。浏览器里没有壳，返回 null 让调用方跳过注册。
export function onAmbientResume(cb: () => void): (() => void) | null {
  return shellEvent("ambient://resume", () => cb());
}

// 回合详情的导出要真落到磁盘上：webview 装的是远程页面（http://127.0.0.1:<port>），
// <a download> 在这里不可靠，所以由壳弹原生「另存为」并写文件。浏览器里没有壳，
// 退回锚点下载，交给下载管理器。
export async function saveTextFile(content: string, name: string): Promise<void> {
  const call = invoke();
  if (call) {
    try {
      await call("save_text_file", { content, name });
      return;
    } catch (e) {
      // 自定义命令的 Err(String) 到 JS 侧是字符串本身（不是 Error），取消报的就是
      // "cancelled"：静默收场，别把它当失败再弹一次锚点下载。
      const msg = typeof e === "string" ? e : ((e as Error)?.message ?? "");
      if (msg === "cancelled") return;
      // 壳没这条命令（旧版本）或写失败：退回锚点下载兜底，至少内容不丢。
    }
  }
  const blob = new Blob([content], { type: "text/markdown;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 5000);
}

// 在新标签页打开文件：壳里的 webview 不会为 target=_blank 开出新窗口（那要创建 webview
// 的权限，而且应用里再开一个窗口也不是用户想要的），所以交给系统默认浏览器。
export async function openExternal(url: string): Promise<void> {
  const call = invoke();
  if (call) {
    try {
      await call("plugin:shell|open", { path: url });
      return;
    } catch {
      // 权限或 URL scope 没放行：退回让窗口自己开，别把按钮变成死的
    }
  }
  window.open(url, "_blank", "noopener,noreferrer");
}

// 用系统默认程序打开一个本机文件（右键树中文件跳转）。壳的 shell 插件 open 命令
// 走系统 open，对文件路径与 URL 一视同仁；权限 shell:default 已放行。浏览器里没有壳，
// 没有系统默认程序这一说，静默返回让调用方收场。
export async function openFile(path: string): Promise<void> {
  const call = invoke();
  if (!call) return;
  try {
    await call("plugin:shell|open", { path });
  } catch {
    // 权限或路径没放行：树里这一项打不开，不必打断整个面板
  }
}

// 预览的全屏要占满整个应用窗口，而不是网页里的一块矩形，所以进壳要一次窗口级全屏。
// 浏览器里没有壳，退回 DOM 全屏；两边都失败时覆盖层本身仍然铺满视口。
export async function setWindowFullscreen(on: boolean): Promise<void> {
  const call = invoke();
  if (call) {
    try {
      await call("set_window_fullscreen", { on });
      return;
    } catch {
      // 壳没这条命令（旧版本）或窗口已经没了：按浏览器处理，别让按钮失灵。
    }
  }
  try {
    if (on) {
      if (!document.fullscreenElement) await document.documentElement.requestFullscreen();
    } else if (document.fullscreenElement) {
      await document.exitFullscreen();
    }
  } catch {
    // 某些浏览器拒绝在非用户手势里全屏
  }
}

// FCM：手机端壳里取注册 token，并监听推送事件。桌面端与浏览器里全部 no-op——
// 桌面端没有 FCM，调用方应先 isDesktop() 再走这里；取不到 token 返回 null。
export async function getFcmToken(): Promise<string | null> {
  const call = invoke();
  if (!call) return null;
  try {
    const res = await call<{ token: string }>("plugin:fcm|getToken");
    return res?.token || null;
  } catch {
    return null;
  }
}

// 监听 FCM 推送事件，回调拿到 { title, body, ...data }。不在壳里或注册失败时
// 返回 null，调用方据此跳过。返回的清理函数用于卸载时退订。
export function onFcmMessage(cb: (msg: { title: string; body: string; data?: Record<string, string> }) => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("fcm-message", (e: any) => {
    const payload = e?.payload || {};
    cb({ title: String(payload.title ?? ""), body: String(payload.body ?? ""), data: payload });
  })
    .then((dispose: () => void) => {
      if (disposed) dispose();
      else unlisten = dispose;
    })
    .catch(() => {});
  return () => {
    disposed = true;
    unlisten?.();
  };
}

// ---- 唤醒模式 ----

export type AmbientMode = "wake";
export type AmbientSettings = { wake: boolean; wake_hotkey: string | null };

// 把主窗口收成灵感球，由壳负责置顶 / 任务栏。
export function ambientCollapse(mode: AmbientMode): Promise<void> {
  return ambientCall<void>("ambient_collapse", { mode }) ?? Promise.resolve();
}

// 恢复普通窗口尺寸与焦点。
export function ambientRestore(): Promise<void> {
  return ambientCall<void>("ambient_restore") ?? Promise.resolve();
}

// 收起动画播完后彻底隐身到托盘。
export function ambientHide(): Promise<void> {
  return ambientCall<void>("ambient_hide") ?? Promise.resolve();
}

// 写入模式开关 / 唤醒快捷键，返回最新的壳设置。
export function ambientSetMode(
  mode: AmbientMode,
  enabled: boolean,
  hotkey?: string
): Promise<AmbientSettings> {
  return ambientCall<AmbientSettings>("ambient_set_mode", { mode, enabled, hotkey: hotkey ?? null })
    ?? Promise.resolve({ wake: false, wake_hotkey: null });
}

export function ambientGetMode(): Promise<AmbientSettings | null> {
  return ambientCall<AmbientSettings>("ambient_get_mode") ?? Promise.resolve(null);
}

// 壳把窗口收成灵感球 / 恢复普通窗口时发来的事件，页面据此切换动画。
export function onAmbientForm(cb: (form: "orb" | "full") => void): (() => void) | null {
  return shellEvent("ambient://form", (payload) => cb(String(payload) === "orb" ? "orb" : "full"));
}

export function ambientClose(label: "wake" | "notifier" | "ambient-tasks"): Promise<void> {
  return ambientCall<void>("ambient_close", { label }) ?? Promise.resolve();
}

// 唤醒条在输入态与任务报告态之间切换原生窗口尺寸。
export function ambientWakeView(expanded: boolean): Promise<void> {
  return ambientCall<void>("ambient_wake_view", { expanded }) ?? Promise.resolve();
}

// 从刘海通知点进任务中心：复用同一个浮窗，壳每次会让它重新拉列表。
export function ambientOpenTasks(): Promise<void> {
  return ambientCall<void>("ambient_open_tasks") ?? Promise.resolve();
}

export function onTasksRefresh(cb: () => void): (() => void) | null {
  return shellEvent("ambient://tasks", () => cb());
}

export function signalTasksRefresh(): void {
  const mygo = mygoCall();
  if (mygo) {
    void mygo("Shell.AmbientTasksChanged").catch(() => {});
    return;
  }
  const emit = (window as any).__TAURI__?.event?.emit;
  if (typeof emit !== "function") return;
  void emit("ambient://tasks", "refresh").catch(() => {});
}

export function signalTaskDeleted(taskID: string): void {
  const mygo = mygoCall();
  if (mygo) {
    void mygo("Shell.AmbientTaskDeleted", taskID).catch(() => {});
    return;
  }
  const emit = (window as any).__TAURI__?.event?.emit;
  if (typeof emit !== "function") return;
  void emit("ambient://task-deleted", taskID).catch(() => {});
}

export function onAmbientNotice(cb: (payload: { title?: string; body?: string }) => void): (() => void) | null {
  return shellEvent("ambient://notice", (payload) => cb((payload ?? {}) as { title?: string; body?: string }));
}

export function onAmbientWake(cb: () => void): (() => void) | null {
  return shellEvent("ambient://wake", () => cb());
}

export function onWakeWatchdog(cb: () => void): (() => void) | null {
  return shellEvent("ambient://watchdog", () => cb());
}

