"use client";

import { useEffect, useRef, useState } from "react";
import { Hand, Plus, RefreshCw, Trash2 } from "lucide-react";
import type { Terminal as Xterm, ITheme } from "@xterm/xterm";
import type { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { btnGhost, cn, Pill, Spinner } from "../ui";
import { TerminalHostBadge } from "../TerminalHostBadge";
import { fontStack, useStore } from "@/store/useStore";
import { ApiError } from "@/lib/api";
import {
  killTerminal,
  listTerminals,
  openTerminal,
  spawnTerminal,
  type TerminalHandle,
  type TerminalInfo,
  type TerminalReady,
} from "@/lib/terminal";

const messageOf = (e: unknown) => String((e as Error)?.message || e);

// 设置里没选代码字体时用内置栈：xterm 用 canvas 量字宽，不解析 CSS 自定义属性，
// 所以这里必须给出整段具体字体名，和 globals.css 里 --font-mono-stack 的默认一致。
const MONO_DEFAULT = '"SF Mono", ui-monospace, "JetBrains Mono", Menlo, Consolas, monospace';
const monoFamily = (raw: string) => fontStack(raw, "code") || MONO_DEFAULT;

/** 从 CSS 变量取色：xterm 要的是具体颜色值，而主题只有一层自定义属性。 */
function themeOf(): ITheme {
  const s = getComputedStyle(document.body);
  const v = (name: string) => s.getPropertyValue(name).trim();
  return {
    background: v("--c-sunken"),
    foreground: v("--c-fg"),
    cursor: v("--c-accent"),
    selectionBackground: v("--c-accent-soft"),
    black: v("--c-sunken"),
    white: v("--c-fg"),
    blue: v("--c-accent"),
  };
}

/**
 * 浏览器里的真终端：连着 copher 服务端的 pty，所以关标签、切页面都不会打断正在跑的
 * 程序，重开时从环形缓冲的位置接着放。只有桌面壳会开放这条路由（服务端默认不注册），
 * 所以入口也只在壳里出现。
 *
 * 这一列同时是「大模型此刻在服务器上做什么」的那一屏。本页自己开的终端在 "http" 那一格，
 * 会话里的 terminal 工具开的在那段对话那一格，所以两份都要列：只列本页那一份，就永远
 * 看不见 agent 那一台。
 */
export function TerminalPanel() {
  const t = useStore((s) => s.t);
  const theme = useStore((s) => s.theme);
  const fontCode = useStore((s) => s.fontCode);
  const fontCodeSize = useStore((s) => s.fontCodeSize);
  const currentID = useStore((s) => s.currentID);
  const focus = useStore((s) => s.terminalFocus);
  const clearFocus = useStore((s) => s.clearTerminalFocus);
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Xterm | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const sockRef = useRef<TerminalHandle | null>(null);
  const [terms, setTerms] = useState<TerminalInfo[]>([]);
  const [active, setActive] = useState("");
  const [ready, setReady] = useState<TerminalReady | null>(null);
  const [notice, setNotice] = useState("");
  const [booting, setBooting] = useState(true);
  const [error, setError] = useState("");

  // 路由没注册时服务端会回 405 加一页 HTML（UI 的单页兜底），那条原文没给人看的价值。
  const fail = (e: unknown) =>
    setError(
      e instanceof ApiError && (e.status === 404 || e.status === 405)
        ? t("terminal.unavailable")
        : messageOf(e),
    );

  // 往屏幕上打一句灰字：接管、交还、连不上，这些时刻要说出来而不是静默。
  const say = (text: string) => termRef.current?.write(`\x1b[2m${text}\x1b[0m\r\n`);

  const load = async (extra?: string): Promise<TerminalInfo[]> => {
    // 三格：本页的、当前会话的、以及聊天里点过来的那台所属的对话。同一台终端可能出现在
    // 其中两格里，按 id 去重。某一格取不到不影响其余两格 —— 那多半是服务没开终端路由。
    const scopes = Array.from(new Set(["", currentID || "", extra || ""])).filter(Boolean);
    const lists = await Promise.all(scopes.map((sc) => listTerminals(sc).catch(() => [] as TerminalInfo[])));
    const seen = new Map<string, TerminalInfo>();
    for (const list of lists) for (const x of list) if (!seen.has(x.id)) seen.set(x.id, x);
    const merged = [...seen.values()];
    setTerms(merged);
    return merged;
  };

  const attach = (id: string, scope: string | undefined, opts: { cursor?: number; take?: boolean } = {}) => {
    const term = termRef.current;
    if (!id || !term) return;
    sockRef.current?.close();
    term.reset();
    term.options.disableStdin = false;
    setReady(null);
    setNotice("");
    setError("");
    const cols = term.cols || 80;
    const rows = term.rows || 24;
    const sock = openTerminal(id, scope, { cursor: opts.cursor, take: opts.take }, {
      ready: (info) => {
        setReady(info);
        // 只读观看就别让光标骗人：敲进去的按键服务端会一条一次地拒，那比不能打字更难受。
        term.options.disableStdin = !info.writable;
        if (!info.writable) setNotice(t("terminal.watching", { host: info.host || "?", owner: info.owner || "?" }));
        sock.resize(cols, rows);
      },
      output: (bytes, dropped) => {
        // dropped 只可能是断线期间环形缓冲挤掉了前缀，这里没法补回来，只能说一声。
        if (dropped > 0) say(t("terminal.dropped", { n: dropped }));
        term.write(bytes);
      },
      notice: (text) => {
        setNotice(text);
        say(text);
      },
      exit: () => {
        say(t("terminal.exited"));
        setReady((cur) => (cur ? { ...cur, state: "exited" } : cur));
        void load();
      },
      gone: () => {
        setNotice(t("terminal.gone"));
        say(t("terminal.gone"));
      },
      refused: () => {
        setNotice(t("terminal.refused"));
        say(t("terminal.refused"));
        term.options.disableStdin = true;
      },
    });
    sockRef.current = sock;
    setActive(id);
  };

  // 本页那一格服务端的默认 scope 就是 "http"，列表带回来的 scope 照原样接回去。
  const attachInfo = (x: TerminalInfo, opts: { cursor?: number; take?: boolean } = {}) =>
    attach(x.id, x.scope || undefined, opts);

  const create = async () => {
    const term = termRef.current;
    if (!term) return;
    // 新开的本页终端站在当前任务的项目目录里：在某个分类下新建的任务，location
    // 就是那个分类的目录，换任务后新开的标签随之落在它自己的项目里。sid 一并带上，
    // 让服务端按同一条会话的记录放行工作区之外的目录（与文件面板同一套边界）。
    const st = useStore.getState();
    const cwd = st.current?.location || st.workdir || undefined;
    try {
      const info = await spawnTerminal(term.cols || 80, term.rows || 24, {
        cwd,
        sid: st.currentID || undefined,
      });
      setError("");
      setTerms((cur) => [...cur, info]);
      attachInfo(info);
    } catch (e) {
      fail(e);
    }
  };

  const destroy = async () => {
    const x = terms.find((i) => i.id === active);
    if (!x) return;
    sockRef.current?.close();
    sockRef.current = null;
    try {
      await killTerminal(x.id, x.scope || undefined);
    } catch (e) {
      fail(e);
    }
    const rest = terms.filter((i) => i.id !== active);
    setTerms(rest);
    if (rest.length) attachInfo(rest[rest.length - 1]);
    else {
      setActive("");
      setReady(null);
      termRef.current?.reset();
    }
  };

  // 键盘从对话手里拿过来：服务端会先打断那段对话的回合，再把按键给这一页。
  const take = () => {
    const x = terms.find((i) => i.id === active);
    if (x) attach(x.id, x.scope || undefined, { take: true });
  };

  const handBack = () => {
    sockRef.current?.release();
    setReady((cur) => (cur ? { ...cur, writable: false, drive: "agent" } : cur));
  };

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    let dead = false;
    let unlisten: (() => void) | null = null;
    (async () => {
      const [{ Terminal }, { FitAddon }] = await Promise.all([import("@xterm/xterm"), import("@xterm/addon-fit")]);
      if (dead) return;
      const term = new Terminal({
        cursorBlink: true,
        // 代码字体设置：存的是整段具体字体名（xterm 用 canvas 量字宽，不认 CSS 变量）
        fontFamily: monoFamily(useStore.getState().fontCode),
        fontSize: Math.round(12 * useStore.getState().fontCodeSize / 100),
        scrollback: 5000,
        theme: themeOf(),
      });
      const fit = new FitAddon();
      term.loadAddon(fit);
      term.open(host);
      term.onData((d) => sockRef.current?.send(d));
      term.onResize(({ cols, rows }) => sockRef.current?.resize(cols, rows));
      termRef.current = term;
      fitRef.current = fit;
      fit.fit();
      const resize = () => fit.fit();
      window.addEventListener("resize", resize);
      // 全屏/收起改的是这一列的宽度，不一定伴随 window resize：盯着容器本身，
      // 尺寸一变就重新量行列，否则 xterm 的字符网格会和容器错位。
      const ro = new ResizeObserver(resize);
      ro.observe(host);
      unlisten = () => {
        window.removeEventListener("resize", resize);
        ro.disconnect();
      };
      try {
        const list = await load(focus?.scope);
        if (dead) return;
        if (focus) {
          // 从聊天里点过来的：定位到那一台，并从那一次调用的字节起点接着放。环形缓冲
          // 装不下那段时，服务端会在流里说一声丢了几个字节，那句打在屏幕上。
          const wanted = list.find((x) => x.id === focus.id);
          attach(focus.id, focus.scope || wanted?.scope || undefined, { cursor: focus.cursor });
          clearFocus();
        } else if (list.length) attachInfo(list[list.length - 1]);
        else await create();
      } catch (e) {
        if (!dead) fail(e);
      }
      if (!dead) setBooting(false);
    })().catch((e) => {
      if (!dead) {
        fail(e);
        setBooting(false);
      }
    });
    return () => {
      dead = true;
      unlisten?.();
      sockRef.current?.close();
      sockRef.current = null;
      termRef.current?.dispose();
      termRef.current = null;
      fitRef.current = null;
    };
    // 只建一次：终端实体跟着面板挂载走，重建会把已有 xterm 缓冲区抹掉。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // 换会话：这一列跟着换成那一段对话开的终端，别把上一段的接着放下去。
  useEffect(() => {
    if (booting) return;
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [currentID, booting]);

  useEffect(() => {
    if (termRef.current) termRef.current.options.theme = themeOf();
  }, [theme]);

  // 代码字体当场换：xterm 的字宽是量出来的，换完字体必须重新 fit，否则行列数错位。
  useEffect(() => {
    const term = termRef.current;
    if (!term) return;
    term.options.fontFamily = monoFamily(fontCode);
    fitRef.current?.fit();
  }, [fontCode]);

  useEffect(() => {
    const term = termRef.current;
    if (!term) return;
    term.options.fontSize = Math.round(12 * fontCodeSize / 100);
    fitRef.current?.fit();
  }, [fontCodeSize]);

  // 聊天卡片指过来的那一台，或者本页刚开的那一台，都可能已经不在列表里了：
  // 换会话、结束进程都要能重取一次，所以顶上留一颗手动重取的按钮。
  const current = terms.find((x) => x.id === active);
  const watching = !!ready && !ready.writable && !!current;

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2">
      <div className="flex shrink-0 items-center gap-1.5">
        <button onClick={create} className={cn(btnGhost, "px-1.5")} title={t("terminal.new")}>
          <Plus size={12} />
        </button>
        <button
          onClick={destroy}
          disabled={!active}
          className={cn(btnGhost, "px-1.5 disabled:opacity-30")}
          title={t("terminal.kill")}
        >
          <Trash2 size={12} />
        </button>
        <button onClick={() => void load()} className={cn(btnGhost, "px-1.5")} title={t("terminal.reload")}>
          <RefreshCw size={12} />
        </button>
        <div className="ml-1 flex min-w-0 flex-1 items-center gap-1 overflow-x-auto">
          {terms.map((x, i) => (
            <button
              key={x.id}
              onClick={() => attachInfo(x)}
              className={cn(
                "flex shrink-0 items-center gap-1.5 rounded-md border px-1.5 py-0.5 font-mono text-[10.5px] transition-colors",
                x.id === active
                  ? "border-accent/50 bg-accent-soft text-accent"
                  : "border-line text-faint hover:bg-raised hover:text-fg",
              )}
              title={`${x.id} · pid ${x.pid} · ${x.scope}`}
            >
              <span className="tabular-nums opacity-60">{i + 1}</span>
              <TerminalHostBadge
                host={x.host}
                state={x.id === active ? ready?.state || x.state : x.state}
                drive={x.id === active ? ready?.drive || x.drive : x.drive}
              />
              {/* 不是本页开的那一台：它是那段对话里的 terminal 工具起的 */}
              {x.scope && x.scope !== "http" ? (
                <span className="shrink-0 text-[9.5px] uppercase tracking-wide opacity-60">{t("terminal.fromSession")}</span>
              ) : null}
            </button>
          ))}
        </div>
      </div>

      {error ? (
        <div className="rounded-[10px] border border-err/40 bg-err-soft px-2.5 py-1.5 text-[11.5px] text-err">
          {t("common.error")} · {error}
        </div>
      ) : null}

      {/* 只读观看这一台时给一条办事的横条：接管键盘（会先打断那段对话），或把键盘交还。 */}
      {notice ? (
        <div
          className={cn(
            "flex items-start gap-2 rounded-[10px] border px-2.5 py-1.5 text-[11.5px]",
            watching ? "border-warn/40 bg-raised text-warn" : "border-line bg-raised text-muted",
          )}
        >
          <span className="min-w-0 flex-1 whitespace-pre-wrap break-words">{notice}</span>
          {watching && current ? (
            <button
              onClick={take}
              className={cn(btnGhost, "shrink-0 border border-line px-1.5 py-0.5 text-[11px]")}
              title={t("terminal.takeHint")}
            >
              <Hand size={11} />
              {t("terminal.take")}
            </button>
          ) : null}
          {ready?.writable && ready.drive === "page" && current?.scope && current.scope !== "http" ? (
            <button onClick={handBack} className={cn(btnGhost, "shrink-0 px-1.5 py-0.5 text-[11px]")}>
              {t("terminal.handBack")}
            </button>
          ) : null}
        </div>
      ) : null}

      {ready?.sanitized ? (
        <div className="flex items-center gap-1.5 text-[10.5px] text-faint">
          <Pill tone="muted">{t("terminal.filtered")}</Pill>
          <span className="min-w-0 truncate">{t("terminal.filteredHint")}</span>
        </div>
      ) : null}

      <div className="relative min-h-0 flex-1 overflow-hidden rounded-[10px] border border-line bg-sunken">
        {booting ? (
          <div className="absolute inset-0 flex items-center justify-center gap-2 bg-sunken text-[12px] text-faint">
            <Spinner />
            {t("panel.loading")}
          </div>
        ) : null}
        <div className="h-full w-full px-2 py-1.5">
          <div ref={hostRef} className="h-full w-full" />
        </div>
      </div>
    </div>
  );
}
