import type React from "react";
import {
  Bot,
  FileCode,
  FileText,
  Globe,
  ListChecks,
  MessageCircle,
  PenLine,
  Plug,
  Search,
  Sparkles,
  SquareTerminal,
  Terminal,
  Wrench,
} from "lucide-react";
import { truncate } from "./format";
import { detectLang, normalizeLang } from "./i18n";
import type { TurnNode } from "./turns";
import type { ToolPartState } from "./types";

export const ICONS: Record<string, React.ComponentType<{ size?: number; className?: string }>> = {
  read: FileText,
  write: FileCode,
  edit: PenLine,
  patch: PenLine,
  glob: Search,
  grep: Search,
  shell: Terminal,
  // 这三个都是往一台机器上打字：终端那一个还带着一个活着的会话，值得单独一颗图标
  shell_session: Terminal,
  terminal: SquareTerminal,
  webfetch: Globe,
  websearch: Globe,
  question: MessageCircle,
  skill: Sparkles,
  subagent: Bot,
  task: Bot,
  todo: ListChecks,
};

export function iconFor(name: string) {
  if (ICONS[name]) return ICONS[name];
  if (name.startsWith("mcp__") || name.startsWith("mcp_")) return Plug;
  return Wrench;
}

// 目标是单个文件的工具，才值得把参数里的 path 变成预览链接：glob/grep 的 path 是搜索
// 目录，点开只会拿到一个错误。
const FILE_PATH_TOOLS = new Set([
  "write", "edit", "multi_edit", "read", "read_many", "delete_file", "move_file", "get_file_outline",
  "inspect_file",
]);

// 工具参数里的 path 多是相对会话工作目录写的，预览接口要能定位的路径，所以在这里补全。
export function toolFilePath(tool: ToolPartState, workdir: string): string {
  if (!FILE_PATH_TOOLS.has(tool.name)) return "";
  let raw = "";
  const v = (tool.input as Record<string, unknown> | undefined)?.path;
  if (typeof v === "string") raw = v.trim();
  if (!raw && tool.rawInput) {
    const m = /"path"\s*:\s*"([^"]+)"/.exec(tool.rawInput);
    if (m) raw = m[1].trim();
  }
  if (!raw) return "";
  if (raw.startsWith("/") || raw.startsWith("~")) return raw;
  return workdir ? `${workdir.replace(/\/+$/, "")}/${raw.replace(/^\.\//, "")}` : raw;
}

// 哪台机器：terminal 权威在 ref 上，一次 shell 的 ssh 调用只有参数里那个 host，而参数
// 流到一半时还只有 rawInput。三处都问一遍才不漏 —— 卡片上"这是 prod-web"这句话，
// 在最需要它的那几帧（正在跑）恰恰最容易缺。
export function hostOf(tool: ToolPartState): string {
  if (tool.terminal?.host) return tool.terminal.host;
  const v = tool.input?.host;
  if (typeof v === "string" && v.trim()) return v.trim();
  const m = tool.rawInput ? /"host"\s*:\s*"([^"]+)"/.exec(tool.rawInput) : null;
  return m ? m[1] : "";
}

export function summarize(tool: ToolPartState): string {
  const inObj = tool.input || {};
  const pick = ["path", "pattern", "command", "url", "query", "prompt", "subject", "description"];
  for (const k of pick) {
    const v = inObj[k];
    if (typeof v === "string" && v.trim()) return truncate(v.replace(/\s+/g, " ").trim(), 78);
  }
  if (tool.rawInput) {
    const m = /"(path|pattern|command|url|query|prompt)"\s*:\s*"([^"]+)/.exec(tool.rawInput);
    if (m) return truncate(m[2], 78);
    return truncate(tool.rawInput.replace(/\s+/g, " ").trim(), 78);
  }
  return "";
}

// 跑动中那一列终端的行：think = 一段思考，say = 中间步骤的叙述，tool = 一次调用，
// out = 那次调用的输出。整段留在这里，不裁成一行 —— 前面的过程要能往上翻着看，
// 只有过长的正文按尾部截断。输出给的是开头几行：这一列是"看一眼在干什么"的地方，
// 被省掉的行数报出来，剩下的完整一份在右侧链路面板（模型读的仍是全文，那是另一条路）。
//
// 同一份构造服务两种宽度：对话里那一列按默认值裁（一列而已，读的是"在干什么"），
// 右侧链路面板传 FULL_ROWS 不裁 —— 那一列存在的理由就是"这里是个地方"，两边因此
// 是同一套内容、同一个顺序，只差在有没有被省下的行。
export type LiveRow = { kind: "think" | "say" | "tool" | "out"; text: string; state?: string; hidden?: number; callID?: string };

const LIVE_BODY = 4000;
const LIVE_OUT = 400;
const LIVE_OUT_LINES = 3;

export type RowCaps = { body: number; out: number; outLines: number };

const CLIPPED: RowCaps = { body: LIVE_BODY, out: LIVE_OUT, outLines: LIVE_OUT_LINES };

// 不裁任何一处：正文、输出行、每行宽度都放到无限。
export const FULL_ROWS: RowCaps = { body: Number.POSITIVE_INFINITY, out: Number.POSITIVE_INFINITY, outLines: Number.POSITIVE_INFINITY };

function keepTail(text: string, n: number): string {
  const s = text.trim();
  return n > 0 && s.length > n ? "… " + s.slice(-n) : s;
}

export function liveRows(nodes: TurnNode[], caps: RowCaps = CLIPPED, lang: string = detectLang()): LiveRow[] {
  const rows: LiveRow[] = [];
  // 中文界面下用「工具(...)」，英文界面保留 Tool(...)：括号里是工具名与参数原文，
  // 不改代码、命令或标识符，但前缀是界面文案，不该在中文思考过程里冒英文。
  const toolHead = normalizeLang(lang) === "zh" ? "工具" : "Tool";
  for (const n of nodes) {
    const p = n.part;
    if (p.type === "reasoning" || p.type === "text") {
      const s = keepTail(p.text || "", caps.body);
      if (s) rows.push({ kind: p.type === "reasoning" ? "think" : "say", text: s });
      continue;
    }
    if (!p.tool) continue;
    const args = summarize(p.tool);
    // 远程的那一次把机器名钉在工具名后面：跑动中这一列是最容易看错"在谁身上打字"的地方
    const host = hostOf(p.tool);
    const label = host ? `${p.tool.name}@${host}` : p.tool.name;
    rows.push({
      kind: "tool",
      text: `${toolHead}(${label}${args ? ` ${truncate(args, caps.out)}` : ""})`,
      state: p.tool.state,
      // 正在跑的那一行要配一只自己的结束按钮：整个回合的停会带走对话，
      // 单次的停把这一条掐掉、让模型看见结果继续说。
      callID: p.tool.callID,
    });
    const out = (p.tool.error || p.tool.output || "").trim();
    if (!out) continue;
    // 空行丢掉，缩进留着：栈和 JSON 靠左边的空格对齐，trim 掉就散了。
    const lines = out.split("\n").filter((l) => l.trim());
    const shown = lines.slice(0, caps.outLines).map((l) => truncate(l.replace(/\s+$/, ""), caps.out));
    if (!shown.length) continue;
    rows.push({
      kind: "out",
      text: shown.join("\n"),
      hidden: lines.length - shown.length,
      state: p.tool.state,
    });
  }
  return rows;
}
