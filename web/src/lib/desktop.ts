// 桌面壳（Tauri）与浏览器的差异只在这里收敛：浏览器里全部是 no-op。
//
// 用 window.__TAURI__ 的全局 invoke 而不是 @tauri-apps/* 包：这份 UI 同时服务
// 浏览器，为一个只有壳里才会走到的调用往打包产物里塞依赖不值得；壳侧
// tauri.conf.json 已开 withGlobalTauri，插件的命令名与权限由 capabilities 约束。

function invoke(): (<T>(cmd: string, args?: Record<string, unknown>) => Promise<T>) | null {
  const tauri = (window as any).__TAURI__;
  return typeof tauri?.core?.invoke === "function" ? tauri.core.invoke : null;
}

export function isDesktop(): boolean {
  return typeof window !== "undefined" && invoke() !== null;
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

// 更新装好后重启整个应用：sidecar 的二进制已被替换，但跑着的进程还是旧 inode，
// 只有壳重启才会拉起新版本。浏览器里没有壳，调用方应改为提示手动重启服务。
export function relaunch(): Promise<void> {
  const call = invoke();
  if (!call) return Promise.reject(new Error("not running in the desktop shell"));
  return call("restart_app");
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
