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

// 在任意 Tauri 壳里（桌面 + 手机）。只用于「壳能力」本身：通知、文件保存、外链、
// FCM 这类两端都有的原生桥。要区分桌面/手机的功能不要用这个 —— 手机壳也是壳。
export function isDesktop(): boolean {
  return typeof window !== "undefined" && invoke() !== null;
}

// 真正的「桌面原生」：在 Tauri 壳里，且不是手机。唤醒模式、流水线自动弹出这类
// 只操作桌面窗口/托盘/sidecar 的功能用它做守卫，避免在手机壳里显示点了没反应的按钮。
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
  return isDesktop() && !isMobileShell();
}

export function syncSystemBars(theme: string): void {
  if (typeof window === "undefined") return;
  const bridge = (window as any).CopherSystemBars;
  if (typeof bridge?.setTheme === "function") bridge.setTheme(theme);
  void invoke()?.("set_window_theme_color", { theme });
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
// 壳侧 workspace_picker_event 的载荷：成功是目录字符串，取消/出错是 Err。
// 用 unknown 收：这个值来自壳的 IPC，编译期看不见，运行时要接受任何形状。
type PickerPayload = unknown;

// 把事件载荷收成一个真目录：取消（"cancelled" / {kind:"Err"}）、读不到、空串都回
// null，绝不让非字符串往下传 —— 调用方会对它 trim()。
export function pickedDir(payload: PickerPayload): string | null {
  if (typeof payload === "string") {
    const dir = payload.trim();
    return dir === "" || dir === "cancelled" ? null : dir;
  }
  if (payload && typeof payload === "object" && (payload as { kind?: string }).kind === "Ok") {
    const message = (payload as { message?: unknown }).message;
    return typeof message === "string" && message.trim() !== "" ? message.trim() : null;
  }
  return null;
}

export function pickFolder(): Promise<string | null> {
  const tauri = (window as any).__TAURI__;
  const call = invoke();
  const listen = tauri?.event?.listen;
  if (!call || typeof listen !== "function") return Promise.resolve(null);
  return new Promise<string | null>((resolve, reject) => {
    let unlisten: (() => void) | null = null;
    let done = false;
    const finish = (value: string | null, err?: unknown) => {
      if (done) return;
      done = true;
      unlisten?.();
      if (err !== undefined) reject(err);
      else resolve(value);
    };
    // 有些桌面壳版本 emit 到不了远端 origin（页面停在 127.0.0.1:<port>），事件 listener
    // 会一直沉默。Rust 侧同时把选中目录写到临时文件，后端只暴露那个固定文件给这个页面
    // 轮询；两边只要有一个通道到得了，添加工作区就不会「点了没反应」。
    let poll: ReturnType<typeof setInterval> | null = null;
    const stopPoll = () => {
      if (poll) clearInterval(poll);
      poll = null;
    };
    // 壳侧发的是 Result<String, String>，取消与出错都走 Err。Tauri 把 Err 变成
    // `{ kind: "Err", message }` 这个对象交到 listener 手里 —— 旧代码只认字符串
    // "cancelled"，于是取消时把一个对象当目录往下传，addWorkspace 里 dir.trim()
    // 直接抛 TypeError。两种形状都在这里收成「路径字符串或 null」。
    void listen("workspace_picker_event", (e: { payload: unknown }) => {
      stopPoll();
      finish(pickedDir(e?.payload));
    }).then((off: () => void) => {
      unlisten = off;
      // 监听器就绪之前的取消事件会丢，所以先等 listen 返回再发命令。
      const started = Date.now();
      void call("show_workspace_picker");
      poll = setInterval(async () => {
        try {
          const { api } = await import("@/lib/api");
          const body = await api<{ content?: unknown }>("/api/fs/pick-result");
          const dir = pickedDir(typeof body.content === "string" ? body.content : null);
          if (dir && Date.now() - started < 60000) {
            stopPoll();
            finish(dir);
          }
        } catch {
          // 读不到就继续等事件或下一轮；原生对话框本身是阻塞的，多等一两秒不影响体验。
        }
      }, 500);
    }).catch((e: unknown) => {
      stopPoll();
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
  if (!call) return Promise.reject(new Error("not running in the desktop shell"));
  return call("restart_app");
}

// 设置页「添加壁纸」：壳弹原生图片选择器并把图片读成 data URL 返回。
// 用户取消时壳回 Err("cancelled")，这里吞掉并返回 null，调用方安静收场。
export async function chooseWallpaper(): Promise<string | null> {
  const call = invoke();
  if (!call) return null;
  try {
    return await call<string>("choose_wallpaper");
  } catch (e) {
    const msg = typeof e === "string" ? e : ((e as Error)?.message ?? "");
    if (msg === "cancelled") return null;
    throw e;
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
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("ambient://resume", () => cb())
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
  const call = invoke();
  if (!call) return Promise.resolve();
  return call("ambient_collapse", { mode });
}

// 恢复普通窗口尺寸与焦点。
export function ambientRestore(): Promise<void> {
  const call = invoke();
  if (!call) return Promise.resolve();
  return call("ambient_restore");
}

// 收起动画播完后彻底隐身到托盘。
export function ambientHide(): Promise<void> {
  const call = invoke();
  if (!call) return Promise.resolve();
  return call("ambient_hide");
}

// 写入模式开关 / 唤醒快捷键，返回最新的壳设置。
export function ambientSetMode(
  mode: AmbientMode,
  enabled: boolean,
  hotkey?: string
): Promise<AmbientSettings> {
  const call = invoke();
  if (!call) return Promise.resolve({ wake: false, wake_hotkey: null });
  return call("ambient_set_mode", { mode, enabled, hotkey: hotkey ?? null });
}

export function ambientGetMode(): Promise<AmbientSettings | null> {
  const call = invoke();
  if (!call) return Promise.resolve(null);
  return call("ambient_get_mode");
}

// 壳把窗口收成灵感球 / 恢复普通窗口时发来的事件，页面据此切换动画。
export function onAmbientForm(cb: (form: "orb" | "full") => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("ambient://form", (e: any) => {
    const v = String(e?.payload ?? "full");
    cb(v === "orb" ? v : "full");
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

// 关掉自己所在的浮窗（wake / notifier / ambient-tasks）。
export function ambientClose(label: "wake" | "notifier" | "ambient-tasks"): Promise<void> {
  const call = invoke();
  if (!call) return Promise.resolve();
  return call("ambient_close", { label });
}

// 唤醒条在输入态与任务报告态之间切换原生窗口尺寸。
export function ambientWakeView(expanded: boolean): Promise<void> {
  const call = invoke();
  if (!call) return Promise.resolve();
  return call("ambient_wake_view", { expanded });
}

// 从刘海通知点进任务中心：复用同一个浮窗，壳每次会让它重新拉列表。
export function ambientOpenTasks(): Promise<void> {
  const call = invoke();
  if (!call) return Promise.resolve();
  return call("ambient_open_tasks");
}

export function onTasksRefresh(cb: () => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("ambient://tasks", () => cb())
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

// 唤醒窗与主窗口是两个 webview，任务账本变化后用壳事件让主窗口立即刷侧栏。
export function signalTasksRefresh(): void {
  const emit = (window as any).__TAURI__?.event?.emit;
  if (typeof emit !== "function") return;
  void emit("ambient://tasks", "refresh").catch(() => {});
}

// 删除一条任务后告诉桌面壳：这条已经不在历史里，别再从待弹队列里把它弹出来。
export function signalTaskDeleted(taskID: string): void {
  const emit = (window as any).__TAURI__?.event?.emit;
  if (typeof emit !== "function") return;
  void emit("ambient://task-deleted", taskID).catch(() => {});
}

export function onAmbientNotice(cb: (payload: { title?: string; body?: string }) => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("ambient://notice", (e: any) => cb(e?.payload ?? {}))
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

// 用户按下唤醒快捷键时壳发来的事件，页面收到后弹出指令输入框。
export function onAmbientWake(cb: () => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("ambient://wake", () => cb())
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

export function onWakeWatchdog(cb: () => void): (() => void) | null {
  const listen = (window as any).__TAURI__?.event?.listen;
  if (typeof listen !== "function") return null;
  let disposed = false;
  let unlisten: (() => void) | null = null;
  void listen("ambient://watchdog", () => cb())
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
