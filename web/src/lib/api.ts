const TOKEN_KEY = "copher_token";
const BASE_KEY = "copher_base";
const LANG_KEY = "copher_lang";

// 界面语言经请求头传给后端，让模型的「思考过程」也跟随当前语言，而不是只凭
// 用户提问的语种猜（中文提问配英文界面时尤其容易出英文思考）。
// 每次请求都现读 localStorage，切换语言后立即生效，不需要重启或刷新。
let lang = typeof localStorage !== "undefined" ? localStorage.getItem(LANG_KEY) || "" : "";
export function setApiLang(v: string) {
  lang = v === "zh" || v === "en" ? v : "";
  if (typeof localStorage !== "undefined") {
    if (lang) localStorage.setItem(LANG_KEY, lang);
    else localStorage.removeItem(LANG_KEY);
  }
}

let token = typeof localStorage !== "undefined" ? localStorage.getItem(TOKEN_KEY) || "" : "";
// 「改用 API Token 登录」是用户明确的选择，要跨刷新保留：记录这枚 token 是手动
// 填的。账号体系下 boot 的登录门守卫靠它区分"用户要 token 登录"与"桌面壳残留的
// master token 应当被引到登录页"。空 token 时清掉标记。
const TOKEN_MANUAL_KEY = "copher_token_manual";
export function isManualToken(): boolean {
  if (typeof localStorage === "undefined") return false;
  return localStorage.getItem(TOKEN_MANUAL_KEY) === "1";
}
export function setManualToken(v: boolean) {
  if (typeof localStorage === "undefined") return;
  if (v) localStorage.setItem(TOKEN_MANUAL_KEY, "1");
  else localStorage.removeItem(TOKEN_MANUAL_KEY);
}

// 远程连接地址：桌面端同源时留空，所有 /api/* 请求走相对路径；手机端连远程
// copher serve 时，在此存 http://192.168.x.x:4096 这类地址，请求拼到该 base 上。
// 空值与不设等价，保证桌面端行为完全不变。
let base = typeof localStorage !== "undefined" ? localStorage.getItem(BASE_KEY) || "" : "";

// 把一个 /api/... 路径拼成完整 URL。base 为空时原样返回，保持同源相对路径。
export function apiURL(path: string): string {
  if (!base || path.startsWith("http")) return path;
  // 去掉 base 末尾的斜杠，避免双斜杠
  return `${base.replace(/\/+$/, "")}${path}`;
}

export function getBase() {
  return base;
}
export function setBase(b: string) {
  base = b.trim();
  if (typeof localStorage !== "undefined") localStorage.setItem(BASE_KEY, base);
}
export function clearBase() {
  base = "";
  if (typeof localStorage !== "undefined") localStorage.removeItem(BASE_KEY);
}

// 地址里的凭据有两种写法，都只在本页第一次打开时被收进 localStorage，之后就该抹掉：
// 页面自己不会写 localStorage，首访不带上的话静态壳子会停在 token 卡片上，让人以为
// 要重复粘贴一遍。
//
//   ?token=   CLI 打印的入口，README 里写明它会进浏览器历史与代理日志，这条不动。
//   #token=   桌面壳导航用的入口。浏览器不发 fragment，所以它既不进 sidecar 的访问
//             日志，也不进 Referer，更不会留在任何一方的历史记录里。
function urlToken(url: URL): string {
  const query = url.searchParams.get("token");
  if (query) return query;
  const fragment = url.hash.replace(/^#/, "");
  // hash 路由会把参数写在 fragment 自己的 ? 之后，两种形状都认。
  const inside = fragment.includes("?") ? fragment.slice(fragment.indexOf("?") + 1) : fragment;
  return new URLSearchParams(inside).get("token") || "";
}

// scrubToken 抹掉一个 URL 里的凭据，返回这一页是不是带着它打开的。地址栏要在
// hydration 之后才抹得干净（更早的 replaceState 会被 Next 的路由还原），所以这一步
// 交给调用方按自己的时机做。
export function scrubToken(url: URL): boolean {
  if (!urlToken(url)) return false;
  url.searchParams.delete("token");
  if (url.hash.startsWith("#token=")) url.hash = "";
  return true;
}

if (typeof location !== "undefined") {
  const url = new URL(location.href);
  const fromURL = urlToken(url);
  if (fromURL) {
    token = fromURL;
    localStorage.setItem(TOKEN_KEY, fromURL);
    if (scrubToken(url)) history.replaceState(null, "", url.toString());
  }
}

let onUnauthorized: (() => void) | null = null;

// 用户名登录/注册成功后记下当前密码，按会话 token 关联：用户设置里的「当前密码」
// 需要默认填充且不可编辑（服务端改密码要拿它做校验）。换会话或清 token 后自动失效。
const ACCOUNT_PW_KEY = "copher_account_pw";
export function setAccountPassword(t: string, password: string) {
  const trimmed = t.trim();
  if (typeof localStorage === "undefined" || !trimmed || !password) return;
  localStorage.setItem(ACCOUNT_PW_KEY, JSON.stringify({ token: trimmed, password }));
}
export function getAccountPassword(): string {
  if (typeof localStorage === "undefined") return "";
  try {
    const raw = localStorage.getItem(ACCOUNT_PW_KEY);
    if (!raw) return "";
    const saved = JSON.parse(raw);
    return saved?.token && saved.token === token ? String(saved.password || "") : "";
  } catch {
    return "";
  }
}
export function clearAccountPassword() {
  if (typeof localStorage === "undefined") return;
  localStorage.removeItem(ACCOUNT_PW_KEY);
}

export function getToken() {
  return token;
}
export function setToken(t: string) {
  token = t;
  if (typeof localStorage !== "undefined") {
    localStorage.setItem(TOKEN_KEY, t);
    try {
      const saved = JSON.parse(localStorage.getItem(ACCOUNT_PW_KEY) || "null");
      if (saved?.token !== t) localStorage.removeItem(ACCOUNT_PW_KEY);
    } catch {
      localStorage.removeItem(ACCOUNT_PW_KEY);
    }
  }
}
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

function headers(json: boolean): Record<string, string> {
  const h: Record<string, string> = {};
  if (json) h["Content-Type"] = "application/json";
  if (token) h["Authorization"] = "Bearer " + token;
  if (typeof localStorage !== "undefined") {
    const saved = localStorage.getItem(LANG_KEY);
    if (saved === "zh" || saved === "en") lang = saved;
    else lang = "";
  }
  if (lang) h["X-Copher-Lang"] = lang;
  return h;
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

// 一次 API 调用的默认上限。没有上限时，一条卡住的请求（连接被占满、后端卡死、
// 网络栈被系统挂起）会让"加载中"永远不结束——界面上就是骨架屏常驻，用户只能
// 重启。超时至少让调用方收场、把原因说出来，再点一次就能重来。
const API_TIMEOUT_MS = 20000;

export async function api<T = any>(
  path: string,
  opts: { method?: string; body?: unknown; signal?: AbortSignal; timeout?: number } = {},
): Promise<T> {
  const limit = opts.timeout ?? API_TIMEOUT_MS;
  const ctrl = new AbortController();
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    ctrl.abort();
  }, limit);
  // 调用方的 signal（切会话时作废上一条会话的在途请求）直接接管这次 abort。
  const relay = () => ctrl.abort();
  if (opts.signal) {
    if (opts.signal.aborted) ctrl.abort();
    else opts.signal.addEventListener("abort", relay, { once: true });
  }
  try {
    const res = await fetch(apiURL(path), {
      method: opts.method || "GET",
      headers: headers(opts.body !== undefined),
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
      signal: ctrl.signal,
    });
    if (res.status === 401) {
      // 401 的正文里可能带着真正的理由（登录表单的「invalid username or
      // password」、master token 的「unauthorized」）。过去这里一律丢成
      // "unauthorized"，账号登录失败时 UI 就只剩一句笼统的话。读正文，
      // 但只有 JSON 里的 error 才当理由，其余保底 "unauthorized"。
      let message = "unauthorized";
      try {
        const text = await res.text();
        if (text) {
          try {
            const parsed = JSON.parse(text);
            if (parsed && typeof parsed.error === "string" && parsed.error) message = parsed.error;
          } catch {
            if (text.length <= 200) message = text;
          }
        }
      } catch {}
      if (onUnauthorized) onUnauthorized();
      throw new ApiError(401, message);
    }
    if (!res.ok) {
      const text = await res.text();
      let message = text || res.statusText;
      try {
        const parsed = JSON.parse(text);
        if (parsed && typeof parsed.error === "string") message = parsed.error;
      } catch {}
      throw new ApiError(res.status, message);
    }
    if (res.status === 204) return undefined as T;
    const ct = res.headers.get("content-type") || "";
    if (ct.includes("json")) return (await res.json()) as T;
    return (await res.text()) as unknown as T;
  } catch (e) {
    // 被调用方主动作废（切了别的会话）不算错误，让上层原样吞掉；超时要能说清楚。
    if (e instanceof ApiError) throw e;
    if (timedOut) throw new ApiError(0, `${path}: 请求超时（${Math.round(limit / 1000)}s）`);
    if (opts.signal?.aborted) throw new ApiError(0, "aborted");
    throw e;
  } finally {
    clearTimeout(timer);
    opts.signal?.removeEventListener("abort", relay);
  }
}

// SSE 端点不能带 header，token 走 query（本机端口可接受，与旧版一致）
export function eventStreamURL(sessionID: string, after?: number): string {
  const url = new URL(apiURL(`/api/sessions/${sessionID}/event`), location.origin);
  if (token) url.searchParams.set("token", token);
  // 从已读到的序号之后接着要。切走再切回来时，服务端内存环里那段"已经发布、还没被
  // 这次会话读过"的增量就靠这个补上；不带的话服务端只从最新一条开始推，中间会缺一截。
  if (after && after > 0) url.searchParams.set("after", String(after));
  return url.toString();
}
