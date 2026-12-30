import { FULL_ROWS, liveRows } from "./process";
import { splitTurn, stepsOf, turnDuration, type Turn } from "./turns";
import type { Message, ToolPartState } from "./types";
import { fmtCost, fmtDur, fmtTokens } from "./format";
import { saveTextFile } from "./desktop";
import { detectLang, normalizeLang } from "./i18n";

// 回合详情的一键导出：把右侧那一格变成一个 .md 交到用户手里 —— 浏览器走 <a download>，
// 桌面壳（webview 是远程 origin，锚点下载不可靠）走 save_text_file 命令弹原生「另存为」。
// 收进文件的正文就是面板里那三格渲染的同一份数据，不另写一种讲法。

export type ExportSection = "answer" | "process" | "system" | "full";

const HEADINGS: Record<ExportSection, string> = {
  answer: "结论",
  process: "思考过程",
  system: "系统消息",
  full: "思考过程与结论",
};

// 与 MessageItem.tsx:392 的 textOf 同一件事，不引组件只搬逻辑：notice 卡片认前缀挑
// 图标与标题，导出只要正文全文。
function textOf(msg: Message): string {
  return (msg.parts || []).filter((p) => p && p.type === "text").map((p) => p.text || "").join("\n\n");
}

// 过程一格在面板里是 liveRows(FULL_ROWS) 的行渲染；导出也走它，让文件里的顺序、缩进、
// Tool(name args) 的外形都和屏幕上认得出是同一段。
function processText(nodes: ReturnType<typeof liveRows>): string {
  return nodes
    .map((r) => {
      if (r.kind === "out") {
        const lines = r.text.split("\n");
        return [`└ ${lines[0]}`, ...lines.slice(1).map((l) => `  ${l}`)].join("\n");
      }
      return r.text;
    })
    .join("\n");
}

function sectionText(turn: Turn, section: ExportSection): string {
  const { process, answer, stray } = splitTurn(turn);
  if (section === "answer") return answer.map((n) => n.part.text || "").filter(Boolean).join("\n\n");
  if (section === "system") {
    return stray.map((m) => textOf(m) || m.error || "").filter(Boolean).join("\n\n---\n\n");
  }
  const body = processText(liveRows(process, FULL_ROWS, normalizeLang(detectLang())));
  const metrics = metricsText(turn);
  const processBlock = metrics ? `${body}\n\n---\n\n${metrics}` : body;
  if (section === "full") {
    // 「一键下载思考过程」要的是整轮：先按屏幕顺序给过程，再单起一段放结论。
    // 两份都走各自 tab 的同一份文本，不另造一种讲法。
    const conclusion = answer.map((n) => n.part.text || "").filter(Boolean).join("\n\n");
    const chunks = [processBlock, conclusion].filter(Boolean);
    return chunks.join("\n\n---\n\n");
  }
  return processBlock;
}

// 回合总耗时常常是几分钟，fmtDur 只到秒，读起来是一长串小数；这里补一个分到秒的写法。
function fmtSpan(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "—";
  if (ms < 1000) return `${ms}ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(1)}s`;
  const m = Math.floor(s / 60);
  return `${m}m${String(Math.round(s % 60)).padStart(2, "0")}s`;
}

function stepMs(m: Message): number {
  const from = new Date(m.createdAt).getTime();
  const to = new Date(m.completedAt || m.createdAt).getTime();
  return Number.isFinite(from) && Number.isFinite(to) && to > from ? to - from : 0;
}

function toolMs(t: ToolPartState): number {
  if (!t.startedAt || !t.endedAt) return 0;
  const a = new Date(t.startedAt).getTime();
  const b = new Date(t.endedAt).getTime();
  return Number.isFinite(a) && Number.isFinite(b) && b > a ? b - a : 0;
}

// 过程一格末尾附一张账：每一步花了多久、吃了多少 token、跑了哪些工具各多久，最后一行
// 是整轮的合计。诊断"时间烧在哪、上下文涨在哪"靠的就是这张表，而不是再翻一遍正文。
// 老会话的消息没有 usage 字段，那一列退回 —，表照样成立。
function metricsText(turn: Turn): string {
  const steps = stepsOf(turn);
  if (!steps.length) return "";
  let input = 0;
  let output = 0;
  let cacheRead = 0;
  let cost = 0;
  let tools = 0;
  const rows: string[] = [];
  steps.forEach((m, i) => {
    const u = m.usage;
    if (u) {
      input += u.input;
      output += u.output;
      cacheRead += u.cacheRead;
      cost += u.cost;
    }
    const cellTools: string[] = [];
    for (const p of m.parts || []) {
      if (p && p.type === "tool" && p.tool) {
        tools++;
        const d = fmtDur(toolMs(p.tool));
        cellTools.push(d ? `${p.tool.name}(${d})` : p.tool.name);
      }
    }
    rows.push(
      `| ${i + 1} | ${fmtDur(stepMs(m)) || "—"} | ${u ? fmtTokens(u.input) : "—"} | ${u ? fmtTokens(u.output) : "—"} | ${cellTools.join(", ") || "—"} |`,
    );
  });
  const total = [`回合总耗时 ${fmtSpan(turnDuration(turn))}`, `输入 ${fmtTokens(input)}`, `输出 ${fmtTokens(output)}`];
  if (cacheRead > 0) total.push(`缓存读 ${fmtTokens(cacheRead)}`);
  total.push(`工具 ${tools} 次`);
  if (cost > 0) total.push(`成本 ${fmtCost(cost)}`);
  return [
    "## 耗时与用量",
    "",
    total.join(" · "),
    "",
    "| 步骤 | 耗时 | 输入 | 输出 | 工具(耗时) |",
    "| --- | --- | --- | --- | --- |",
    ...rows,
  ].join("\n");
}

// 单独导某一节时不立标题，正文自己就是全部。
function turnMarkdown(turn: Turn, section: ExportSection): string {
  return `${sectionText(turn, section)}\n`;
}

export function exportName(turn: Turn | null, section: ExportSection): string {
  const stamp = new Date().toISOString().slice(0, 10);
  return `回合详情-${stamp}-${HEADINGS[section]}.md`;
}

// 桌面壳与浏览器各自的一条落盘路：浏览器里没有壳，saveTextFile 自己退回锚点下载。
// 返回默认文件名，给 toast 报「已导出」。
export async function exportTurn(turn: Turn | null, section: ExportSection): Promise<string> {
  if (!turn) return "";
  const name = exportName(turn, section);
  const content = turnMarkdown(turn, section);
  await saveTextFile(content, name);
  return name;
}
