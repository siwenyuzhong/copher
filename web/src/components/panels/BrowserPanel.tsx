"use client";

import { useEffect, useRef, useState } from "react";
import { Globe, Loader2, Maximize2, Minimize2, Monitor, RefreshCw } from "lucide-react";
import { api, apiURL, getToken } from "@/lib/api";
import { useStore } from "@/store/useStore";
import { cn, EmptyState, Spin } from "../ui";
import { FullscreenOverlay, useFullscreenPreview } from "../FullscreenPreview";

// 内置浏览器面板（C 区）：AI 调 browser 工具时，这里实时显示它正在操作的页面。
// 后端复用 AI 已开的浏览器实例，面板只轮询截图与状态，不替 AI 操作——画面就是 AI
// 正在看、正在点的那个窗口。AI 未开浏览器时给出引导，而不是空白。

const POLL_MS = 1200;

type Status = { open: boolean; url: string; title: string };

// 从当前会话消息里收集 AI 对 browser 工具的调用：按出现顺序列成一条操作日志，
// 让人在画面旁边看到 AI 这一步做了什么（navigate 到哪、click 什么、type 什么）。
// rawInput 在落库与重放时是 JSON 字符串，input 才是已解析的对象；流式途中 rawInput
// 可能残缺，所以先试完整 parse，失败再退到 input，最后才原样铺开，避免整条都变「?」。
function parseToolInput(tool: { input?: any; rawInput?: string }): Record<string, unknown> {
  if (tool.rawInput) {
    try {
      const parsed = JSON.parse(tool.rawInput);
      if (parsed && typeof parsed === "object") return parsed;
    } catch {
      /* 流式未收完，回退到 input */
    }
  }
  if (tool.input && typeof tool.input === "object") return tool.input;
  return {};
}

function browserCalls(messages: { parts?: { type?: string; tool?: { name?: string; state?: string; input?: any; rawInput?: string } }[] }[]) {
  const out: { name: string; state: string; detail: string }[] = [];
  for (const m of messages) {
    for (const p of m.parts || []) {
      if (p.type !== "tool" || p.tool?.name !== "browser") continue;
      const raw = parseToolInput(p.tool);
      const action = typeof raw.action === "string" ? raw.action : "?";
      const target = typeof raw.selector === "string" ? raw.selector : typeof raw.target === "string" ? raw.target : typeof raw.url === "string" ? raw.url : "";
      const detail = target ? `${action} ${target}` : action;
      out.push({ name: "browser", state: p.tool.state || "", detail });
    }
  }
  return out.slice(-30);
}

// 截图的 <img> 带不上 Authorization 头，query 里补 sid 与 token；token 只在本机端口的
// URL 上出现，和 rawURL / SSE 的既有约定一致。
function browserQuery(sid: string): string {
  const parts: string[] = [];
  if (sid) parts.push(`sid=${encodeURIComponent(sid)}`);
  const token = getToken();
  if (token) parts.push(`token=${encodeURIComponent(token)}`);
  return parts.length ? `?${parts.join("&")}` : "";
}

export function BrowserPanel() {
  const t = useStore((s) => s.t);
  const sid = useStore((s) => s.currentID) || "";
  const messages = useStore((s) => s.messages);

  const [status, setStatus] = useState<Status | null>(null);
  const [png, setPng] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const blobRef = useRef<string | null>(null);
  const reqRef = useRef(0);

  // 轮询状态：知道有没有浏览器、当前在哪个页面。有浏览器才继续轮询截图。
  useEffect(() => {
    // 切会话先把上一任务的画面/状态清干净：status 是异步请求的，若直接沿用旧值，
    // 截图 effect 会拿新 sid 去配旧 status，把上一个任务的页面显示出来。
    if (blobRef.current) {
      URL.revokeObjectURL(blobRef.current);
      blobRef.current = null;
    }
    setStatus(null);
    setPng(null);
    setLoading(true);
    if (!sid) {
      setLoading(false);
      return;
    }
    let cancelled = false;
    const req = ++reqRef.current;
    const tick = async () => {
      try {
        const q = sid ? `?sid=${encodeURIComponent(sid)}` : "";
        const res = await api<Status>(`/api/browser/status${q}`, { timeout: 8000 });
        if (cancelled || req !== reqRef.current) return;
        setStatus(res);
        setLoading(false);
      } catch {
        if (cancelled || req !== reqRef.current) return;
        setStatus(null);
      }
    };
    tick();
    const id = setInterval(tick, POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(id);
    };
  }, [sid]);

  // 有浏览器时轮询截图：把 PNG 变成对象 URL 显示，看到 AI 正在操作的页面。
  useEffect(() => {
    if (!sid || !status?.open) {
      if (blobRef.current) {
        URL.revokeObjectURL(blobRef.current);
        blobRef.current = null;
      }
      setPng(null);
      return;
    }
    let cancelled = false;
    const req = ++reqRef.current;
    const tick = async () => {
      const rid = reqRef.current;
      try {
        // <img> 用的对象 URL 带不上 Authorization 头，截图只能和 rawURL/SSE 一样把
        // token 放进 query；裸 fetch 不带头会拿到 401，画面就永远停在「正在获取页面」。
        const q = browserQuery(sid);
        const res = await fetch(apiURL(`/api/browser/screenshot${q}`), { cache: "no-store" });
        if (cancelled || rid !== reqRef.current) return;
        if (!res.ok) return;
        const blob = await res.blob();
        if (cancelled || rid !== reqRef.current) return;
        const url = URL.createObjectURL(blob);
        if (blobRef.current) URL.revokeObjectURL(blobRef.current);
        blobRef.current = url;
        setPng(url);
      } catch {
        /* 一次抓不到下个周期再试 */
      }
    };
    tick();
    const id = setInterval(tick, POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(id);
    };
  }, [sid, status?.open]);

  // 卸载时回收对象 URL，避免每次刷新都堆积一个 blob。
  useEffect(() => {
    return () => {
      if (blobRef.current) {
        URL.revokeObjectURL(blobRef.current);
        blobRef.current = null;
      }
    };
  }, []);

  const manualRefresh = async () => {
    setRefreshing(true);
    try {
      const q = browserQuery(sid);
      const res = await fetch(apiURL(`/api/browser/screenshot${q}`), { cache: "no-store" });
      if (res.ok) {
        const blob = await res.blob();
        const url = URL.createObjectURL(blob);
        if (blobRef.current) URL.revokeObjectURL(blobRef.current);
        blobRef.current = url;
        setPng(url);
      }
    } finally {
      setRefreshing(false);
    }
  };

  const calls = browserCalls(messages);
  // 全屏与文件预览共用同一套：遮罩 portal 到 body（否则会被 C 列那段入场 transform
  // 圈在 440px 里），进桌面壳时连窗口一起进系统全屏，浏览器里退回 DOM 全屏。
  const { full, toggle } = useFullscreenPreview(sid);

  const inner = (
    <>
      {/* 顶部：页面地址 + 手动刷新。C 列变窄时地址独占一行，刷新/全屏落到下一行 */}
      <div className="flex flex-wrap items-center gap-2">
        <Monitor size={15} className="text-muted shrink-0" />
        <div className="min-w-[5rem] flex-1">
          {status?.open && status.url ? (
            <span className="block truncate font-mono text-[12px] text-fg/80">{status.url}</span>
          ) : (
            <span className="block truncate text-[12px] text-muted">{t("browser.notOpen")}</span>
          )}
          {status?.open && status.title ? (
            <span className="block truncate text-[11px] text-faint">{status.title}</span>
          ) : null}
        </div>
        <button
          onClick={() => void manualRefresh()}
          disabled={!status?.open || refreshing}
          title={t("browser.refresh")}
          className={cn("shrink-0 p-1.5 text-muted transition-colors hover:bg-raised hover:text-fg disabled:opacity-40")}
        >
          {refreshing ? <Loader2 size={14} className="animate-spin" /> : <RefreshCw size={14} />}
        </button>
        <button
          onClick={toggle}
          title={full ? t("preview.exitFullscreen") : t("preview.fullscreen")}
          className={cn("shrink-0 p-1.5 text-muted transition-colors hover:bg-raised hover:text-fg")}
        >
          {full ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
        </button>
      </div>

      {/* 画面区 */}
      <div className="relative flex min-h-0 flex-1 items-center justify-center overflow-hidden rounded-panel border border-line bg-sunken">
        {!status?.open ? (
          <EmptyState
            icon={<Globe size={20} className="text-line-strong" />}
            text={t("browser.empty")}
          />
        ) : loading || !png ? (
          <div className="flex flex-col items-center gap-2 text-muted">
            <Spin>
              <Loader2 size={18} className="animate-spin" />
            </Spin>
            <span className="text-[12px]">{t("browser.loading")}</span>
          </div>
        ) : (
          <img src={png} alt="AI 正在操作的页面" className="max-h-full max-w-full object-contain" />
        )}
        {png && status?.open ? (
          <span className="absolute bottom-2 right-2 flex items-center gap-1 rounded-full bg-black/55 px-2 py-0.5 text-[10px] text-white/80">
            <span className="h-1.5 w-1.5 rounded-full bg-accent" />
            {t("browser.live")}
          </span>
        ) : null}
      </div>

      {/* 操作日志：AI 这一步调了 browser 做了什么 */}
      <div className="min-h-0 max-h-[140px] overflow-y-auto rounded-panel border border-line bg-surface">
        <div className="flex items-center gap-1.5 px-3 py-2 text-[11px] font-medium text-muted">
          <span>{t("browser.logTitle")}</span>
          {calls.length > 0 ? <span className="ml-auto text-faint">{calls.length}</span> : null}
        </div>
        {calls.length === 0 ? (
          <div className="px-3 pb-2 text-[11px] text-faint">{t("browser.noCalls")}</div>
        ) : (
          <ul className="px-3 pb-2">
            {calls.map((c, i) => (
              <li key={i} className="flex items-center gap-2 py-0.5 font-mono text-[11px]">
                <span className={cn("h-1.5 w-1.5 shrink-0 rounded-full", c.state === "running" ? "bg-accent" : c.state === "error" ? "bg-err" : "bg-ok")} />
                <span className="truncate text-fg/70">{c.detail}</span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </>
  );

  // 全屏时用遮罩包住同一份内容：状态与轮询都在本组件里，遮罩只是换了个挂载位置，
  // 截图不会因为换了一棵子树而重新拉一遍。
  if (full) return <FullscreenOverlay>{inner}</FullscreenOverlay>;

  return <div className="flex h-full flex-col gap-3">{inner}</div>;
}
