"use client";

// 应用内终端的协议层：REST 管生命周期，WebSocket 管字节流。
//
// 帧里的数据一律 base64：服务端那头 pty 是字节流，一个多字节字符可能正好横跨一次读，
// 所以两端都不能把"一段输出"当成一段文本，只能传字节再各自解码。

import { api, getToken, apiURL } from "./api";

export interface TerminalInfo {
  id: string;
  scope: string;
  state: string; // idle | running | exited
  pid: number;
  cols: number;
  rows: number;
  started: string;
  // host 是这台终端连着的那台服务器，本机程序这里是空的。列表里就带着它：能不能接、
  // 该接哪一个，是在字节开始流之前的决定，一个写着 prod-web 的标签才是人会去点的那个。
  host?: string;
  // drive 是键盘在谁手里：agent 是开这终端的那段对话，page 是接管了的人，空是谁都不在。
  // 一次只有一个写者是规则，而标签要说出这条规则、并给出打破它的提议，得先知道现在谁有权。
  drive?: string;
}

// 开流第一帧的答复：这路终端能不能打字，只有服务端知道。
export interface TerminalReady {
  cols: number;
  rows: number;
  state: string;
  host: string;
  // owner 是开这终端的那段对话（终端的 scope），观看者靠它分辨自己敲进去的是别人的下一段
  // 输入，还是自己抢来的。
  owner: string;
  sanitized: boolean;
  writable: boolean;
  drive: string;
}

export interface TerminalEvents {
  ready: (info: TerminalReady) => void;
  output: (bytes: Uint8Array, dropped: number) => void;
  // notice 是给屏幕前那个人的一句话：被拒的按键、刚发生的接管、交回去的键盘。
  notice: (text: string) => void;
  exit: () => void;
  gone: () => void;
  // refused 是"这一页连不上这一台，而且大概不是网络的事"：握手一次都没成过。看别人
  // 那段对话的远程 shell 需要那条主机的一次批准，服务端在这一步就挡下来 —— 浏览器
  // 的 WebSocket 读不到被拒时的那句原文，所以只能由界面把话说粗一点。
  refused: () => void;
}

export interface TerminalHandle {
  send: (text: string) => void;
  resize: (cols: number, rows: number) => void;
  // release 把键盘交还给对话，这一路的输入随之关掉：接管的另一半，不是"关标签"。
  release: () => void;
  close: () => void;
}

// scope 是终端归属的那段对话；不传就是本页自己的那一格（服务端默认 "http"）。
// 要实时看大模型在服务器上做了什么，必须按会话的 scope 去列，否则列出来的只有本页开的。
export function listTerminals(scope?: string): Promise<TerminalInfo[]> {
  const q = scope ? `?scope=${encodeURIComponent(scope)}` : "";
  return api<TerminalInfo[]>(`/api/terminals${q}`);
}

// 服务端这一路只接受 {command,cwd,scope,sid,cols,rows}：新终端只能是这台机器上的
// shell，连到服务器上去是 terminal 工具（经权限引擎）的活儿，页面不能在这里绕过去。
// sid 是"这一页在替哪条会话开终端"：本页的终端在 http 作用域里，cwd 落在那条会话的
// 项目目录（可能是另一个工作区）时，服务端要按会话的记录放行。
export function spawnTerminal(
  cols: number,
  rows: number,
  opts: { scope?: string; cwd?: string; command?: string; sid?: string } = {},
): Promise<TerminalInfo> {
  return api<TerminalInfo>("/api/terminals", {
    method: "POST",
    body: {
      cols,
      rows,
      scope: opts.scope || undefined,
      cwd: opts.cwd || undefined,
      command: opts.command || undefined,
      sid: opts.sid || undefined,
    },
  });
}

export function killTerminal(id: string, scope?: string): Promise<unknown> {
  const q = scope ? `?scope=${encodeURIComponent(scope)}` : "";
  return api(`/api/terminals/${id}${q}`, { method: "DELETE" });
}

function encode(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let binary = "";
  for (const b of bytes) binary += String.fromCharCode(b);
  return btoa(binary);
}

function decode(b64: string): Uint8Array {
  const binary = atob(b64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

export interface TerminalOpen {
  // cursor 是断线前读到的位置：服务端为每个终端留着环形缓冲，带着它回来就只补落下那段。
  cursor?: number;
  // take 是"我要自己打字"：服务端会先打断驱动它的那段对话，再把键盘给这一页。
  // 不带它的远程终端只读观看 —— 从这儿敲进去的按键不会经过权限引擎问一句。
  take?: boolean;
}

/**
 * 打开（或重连）一个终端的 socket。scope 是这台终端归属的对话，本页自己开的留空。
 */
export function openTerminal(
  id: string,
  scope: string | undefined,
  open: TerminalOpen | number,
  ev: TerminalEvents,
): TerminalHandle {
  // 老写法 openTerminal(id, 0, ev) 不再支持：调用点只有终端页一处，宁可编译不过。
  const intent: TerminalOpen = typeof open === "number" ? { cursor: open } : open;
  let ws: WebSocket | null = null;
  let live = true;
  let exited = false;
  let gotReady = false;
  let retry: ReturnType<typeof setTimeout> | null = null;
  let reads = 0;
  let at = intent.cursor || 0;
  let taking = !!intent.take;

  const url = () => {
    const full = apiURL(`/api/terminals/${id}/attach`);
    const u = new URL(full, location.origin);
    // 远程 base 是 https 就走 wss，否则 ws；同源时按本页协议判断，保持原行为。
    u.protocol = full.startsWith("https") ? "wss:" : full.startsWith("http") ? "ws:" : location.protocol === "https:" ? "wss:" : "ws:";
    const t = getToken();
    if (t) u.searchParams.set("token", t);
    // 作用域得说清楚：终端 id 单独不够 reach 到不属于这一格的会话，服务端按 scope 挡。
    if (scope) u.searchParams.set("scope", scope);
    if (at > 0) u.searchParams.set("cursor", String(at));
    // 只在头一次握手时接管：重连不该再打断一遍那段对话。
    if (taking && reads === 0) u.searchParams.set("take", "1");
    return u.toString();
  };

  const connect = () => {
    if (!live) return;
    ws = new WebSocket(url());
    ws.onmessage = (e) => {
      const frame = JSON.parse(String(e.data));
      switch (frame.type) {
        case "ready":
          gotReady = true;
          reads = 0;
          taking = false;
          ev.ready({
            cols: frame.cols || 0,
            rows: frame.rows || 0,
            state: frame.state || "",
            host: frame.host || "",
            owner: frame.owner || "",
            sanitized: !!frame.sanitized,
            writable: !!frame.writable,
            drive: frame.drive || "",
          });
          break;
        case "output":
          if (typeof frame.cursor === "number") at = frame.cursor;
          ev.output(decode(frame.data || ""), frame.dropped || 0);
          break;
        case "notice":
          ev.notice(String(frame.data || ""));
          break;
        case "exit":
          exited = true;
          if (typeof frame.cursor === "number") at = frame.cursor;
          ev.exit();
          break;
      }
    };
    ws.onclose = () => {
      if (!live || exited) return;
      // 一次 ready 都没收到过就别再重试：那一台要么这一页没有看的批准（服务端在握手前
      // 就挡下），要么根本不在。多试三次只是让这一页转三圈才说同一句话。
      if (!gotReady) {
        ev.refused();
        return;
      }
      // 服务端不会因为我们断开就杀掉程序，所以先自己重连几轮；连续失败说明这一页
      // 和网络断开的时间比环形缓冲还久，那时交给界面说明情况。
      if (++reads > 3) {
        ev.gone();
        return;
      }
      retry = setTimeout(connect, 1200);
    };
  };
  connect();

  const sendFrame = (frame: Record<string, unknown>) => {
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(frame));
  };

  return {
    send: (text) => sendFrame({ type: "input", data: encode(text) }),
    resize: (cols, rows) => sendFrame({ type: "resize", cols, rows }),
    release: () => sendFrame({ type: "release" }),
    close: () => {
      live = false;
      if (retry) clearTimeout(retry);
      ws?.close();
    },
  };
}
