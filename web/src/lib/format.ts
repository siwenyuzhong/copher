export function fmtTokens(n: number | undefined | null): string {
  const v = n || 0;
  if (v >= 1_000_000) return (v / 1_000_000).toFixed(v >= 10_000_000 ? 0 : 1) + "M";
  if (v >= 1000) return (v / 1000).toFixed(v >= 10_000 ? 0 : 1) + "k";
  return String(v);
}

export function fmtCost(n: number | undefined | null): string {
  const v = n || 0;
  if (v === 0) return "$0";
  if (v < 0.01) return "$" + v.toFixed(4);
  if (v < 100) return "$" + v.toFixed(2);
  return "$" + v.toFixed(0);
}

// 压缩进度：摘要的总长在模型停笔前是未知数，拿已生成的 token 数对一条渐近曲线
// （典型摘要 ~900 tokens 到 63%）换算成百分比，封顶 96 —— 剩下的 4% 留给
// compaction.completed 那一刻收口。一个 token 都没收到时返回 null，界面画
// 不定态扫动而不是一个假的 0%。
export function compactionPct(received?: number): number | null {
  if (!received) return null;
  return Math.min(96, Math.round(100 * (1 - Math.exp(-received / 900))));
}

export function fmtBytes(n: number): string {
  if (n < 1024) return n + " B";
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
  return (n / 1024 / 1024).toFixed(1) + " MB";
}

// 毫秒的一行显示：工具卡用它算一步耗时，思考过程按钮用它算一整轮。
export function fmtDur(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "";
  return ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(1)}s`;
}

// Go 的零值时间会原样序列化成 0001-01-01T00:00:00Z：那是"从没跑过"，
// 不是公元 1 年跑过，界面要显示空而不是 1/01/01。
function parseTime(iso?: string): Date | null {
  if (!iso) return null;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime()) || d.getUTCFullYear() <= 1) return null;
  return d;
}

export function fmtTime(iso?: string): string {
  const d = parseTime(iso);
  if (!d) return "";
  return d.toLocaleString(undefined, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

// 悬浮用的精确到秒：排期这一栏和会话里最后一条消息只差两三分钟时，只到分的显示分不出
// 到底是"没跑"还是"跑完了但界面没刷新"。
export function fmtExact(iso?: string): string {
  const d = parseTime(iso);
  if (!d) return "";
  return d.toLocaleString(undefined, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

export function fmtClock(iso?: string): string {
  const d = parseTime(iso);
  if (!d) return "";
  return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
}

// 回看历史时的时间：当天只给"时:分"，跨天补成"年-月-日 时:分"。相对说法（"3 天前"）
// 回答不了"到底是哪天"，而会话列表和消息头要的正是那一天。
export function fmtWhen(iso?: string): string {
  const d = parseTime(iso);
  if (!d) return "";
  const clock = d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  const now = new Date();
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  if (sameDay) return clock;
  const m = String(d.getMonth() + 1).padStart(2, "0");
  const day = String(d.getDate()).padStart(2, "0");
  return `${d.getFullYear()}-${m}-${day} ${clock}`;
}

export function relTime(iso?: string, zh?: boolean): string {
  const d = parseTime(iso);
  if (!d) return "";
  const t = d.getTime();
  const diff = Date.now() - t;
  const min = Math.round(diff / 60000);
  if (min < 1) return zh ? "刚刚" : "just now";
  if (min < 60) return zh ? `${min} 分钟前` : `${min}m ago`;
  const hr = Math.round(min / 60);
  if (hr < 24) return zh ? `${hr} 小时前` : `${hr}h ago`;
  const day = Math.round(hr / 24);
  if (day < 8) return zh ? `${day} 天前` : `${day}d ago`;
  return new Date(t).toLocaleDateString(undefined, { month: "short", day: "numeric" });
}

const LANG_BY_EXT: Record<string, string> = {
  ts: "typescript",
  tsx: "typescript",
  js: "javascript",
  jsx: "javascript",
  mjs: "javascript",
  cjs: "javascript",
  py: "python",
  go: "go",
  rs: "rust",
  rb: "ruby",
  java: "java",
  kt: "kotlin",
  c: "c",
  h: "c",
  cc: "cpp",
  cpp: "cpp",
  hpp: "cpp",
  cs: "csharp",
  php: "php",
  swift: "swift",
  sh: "bash",
  bash: "bash",
  zsh: "bash",
  fish: "bash",
  sql: "sql",
  json: "json",
  yaml: "yaml",
  yml: "yaml",
  toml: "ini",
  ini: "ini",
  xml: "xml",
  html: "xml",
  css: "css",
  scss: "scss",
  less: "less",
  md: "markdown",
  dockerfile: "dockerfile",
  tf: "haskell",
  lua: "lua",
  diff: "diff",
};

export function langOfPath(p: string): string {
  const base = p.split("/").pop() || "";
  const ext = base.includes(".") ? (base.split(".").pop() || "").toLowerCase() : "";
  if (/^dockerfile$/i.test(base)) return "dockerfile";
  return LANG_BY_EXT[ext] || "plaintext";
}

export function extOf(p: string): string {
  const base = p.split("/").pop() || "";
  const i = base.lastIndexOf(".");
  return i > 0 ? base.slice(i + 1).toLowerCase() : "";
}

export function shortRef(ref: string): string {
  if (!ref) return "";
  const parts = ref.split("/");
  return parts.length > 1 ? parts.slice(1).join("/") : ref;
}

// 路径的最后一段。反斜杠也算分隔符：Windows 上的 location 一样会进到侧栏的组头里来。
export function baseName(p: string): string {
  const segs = p.split(/[/\\]+/).filter(Boolean);
  return segs[segs.length - 1] || "";
}

// 一组路径的最长公共前缀（按整段比）。一个项目横跨几个子目录时，侧栏的组名要落在它们
// 共同的祖先上，而不是随便挑中一个子目录。返回 "" 表示无话可说，让调用方去退别的命名。
export function commonAncestor(paths: string[]): string {
  const list = paths.filter(Boolean);
  if (!list.length) return "";
  const split = list.map((p) => p.split(/[/\\]+/).filter(Boolean));
  const first = split[0];
  let n = 0;
  while (n < first.length && split.every((segs) => segs[n] === first[n])) n++;
  // 绝对路径丢掉开头的 / 会让 title 里那串假的相对路径骗人。
  return (/^[/\\]/.test(list[0]) ? "/" : "") + first.slice(0, n).join("/");
}

export function truncate(s: string, n: number): string {
  return s.length > n ? s.slice(0, n) + "…" : s;
}

export function prettyJSON(v: unknown): string {
  try {
    return JSON.stringify(v, null, 2);
  } catch {
    return String(v);
  }
}
