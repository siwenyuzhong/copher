import { create } from "zustand";
import { api, eventStreamURL, getToken, setToken as persistToken, setUnauthorizedHandler } from "@/lib/api";
import { reduceEvent } from "@/lib/stream";
import { detectLang, translate, LANG_KEY, type Key } from "@/lib/i18n";
import { autoPreviewable } from "@/lib/filekind";
import { fmtDur } from "@/lib/format";
import { notify } from "@/lib/desktop";
import { fetchRemoteHosts, type RemoteHostsPayload } from "@/lib/remote";
import type {
  AgentInfo,
  CopherEvent,
  FormRequest,
  Message,
  ModelInfo,
  PermissionRequest,
  Session,
  SessionView,
  TaskItem,
  Waiting,
} from "@/lib/types";

export type Panel = null | "models" | "skills" | "tools" | "mcp" | "jobs" | "audit" | "files" | "vcs" | "terminal" | "remote" | "settings" | "chain" | "preview" | "welcome";

// 三套主题：深浅两色是界面自己长出来的，Monokai 是从编辑器里带来的那一套（底色 #272822、
// 粉关键字黄字符串紫数字）。类型写成联合而不是 string，是为了让读存储的那一处（asTheme）
// 和首屏那段 boot 脚本白名单保持同一份真相：脚本只认这三个值，认不得的一律回落浅色。
export type Theme = "dark" | "light" | "monokai";

const asTheme = (v: unknown): Theme => (v === "dark" || v === "monokai" ? v : "light");

// 右侧那一列的两格：这一轮的结论，与走到它中间经过的思考与工具调用。
export type ChainTab = "answer" | "process" | "system";

export interface Toast {
  id: number;
  kind: "info" | "error" | "success";
  text: string;
}

interface CompactionState {
  active: boolean;
  last?: { tokens: number; contextTokens: number; window: number; summaryOf: number };
}

// 聊天里的一次工具调用把终端页指到哪一台：id 是终端本身，scope 是开它的对话（可能不是
// 眼下这段），cursor 是那一次调用在字节流里的起点。
export interface TerminalFocus {
  id: string;
  scope?: string;
  cursor?: number;
}

// 子智能体的实时足迹：只在流式期间存在，父工具卡的最终 output 才是权威记录。
// 按孩子的 sessionID 键控，rootCallID 只是归属索引：一次 subagent 调用的 tasks
// 数组里几个孩子共享同一个 rootCallID，键在它上面会互相盖掉。
export interface SubagentFeed {
  agent: string;
  rootCallID?: string;
  sessionID: string;
  text: string;
  trail: string[];
  // inflight 是孩子会话里还没出结果的调用，按 callID 各占一格。取代过去的单槽
  // current/args：孩子同一批并发三个调用时，后写的入参会把先写的那条从 live 行上
  // 擦掉，界面于是永远只报一个——"好几个在跑"这件事在数据里是分开的，只在槽上丢了。
  // 值里的 state 区分"在等它的波"（queued/streaming）和"正在做"（running）。
  inflight: Record<string, InflightCall>;
  // finished 是后端在孩子收尾时明发的"这轮完了"（kind=state）。复核不是工具调用，
  // 没有 done 状态的 part 可看，全靠这个信号把那一行从"运行中"翻成"已完成"。
  finished?: boolean;
  // waiting 是孩子此刻停在谁身上：它发起了一次批准请求或一张表单，正在等人。
  // 没有这一格，一个停在等人回答上的委派和一个正在干活的孩子长得一模一样 ——
  // 一个转圈的图标，加上一段谁也不会来答的沉默。requestID 是回答它的地址。
  waiting?: { kind: string; requestID: string; summary: string };
}

export interface InflightCall {
  tool: string;
  args: string;
  state: string;
}

// 把 in-flight 摊平成带 callID 的列表，顺序是"最近动过的那条在最后"：两处界面
// （父工具卡里的足迹、输入框上方的状态条）都要数并发，排序规则只写一次，免得各数
// 各的。写入时先把这一格摘掉再放回末尾，所以每一条入参流都会把它自己顶到最新。
export function inflightList(feed: SubagentFeed): (InflightCall & { callID: string })[] {
  return Object.entries(feed.inflight || {}).map(([callID, c]) => ({ callID, ...c }));
}

// touch 写入一格并把它挪到末尾（见 inflightList 的顺序承诺）。
function touch(map: Record<string, InflightCall>, callID: string, value: InflightCall): Record<string, InflightCall> {
  const rest: Record<string, InflightCall> = {};
  for (const k of Object.keys(map)) if (k !== callID) rest[k] = map[k];
  rest[callID] = value;
  return rest;
}

// 草稿的空壳：三处要复位（初值、离开草稿、落库后），统一从这里取，别各写一份字面量。
// 从不原地改它，只整体替换或展开，所以共享同一个对象是安全的。
const blankDraft = { agent: "", model: "", mode: "default" };

interface AppState {
  // 连接状态
  authed: boolean;
  needsToken: boolean;
  serverUp: boolean;
  version: string;
  workdir: string;
  project: string;
  bootError: string;

  // 目录数据
  models: ModelInfo[];
  agents: AgentInfo[];
  defaultAgent: string;
  configModel: string;
  sessions: Session[];
  // 【定时任务】那一列该重取了。会话里的 job 工具写完任务只能朝这条会话的流喊一声
  // （job.updated），面板自己那份 useFetch 看不见数据库的变化：给它一个版本号当依赖，
  // 收到事件就 +1，开着的那页自己会重新取。
  jobsRev: number;
  // 侧栏的置顶/归档标记，按会话 id 索引。摊在 Session 上会更顺手，但那两个标记就会在
  // 每一次 session.updated（带的是服务端 core.Session，里面没有它们）时被抹掉，而
  // deleteSession 要清两处 —— 一份真相不该有两个地方写。
  views: Record<string, SessionView>;
  // 远程服务器那一份清单。不跟着 boot 一起取：它的代价是在本机跑一次 ssh-add -l，而多数
  // 会话根本不连服务器。第一次有界面需要它（主机徽标、【服务器】那一列）才问一次。
  remote: RemoteHostsPayload | null;

  // 当前会话
  currentID: string | null;
  current: Session | null;
  // 未落库的草稿：点「新建会话」只置这个态，首次发送才 POST 出真会话。会话的工作区归属是
  // 建它那一刻 sidecar 的 -dir 钉死的，而切工作区会整页重载 —— 所以建得越早越容易钉错。
  drafting: boolean;
  draft: { agent: string; model: string; mode: string };
  messages: Message[];
  tasks: TaskItem[];
  permissions: PermissionRequest[];
  forms: FormRequest[];
  inbox: { promptID: string; text: string; delivery: string }[];
  subagents: Record<string, SubagentFeed>;
  compaction: CompactionState;
  lastSeq: number;
  // 别的会话正在等人的回答，按会话 id 索引（GET /api/pending）。一条流喂不起所有会话，
  // 看不见的问题就永远不会自己开口；这份清单是侧栏那颗「在等你回答」的唯一来源。
  awaiting: Record<string, Waiting>;

  // 界面
  theme: Theme;
  lang: string;
  sound: boolean;
  panel: Panel;
  // panel==="chain" 时这一列显示哪一轮、看的是哪一格：回合的 key（它第一条消息的 id）
  // 与 tab（结论 / 思考过程）
  chainTurn: string | null;
  chainTab: ChainTab;
  // panel==="preview" 时右侧预览的文件路径（write/edit 刚落盘的 markdown）。
  // previewMime 是只有 part 自己知道的类型提示：图片字节落在 blobs 目录里、文件名是无
  // 扩展名的 sha256，kindOf 从路径判不出它是 image/png。
  previewFile: string | null;
  previewMime: string | null;
  // 用户在思考框里往上翻看之前的过程。外层会话列与那一格是两个滚动容器，scroll 事件不
  // 冒泡，所以里面翻了、外面并不知道，仍会把整列拍回底部把人正在读的那几行推走 —— 这份
  // 意图必须由两处共用的一个 store 字段来说。
  scrollHold: boolean;
  // panel==="terminal" 时右侧那一列该接哪一台终端：从聊天里的终端卡片跳过来时带上，
  // cursor 是那一轮在字节流里的起点，能回放就回放，环形缓冲已经挤掉了就直说。
  terminalFocus: TerminalFocus | null;
  // 【审计】那一列按哪台机器过滤（从【服务器】那一列点「看留痕」过来时带上）。
  auditHost: string | null;
  sidebarOpen: boolean;
  toasts: Toast[];

  // 动作
  t: (k: Key, vars?: Record<string, string | number>) => string;
  boot: () => Promise<void>;
  reloadWorkspace: () => Promise<void>;
  submitToken: (t: string) => Promise<void>;
  clearToken: () => void;
  refreshSessions: () => Promise<void>;
  // 问一句"哪条会话正卡在没人回答的问题上"（GET /api/pending）。侧栏那颗标记的来源。
  refreshAwaiting: () => Promise<void>;
  refreshModels: () => Promise<void>;
  openSession: (id: string) => Promise<void>;
  beginDraft: () => void;
  patchDraft: (p: Partial<{ agent: string; model: string; mode: string }>) => void;
  patchSession: (id: string, body: Record<string, unknown>) => Promise<void>;
  deleteSession: (id: string) => Promise<void>;
  forkSession: (id: string, messageID?: string, title?: string) => Promise<void>;
  setView: (id: string, flags: { pinned?: boolean; archived?: boolean }) => Promise<void>;
  sendPrompt: (text: string, attachments?: any[], delivery?: string) => Promise<boolean>;
  cancelQueued: (promptID: string) => Promise<void>;
  interrupt: () => Promise<void>;
  killTool: (callID: string) => Promise<void>;
  wait: () => Promise<void>;
  compact: () => Promise<void>;
  replyPermission: (requestID: string, decision: string) => Promise<void>;
  replyForm: (formID: string, answers: Record<string, unknown>) => Promise<void>;
  setPanel: (p: Panel) => void;
  openChain: (turnKey: string, tab?: ChainTab) => void;
  // 面板内部换 tab 只改这一格：openChain 那颗按钮的"再点一次收回去"不该被 tab 带着走。
  setChainTab: (tab: ChainTab) => void;
  openPreview: (path: string, mime?: string) => void;
  // 翻思考框时按住/放开两处跟随（值没变就不写，滚动事件每帧都在）。
  setScrollHold: (v: boolean) => void;
  // 把终端页开到某一台终端上（聊天里的卡片点的就是这一个动作）。
  focusTerminal: (focus: TerminalFocus) => void;
  // 定位是一次性的：终端页接上去就该把它抹掉，否则下一次开这一列会再扑过去抢走选中的那台。
  clearTerminalFocus: () => void;
  // 【服务器】那一列与主机徽标共用的那份清单：take 一次，之后重取走 refreshRemote。
  ensureRemote: () => Promise<void>;
  refreshRemote: () => Promise<void>;
  // 【审计】那一列只看某台机器：从【服务器】那一列过来时开着面板带上过滤，
  // 而在审计列里点掉那颗叉只是改过滤，不该顺带把面板关掉再开一次。
  openAuditHost: (host: string) => void;
  setAuditHost: (host: string | null) => void;
  syncPrefs: () => void;
  setTheme: (v: Theme) => void;
  setLang: (v: string) => void;
  setSound: (v: boolean) => void;
  setSidebarOpen: (open: boolean) => void;
  toast: (text: string, kind?: Toast["kind"]) => void;
  dismissToast: (id: number) => void;
}

// ---- SSE 传输层（模块级：连接不属于 React 生命周期） ----
let es: EventSource | null = null;
let pending: CopherEvent[] = [];
let rafId = 0;
let batchTimer = 0;
let esRetryTimer: ReturnType<typeof setTimeout> | null = null;
let subscribedID: string | null = null;

// ---- 打字机平滑（模块级：和 EventSource 一样不属于 React 生命周期）----
// 第三方快模型常在一次网络读里吐回一大块文本：delta 原样进 store，画面就是
// 一帧跳出一大片，看着不像流式。超过阈值的 delta 只当场放第一截，余量挂进
// frags 按帧续放；message.updated 的权威快照负责收口——已收尾的 part 当场
// 对齐全文并丢队列，还在流的 part 把快照裁到"已经放出去"的前缀，余量接管。
interface Frag {
  messageID: string;
  field: "text" | "reasoning";
  rest: string;
}
const frags = new Map<string, Frag>();
// 正常逐 token 的增量短于这个数，不排队、保持原生节奏；只有大块才进打字机。
const SMOOTH_CHUNK = 48;

// 后台会话的轮询定时器。和 EventSource 一样是模块级：它服务的是"当前没在看的那些会话"，
// 跟任何一个组件的生命周期都无关。
let busyTimer: ReturnType<typeof setTimeout> | null = null;
// 排下去的那一档，用来判断"要不要改点"：忙起来时不能干等一条已经排好的慢心跳。
let busyEvery = 0;
const busyPollEvery = 4000;
// 空闲心跳：只为发现"某个会话刚在别处忙起来"。一次请求是一条本地 SQLite 列表查询，
// 所以它常年开着也不贵；6s 是"定时任务刚触发"到"侧栏那个点开始闪"的延迟上限。
const idlePollEvery = 6000;

function isBusy(s: Session): boolean {
  return s.status === "running" || s.status === "waiting";
}

// 刚落盘的写类工具：右侧预览面板跟着这些调用完成自动打开（格式范围见 autoPreviewable）
const MD_WRITE_TOOLS = ["write", "edit", "multi_edit"];

// 流式合成的 tool part 只有 rawInput（input 要等 message.updated 的权威快照），
// 两边都取一遍才不漏。
function rawPathOf(rawInput?: string): string | null {
  if (!rawInput) return null;
  const m = /"path"\s*:\s*"((?:[^"\\]|\\.)*)"/.exec(rawInput);
  if (!m) return null;
  try {
    return JSON.parse(`"${m[1]}"`) as string;
  } catch {
    return m[1];
  }
}

function previewWritePath(tool: { name: string; input?: Record<string, unknown>; rawInput?: string }): string | null {
  if (!MD_WRITE_TOOLS.includes(tool.name)) return null;
  const p = typeof tool.input?.path === "string" ? tool.input.path : rawPathOf(tool.rawInput);
  return p && autoPreviewable(p) ? p : null;
}

// 已经自动预览过的工具调用：同一次调用不重复顶开面板（用户手动关掉后也不再纠缠）。
// 换会话时清空，新一轮里的同名文件照样弹。
const previewedCalls = new Set<string>();

// 远程清单在进程里只该取一次：ensureRemote 会被好几个主机徽标同时叫到，标志位放在模块级
// 是因为 store 里每一个 get() 都看得到，而"这一份正在路上"不是界面的状态，没人要渲它。
let remoteFetching = false;

const THEMED = "copher_theme";
const SOUND_KEY = "copher_sound";
const SIDEBAR_KEY = "copher_sidebar";
// 侧栏折叠了哪几个项目组。存在 localStorage 而不是会话数据里：这是这台机器的浏览习惯,
// 不是这个会话的事实。键名放在这里，读它的是 Sidebar 自己的 useState（不能在初值里读）。
export const COLLAPSED_KEY = "copher_collapsed_projects";

export function readJSON<T>(key: string, fallback: T): T {
  if (typeof localStorage === "undefined") return fallback;
  const raw = localStorage.getItem(key);
  if (!raw) return fallback;
  try {
    return JSON.parse(raw) as T;
  } catch {
    return fallback;
  }
}

interface AgentsPayload {
  agents: Record<string, Omit<AgentInfo, "name">> | AgentInfo[];
  default: string;
}

// 服务端的 agent 表以名字为键，且 value 里没有 name 字段；internal 那几个
// （compaction、title）是流水线内部角色，不能让用户在界面上选中。
function agentList(raw: AgentsPayload["agents"]): AgentInfo[] {
  const entries = Array.isArray(raw)
    ? raw.map((a) => [String(a.name), a] as const)
    : Object.entries(raw || {});
  return entries
    .filter(([, v]) => (v as AgentInfo).mode !== "internal")
    .map(([name, v]) => ({ ...(v as object), name: name }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

// 提示音用一条常驻的音频线，而不是每回合新建一个 AudioContext：WebKit 按"创建时有没有
// 用户手势"决定这条线能不能直接出声，回合结束那一刻没有手势，新建的 ctx 可能一开口就是
// suspended，osc.start() 静默什么都不响。所以第一次点击/按键时解锁一次，之后只复用不 close。
let audioCtx: AudioContext | null = null;

function audio(): AudioContext | null {
  if (audioCtx) return audioCtx;
  try {
    const Ctor = window.AudioContext || (window as any).webkitAudioContext;
    if (!Ctor) return null;
    audioCtx = new Ctor();
  } catch {
    audioCtx = null;
  }
  return audioCtx;
}

// 挂在真实手势上：WebKit 只认在手势里开起来的音频线，所以用户第一次点击/按键就把这条线建
// 起来并 resume。之后整扇窗口都复用，beep 里再兜一次 resume（窗口进过后台可能又挂起了）。
function unlockAudio() {
  window.removeEventListener("pointerdown", unlockAudio);
  window.removeEventListener("keydown", unlockAudio);
  const ctx = audio();
  if (ctx && ctx.state !== "running") void ctx.resume();
}

function beep() {
  try {
    const ctx = audio();
    if (!ctx) return;
    // 常驻的线会随窗口进后台被挂起，回来时状态还是 suspended，不 resume 就又是一次不响
    if (ctx.state === "suspended") void ctx.resume();
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = "sine";
    osc.frequency.value = 660;
    gain.gain.setValueAtTime(0.0001, ctx.currentTime);
    gain.gain.exponentialRampToValueAtTime(0.08, ctx.currentTime + 0.02);
    gain.gain.exponentialRampToValueAtTime(0.0001, ctx.currentTime + 0.35);
    osc.connect(gain).connect(ctx.destination);
    osc.start();
    osc.stop(ctx.currentTime + 0.36);
    osc.onended = () => {
      osc.disconnect();
      gain.disconnect();
    };
  } catch {}
}

// 一轮结束的口播：提示音 + 系统通知。窗口在后台时提示音往往听不见（也受系统静音/专注模式
// 管），所以通知总是补一条。
function cueTurnEnd(sound: boolean, failed: boolean, t: (key: Key) => string) {
  if (sound) beep();
  void notify("Copher", t(failed ? "notify.failed" : "notify.done"));
}

export const useStore = create<AppState>((set, get) => {
  // 把一批事件归约进 store。delta 类事件走 rAF 合并，其余即时处理。
  function applyBatch() {
    rafId = 0;
    if (batchTimer) {
      clearTimeout(batchTimer);
      batchTimer = 0;
    }
    const batch = pending;
    pending = [];
    // 空批也要走一遭：打字机队列还挂着余量时，这一帧就是它的地盘。
    if (!batch.length && !frags.size) return;

    const st = get();
    let messages = st.messages;
    const patch: Partial<AppState> = {};
    let tasks = st.tasks;
    let permissions = st.permissions;
    let forms = st.forms;
    let inbox = st.inbox;
    let subagents = st.subagents;
    let compaction = st.compaction;
    let sessions = st.sessions;
    let current = st.current;
    let lastSeq = st.lastSeq;
    let jobsRev = st.jobsRev;
    let autoPreview: string | null = null;
    const notices: { level: string; text: string }[] = [];

    for (const ev of batch) {
      const d = ev.data || {};
      if (typeof ev.seq === "number" && ev.seq > lastSeq) lastSeq = ev.seq;

      switch (ev.type) {
        case "message.part.delta": {
          if (typeof d.delta === "string" && d.partID && d.messageID && d.delta) {
            const queued = frags.get(d.partID);
            if (queued) {
              // 这个 part 的队列还在放：新 delta 只能排在余量后面，顺序不能乱。
              queued.messageID = d.messageID;
              queued.rest += d.delta;
              break;
            }
            if (d.delta.length > SMOOTH_CHUNK) {
              const field: "text" | "reasoning" = d.field === "reasoning" ? "reasoning" : "text";
              messages = reduceEvent(messages, { ...ev, data: { ...d, delta: d.delta.slice(0, SMOOTH_CHUNK) } });
              frags.set(d.partID, { messageID: d.messageID, field, rest: d.delta.slice(SMOOTH_CHUNK) });
              break;
            }
          }
          messages = reduceEvent(messages, ev);
          break;
        }
        case "message.updated": {
          const snap = d as Message;
          // 快照是权威文本。队列为空时原样落库（对齐优先于平滑）；不为空时
          // 按 part 收口：done 的当场对齐、队列作废；还在流的裁到已放出的前缀，
          // 没放出去的部分转由队列继续。
          if (frags.size && snap && Array.isArray(snap.parts)) {
            for (const p of snap.parts) {
              if (!p || !p.id || !frags.has(p.id)) continue;
              if ((p.type === "text" || p.type === "reasoning") && p.state === "streaming") {
                const full = p.text || "";
                const shown = Math.min((messages.find((m) => m.id === snap.id)?.parts?.find((q) => q && q.id === p.id)?.text || "").length, full.length);
                p.text = full.slice(0, shown);
                frags.set(p.id, { messageID: snap.id, field: p.type as "text" | "reasoning", rest: full.slice(shown) });
              } else {
                frags.delete(p.id);
              }
            }
          }
          messages = reduceEvent(messages, ev);
          break;
        }
        case "tool.delta": {
          messages = reduceEvent(messages, ev);
          if (d.state === "done" && d.messageID && d.partID) {
            const msg = messages.find((m) => m.id === d.messageID);
            const part = (msg?.parts || []).find((p) => p && p.id === d.partID);
            const path = part?.tool ? previewWritePath(part.tool) : null;
            if (path) {
              const mark = `${d.messageID}:${d.partID}`;
              if (!previewedCalls.has(mark)) {
                previewedCalls.add(mark);
                autoPreview = path;
              }
            }
          }
          break;
        }
        case "subagent.delta": {
          const key = d.sessionID || d.rootCallID;
          if (!key) break;
          const payload = d.payload || {};
          const prev = subagents[key] || {
            agent: d.agent || "subagent",
            rootCallID: d.rootCallID || "",
            sessionID: key,
            text: "",
            trail: [],
            inflight: {},
          };
          const next = { ...prev, agent: d.agent || prev.agent, rootCallID: d.rootCallID || prev.rootCallID };
          // 一次调用在这一格里的坐标：孩子在同一批里并发三个调用，各自的 callID
          // 就是它们各自的那一格。没有 callID 的（合成事件、旧后端）落到 "_" 一格，
          // 那是今天单槽的行为，不算回归。
          const callID = typeof payload.callID === "string" && payload.callID ? payload.callID : "_";
          if (d.kind === "text" && typeof payload.delta === "string") {
            next.text = (prev.text + payload.delta).slice(-6000);
          } else if (d.kind === "tool") {
            // 孩子转上来的 tool.delta 有这几种形态：开一条（state=streaming，带工具
            // 名）、入参流（只有 delta）、真正执行的那一刻（state=running）、收尾
            // （state=done/error，带工具名）。前三者喂 in-flight，最后一种把这一跳压
            // 成足迹里的一条。queued 不在转发的清单里（排队的状态只随消息快照走，而快照
            // 不落在这条总线上），所以这一格会从 streaming 直接跳到 running。
            const state = typeof payload.state === "string" ? payload.state : "";
            const mine = prev.inflight[callID];
            if (state === "done" || state === "error") {
              const argCut = (mine?.args || "").replace(/\s+/g, " ").slice(0, 90);
              const toolName = (payload.tool as string) || mine?.tool || "tool";
              next.trail = [...prev.trail, `${toolName}${argCut ? " · " + argCut : ""} · ${state}`].slice(-40);
              const rest: Record<string, InflightCall> = {};
              for (const k of Object.keys(prev.inflight)) if (k !== callID) rest[k] = prev.inflight[k];
              next.inflight = rest;
            } else if (state) {
              next.inflight = touch(prev.inflight, callID, {
                tool: (payload.tool as string) || mine?.tool || "tool",
                args: mine?.args || "",
                state,
              });
            } else if (typeof payload.delta === "string") {
              next.inflight = touch(prev.inflight, callID, {
                tool: mine?.tool || (payload.tool as string) || "tool",
                args: ((mine?.args || "") + payload.delta).slice(-400),
                state: mine?.state || "streaming",
              });
            }
          } else if (d.kind === "state") {
            // 孩子收尾的明确信号：复核那一条没有 done 的父级 part 可对账，
            // 没有这一句就会"运行中"到下一回合开始。
            if (payload.state === "done" || payload.state === "idle") next.finished = true;
            next.inflight = {};
          } else if (d.kind === "waiting") {
            next.waiting = {
              kind: typeof payload.kind === "string" ? payload.kind : "wait",
              requestID: typeof payload.requestID === "string" ? payload.requestID : "",
              summary: typeof payload.summary === "string" ? payload.summary : "",
            };
          } else if (d.kind === "resumed") {
            next.waiting = undefined;
          }
          subagents = { ...subagents, [key]: next };
          break;
        }
        case "session.created":
        case "session.updated": {
          const s = d as Session;
          if (!s || !s.id) break;
          sessions = mergeSession(sessions, s);
          if (s.id === st.currentID) current = s;
          break;
        }
        case "session.deleted": {
          const id = d.sessionID || d.id;
          sessions = sessions.filter((s) => s.id !== id);
          if (id === st.currentID) {
            patch.currentID = null;
            patch.messages = [];
            closeStream();
          }
          break;
        }
        case "permission.requested": {
          const p = d as PermissionRequest;
          if (p && p.id && !permissions.some((x) => x.id === p.id)) permissions = [...permissions, p];
          break;
        }
        case "permission.replied": {
          permissions = permissions.filter((p) => p.id !== d.requestID && p.id !== d.id);
          break;
        }
        case "form.created": {
          const f = d as FormRequest;
          if (f && f.id && !forms.some((x) => x.id === f.id)) forms = [...forms, f];
          break;
        }
        case "form.replied": {
          forms = forms.filter((f) => f.id !== d.formID && f.id !== d.id);
          break;
        }
        case "task.updated": {
          const t = d.task as TaskItem;
          if (t && t.id) tasks = upsertTask(tasks, t);
          break;
        }
        case "job.updated": {
          // job 工具在对话里建/改/删了一条定时任务。任务本身不归这个会话管，所以这里
          // 只做两件事：让开着的那一列重取，和把这件事说给用户听。
          jobsRev++;
          const j = (d.job || {}) as { cron?: string; prompt?: string };
          const verb = d.action === "delete" ? get().t("jobs.removedByAgent") : d.action === "update" ? get().t("jobs.updatedByAgent") : get().t("jobs.createdByAgent");
          notices.push({ level: "info", text: `${verb} · ${j.cron || ""}${j.prompt ? ` · ${j.prompt}` : ""}` });
          break;
        }
        case "inbox.enqueued":
        case "inbox.steered": {
          // 取消排队复用同一条事件：actor.go 的 CancelQueued 会再发一次 inbox.enqueued，
          // 只带 promptID 和 cancelled。它说的是“这条没了”，不是“又来了一条”。
          if (d.cancelled) {
            inbox = inbox.filter((x) => x.promptID !== d.promptID);
            break;
          }
          const p = d.prompt || {};
          const item = { promptID: d.promptID || p.id || "", text: p.text || "", delivery: ev.type === "inbox.steered" ? "steer" : p.delivery || "queue" };
          if (item.promptID && !inbox.some((x) => x.promptID === item.promptID)) inbox = [...inbox, item];
          break;
        }
        case "inbox.consumed": {
          inbox = inbox.filter((x) => x.promptID !== d.promptID);
          break;
        }
        case "inbox.injected": {
          // 引擎一次把整批插话读进当前回合，载荷里是 promptIDs 数组（engine.go 的
          // injectSteers），没有单数 promptID。只按 promptID 过滤就一条也删不掉，
          // 那格“插话待读”会一直挂着——看起来正好像插话没生效、在排队。
          const ids = Array.isArray(d.promptIDs) ? d.promptIDs : [];
          const gone = new Set<string>([...ids, d.promptID].filter(Boolean));
          if (gone.size) inbox = inbox.filter((x) => !gone.has(x.promptID));
          break;
        }
        case "steer.forced": {
          // 插话终于被读到，是靠打断正在跑的那一步换来的。不说出来，界面里看到的
          // 就只是一次莫名的中断——而用户关心的恰恰是"它到底听没听见"。
          const waited = typeof d.waitedMS === "number" && d.waitedMS > 0 ? fmtDur(d.waitedMS) : "";
          notices.push({ level: "info", text: waited ? get().t("steer.forced", { waited }) : get().t("steer.forcedPlain") });
          break;
        }
        case "compaction.started": {
          compaction = { ...compaction, active: true };
          notices.push({ level: "info", text: get().t("usage.compacting") });
          break;
        }
        case "compaction.completed": {
          compaction = {
            active: false,
            last: {
              tokens: d.tokens || 0,
              contextTokens: d.contextTokens || 0,
              window: d.window || 0,
              summaryOf: d.summaryOf || 0,
            },
          };
          notices.push({ level: "info", text: get().t("usage.compacted", { n: d.messages || d.summaryOf || 0 }) });
          break;
        }
        case "turn.started": {
          // 上一回合的孩子要么已经交卷、要么随那一回合一起没了；feed 若留着，
          // 下一回合的"正在跑"那一条会把旧 trail 当成新工作接着显示。开一回合，
          // 清一次：这一格说的永远是"此刻"。
          subagents = {};
          break;
        }
        case "turn.failed": {
          notices.push({ level: "warn", text: d.error || "turn failed" });
          break;
        }
        case "session.idle": {
          if (current) current = { ...current, status: "idle" };
          sessions = sessions.map((s) => (s.id === st.currentID ? { ...s, status: "idle" } : s));
          break;
        }
        case "session.notice": {
          const text = d.message || d.text || "";
          if (text) notices.push({ level: d.level || "info", text });
          break;
        }
        case "session.resync": {
          void resync(st.currentID);
          break;
        }
        default:
          break;
      }
    }

    // 打字机滴放：每帧从队列放一小截，步长按余量自适应（约十余帧放完一批），
    // 小余量也有下限，慢模型的节奏不会被拖得比原生更磕绊。
    if (frags.size) {
      for (const [partID, f] of [...frags]) {
        if (!f.rest) {
          frags.delete(partID);
          continue;
        }
        const step = Math.max(6, Math.ceil(f.rest.length / 12));
        const take = f.rest.slice(0, step);
        f.rest = f.rest.slice(step);
        messages = reduceEvent(messages, {
          type: "message.part.delta",
          data: { messageID: f.messageID, partID, field: f.field, delta: take },
        });
      }
    }

    patch.messages = messages;
    patch.tasks = tasks;
    patch.permissions = permissions;
    patch.forms = forms;
    patch.inbox = inbox;
    patch.subagents = subagents;
    patch.compaction = compaction;
    patch.sessions = sessions;
    patch.current = current;
    patch.lastSeq = lastSeq;
    if (jobsRev !== st.jobsRev) patch.jobsRev = jobsRev;
    if (autoPreview) {
      patch.panel = "preview";
      patch.previewFile = autoPreview;
      // 刚落盘的文件有扩展名，kindOf 自己判得出来；留着上一份的类型提示只会盖住它。
      patch.previewMime = null;
    }
    set(patch as Partial<AppState>);

    for (const n of notices) get().toast(n.text, n.level === "warn" || n.level === "error" ? "error" : "info");
    // 这一批事件可能让某个后台会话变成"还在忙"（或不再忙），轮询的开关就跟着这里走。
    syncPoller();
    // 队列没放完就自己续一帧：事件流安静下来（最后一块 delta 早进来了）之后，
    // 渲染由打字机驱动，直到余量放干净。表也照 schedule 的路子补一只，
    // 后台标签页里 rAF 停摆时靠它继续滴。
    if (frags.size) {
      if (!rafId) rafId = requestAnimationFrame(applyBatch);
      if (!batchTimer) batchTimer = window.setTimeout(applyBatch, 160);
    }
  }

  function schedule(ev: CopherEvent) {
    // 回合结束的提示音和通知不能跟着 rAF 走：窗口不在前台时 requestAnimationFrame 是暂停的，
    // 事件明明从流里即时进来了，口播却要等你把窗口切回来才响 —— 而那时候已经不需要提醒了。
    // 这也正是"完成提示音从来没响过"的原因：一轮任务多半就在后台跑完。
    if (ev.type === "turn.finished" || ev.type === "turn.failed") {
      const { sound, t } = get();
      cueTurnEnd(sound, ev.type === "turn.failed", t);
    }
    pending.push(ev);
    if (!rafId) rafId = requestAnimationFrame(applyBatch);
    // rAF 之外补一只表：窗口退到后台时 requestAnimationFrame 整个停摆，事件堆在
    // pending 里等你切回来的那一帧一次画完 —— 这正是"思考过程一大片出现"的机制。
    // setTimeout 在后台仍会被执行（多半被节流到 ~1s 一次），增量就分批落地而不是
    // 攒成整坨；切回前台时下面那条 visibilitychange 再立即补画一帧。
    if (!batchTimer) batchTimer = window.setTimeout(applyBatch, 160);
  }

  // 回到前台的那一瞬间不值得等下一只表：pending 里最多 160ms 的增量当场画出来。
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) applyBatch();
    });
  }

  // 会话状态只有一个来源是服务端：一个在我们离开期间结束的回合，它的 session.updated
  // 发进了已经关掉的那条流，列表里那份 status 就永远停在 running。开一个会话时先问一次
  // 真实状态，别拿列表里的旧值当现状。
  async function refreshMeta(id: string): Promise<void> {
    try {
      const meta = await api<Session>(`/api/sessions/${id}`);
      set({ current: meta, sessions: mergeSession(get().sessions, meta) });
    } catch {
      // 留着列表里那份，至少标题和时间是对的
    }
  }

  async function resync(id: string | null) {
    if (!id) return;
    try {
      const [msgs, perms, formsRes, inboxRes, tasksRes, eventsRes] = await Promise.all([
        api<{ messages: Message[] }>(`/api/sessions/${id}/messages`),
        api<{ permissions: PermissionRequest[] }>(`/api/sessions/${id}/permissions`),
        api<{ forms: FormRequest[] }>(`/api/sessions/${id}/forms`),
        api<{ prompts: any[] }>(`/api/sessions/${id}/inbox`).catch(() => ({ prompts: [] })),
        // 任务清单读存储里的当前状态（和 CLI 同一个来源）。之前这里回放
        // events?after=0&limit=1000 的 task.updated：事件按 seq 升序取，长会话里
        // 只有最早一千条，后面的计划更新全落在窗口外——桌面画的是旧计划的残影，
        // CLI 画的却是完成的新计划，同一个会话两边对不上。
        api<{ tasks: TaskItem[] }>(`/api/sessions/${id}/tasks`).catch(() => ({ tasks: [] as TaskItem[] })),
        // 事件窗只要 lastSeq：SSE 从这里续读，一条增量都不会漏。
        api<{ events: CopherEvent[]; lastSeq: number }>(`/api/sessions/${id}/events?after=0&limit=1`).catch(() => ({ events: [], lastSeq: 0 })),
      ]);
      // 重同步拿的是存储里的权威全文：打字机队列里那些"已经发过但还没画完"的
      // 余量至此全部作废，继续滴只会把旧文本叠在新文本后面。
      frags.clear();
      set({
        messages: msgs.messages || [],
        permissions: perms.permissions || [],
        forms: formsRes.forms || [],
        inbox: (inboxRes.prompts || []).map((p: any) => ({ promptID: p.id || "", text: p.text || "", delivery: p.delivery || "queue" })),
        tasks: tasksRes.tasks || [],
        lastSeq: eventsRes.lastSeq || get().lastSeq,
      });
    } catch (e: any) {
      if (e?.status !== 401) get().toast(String(e?.message || e), "error");
    }
  }

  function openStream(id: string) {
    closeStream();
    subscribedID = id;
    const connect = () => {
      if (subscribedID !== id) return;
      const source = new EventSource(eventStreamURL(id, get().lastSeq));
      es = source;
      // 服务端不写 event: 行，一切类型都在 data.type 里 —— 只能统一监听 message
      source.onmessage = (e) => {
        try {
          schedule(JSON.parse(e.data) as CopherEvent);
        } catch {}
      };
      source.onerror = () => {
        source.close();
        es = null;
        if (subscribedID !== id) return;
        set({ serverUp: false });
        if (esRetryTimer) return;
        esRetryTimer = setTimeout(() => {
          esRetryTimer = null;
          set({ serverUp: true });
          connect();
        }, 2000);
      };
    };
    connect();
  }

  function closeStream() {
    if (es) {
      es.close();
      es = null;
    }
    subscribedID = null;
    if (esRetryTimer) {
      clearTimeout(esRetryTimer);
      esRetryTimer = null;
    }
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = 0;
    }
    pending = [];
    // 换会话/关流时打字机队列必须跟着清：留着，旧会话没放完的余量会滴进
    // 新会话的消息里（reduceEvent 找不到消息虽然不落笔，队列却永远清不空）。
    frags.clear();
  }

  // 后台回合只能靠轮询知道：一条流只送得到被订阅的那个会话，而给每个运行中的会话各开
  // 一条 EventSource 是不可行的 —— 浏览器对同一主机的并发连接只有个位数，会话列表、
  // 消息、面板请求会把它们占满，界面会直接卡住。
  //
  // 也不能只在"已经知道有会话在忙"时才拉：会话是在别处忙起来的（定时任务触发、另一个
  // 终端里的 TUI、第二个标签页），本地那份列表还说它空闲，于是"开始忙"这件事本身永远
  // 看不到——该闪的圆点会一直idle到用户手动刷新。所以空闲时也留一条慢心跳，它只负责发现。
  function syncPoller() {
    if (!get().authed) return; // 没登录时拉什么都回 401，别空转
    const { sessions, currentID } = get();
    const busy = sessions.some((s) => s.id !== currentID && isBusy(s));
    const every = busy ? busyPollEvery : idlePollEvery;
    if (busyTimer && busyEvery <= every) return; // 已排的程不比想要的慢，不动它
    if (busyTimer) clearTimeout(busyTimer);
    busyEvery = every;
    busyTimer = setTimeout(pollBackground, every);
  }

  async function pollBackground() {
    busyTimer = null;
    // 一次心跳问两件事：谁还在跑，以及谁在等人回答。后者不能等用户自己撞上去 ——
    // 一条卡在问题上的会话，在修好之前读起来就是"任务被悄悄打断了"。
    await Promise.all([get().refreshSessions(), get().refreshAwaiting()]);
    syncPoller();
  }

  let toastSeq = 1;

  return {
    authed: !!getToken(),
    needsToken: false,
    serverUp: true,
    version: "",
    workdir: "",
    project: "",
    bootError: "",

    models: [],
    agents: [],
    defaultAgent: "",
    configModel: "",
    sessions: [],
    jobsRev: 0,
    views: {},
    remote: null,

    currentID: null,
    current: null,
    drafting: false,
    draft: blankDraft,
    messages: [],
    tasks: [],
    permissions: [],
    forms: [],
    inbox: [],
    subagents: {},
    compaction: { active: false },
    lastSeq: 0,
    awaiting: {},

    // 初值写死，不读 localStorage：静态产物是构建时渲染的，客户端首帧必须逐字一致，
    // 否则 hydration 会对不上整棵文本树。真实偏好在 syncPrefs 里一次性补上。
    theme: "light",
    lang: "zh",
    sound: true,
    panel: null,
    chainTurn: null,
    chainTab: "answer",
    previewFile: null,
    previewMime: null,
    scrollHold: false,
    terminalFocus: null,
    auditHost: null,
    sidebarOpen: true,
    toasts: [],

    t: (k, vars) => translate(get().lang, k, vars),

    async boot() {
      // 首次真实手势时建并解锁 AudioContext（WebKit 只认手势里开的音频线）
      window.addEventListener("pointerdown", unlockAudio, { capture: true });
      window.addEventListener("keydown", unlockAudio, { capture: true });
      setUnauthorizedHandler(() => set({ needsToken: true, authed: false }));
      try {
        const health = await api<{ status: string; version: string }>("/healthz");
        set({ version: health.version, serverUp: true });
        const [config, models, agents, all, views] = await Promise.all([
          api<any>("/api/config"),
          api<{ models: ModelInfo[] }>("/api/models"),
          api<AgentsPayload>("/api/agents"),
          fetchSessions(),
          apiAllTenants<{ views: SessionView[] | null }>("/api/session-views"),
        ]);
        set({
          models: models.models || [],
          // 服务端的 agents 是以名字为键的对象，不是数组；name 字段要自己补
          agents: agentList(agents.agents),
          defaultAgent: agents.default || "",
          configModel: config.model || "",
          workdir: config.workdir || "",
          project: config.project || "",
          sessions: all,
          views: Object.fromEntries((views.views || []).map((v) => [v.sessionID, v])),
          authed: true,
          needsToken: false,
          bootError: "",
        });
        const urlSession = new URLSearchParams(location.search).get("session");
        // 开机自动接着聊哪一条，只认当前工作区的：这一列跨工作区摊开（共享一个库），过去
        // 兜底到 all[0]，于是"在 test 点了新建、切到 work"会把 test 那条空会话抱回来。
        const ofProject = (id?: string | null) =>
          id && all.some((s) => s.id === id && (!config.project || s.projectID === config.project));
        const mine = all.find((s) => !config.project || s.projectID === config.project);
        // URL 点名那条同样校验：切工作区会丢 ?session=，但手改地址和 webview 残留的旧 query 不会。
        const target = (ofProject(urlSession) ? urlSession : undefined) || mine?.id || null;
        // 当前工作区一条都没有时开一个草稿输入框，而不是留一片没有输入处的空态。
        if (target) await get().openSession(target);
        else get().beginDraft();
        // 一个会话都没有时 openSession 不会发生，心跳就没人开：而"某个会话被定时任务跑起来
        // 了"恰恰要靠自己发现。
        syncPoller();
        // 侧栏那颗「在等你回答」第一次不等心跳：开机就看见哪一条卡在谁身上。
        void get().refreshAwaiting();
        // 每次打开都先看到欢迎页。panel===null 的守卫是必需的：设置面板那颗「重试」直接调
        // boot()，不能一点重连就把用户正在看的那一列顶掉。
        if (get().panel === null) set({ panel: "welcome" });
      } catch (e: any) {
        if (e?.status === 401) {
          set({ needsToken: true, authed: false });
          return;
        }
        set({ bootError: String(e?.message || e), serverUp: false });
      }
    },

    // 壳在同一 origin 上换好了工作目录：整页导航会白一下并丢掉窗口里的一切，所以这里只把
    // 会话态清掉再走一遍 boot()。数据是新 sidecar 的，窗口、地址和已滚到的位置都不动。
    async reloadWorkspace() {
      get().beginDraft();
      await get().boot();
    },

    async submitToken(t: string) {
      persistToken(t.trim());
      set({ authed: true, needsToken: false });
      await get().boot();
    },

    clearToken() {
      persistToken("");
      set({ authed: false, needsToken: true });
    },

    // 只刷新后台会话。当前会话那一条由还开着的流负责，轮询回来的快照可能比刚收到的事件
    // 更旧，覆盖回去会让界面在 running 和 idle 之间来回跳。
    async refreshSessions() {
      const currentID = get().currentID;
      try {
        const res = await fetchSessionPage();
        const others = (res.sessions || []).filter((s) => s && s.id !== currentID);
        if (!others.length) return;
        set({ sessions: others.reduce((acc, s) => mergeSession(acc, s), get().sessions) });
      } catch {}
    },

    // 谁在等人回答。这一份不进开机那一串请求：侧栏那颗标记晚到几秒没关系，而它问的是
    // 此刻的状态，开机时那份立刻就会被下一次心跳换掉。
    async refreshAwaiting() {
      try {
        const res = await api<{ waiting: Waiting[] }>("/api/pending");
        const next: Record<string, Waiting> = {};
        for (const w of res.waiting || []) {
          if (w && w.sessionID) next[w.sessionID] = w;
        }
        set({ awaiting: next });
      } catch {
        // 拉不到就什么也不说：这个标记只是提示，不值得因为一次失败的请求在侧栏留假信号
      }
    },

    // 输入框下方的模型下拉读 store 这份列表，面板读它自己的 useFetch：增删成功后两边都要刷。
    async refreshModels() {
      try {
        const res = await api<{ models: ModelInfo[] }>("/api/models");
        set({ models: res.models || [] });
      } catch {}
    },

    async openSession(id: string) {
      if (get().currentID === id) return;
      // 真会话进来了，草稿就此作废：两处同时活着，输入框就不知道该改谁的状态。
      if (get().drafting) set({ drafting: false, draft: blankDraft });
      const listed = get().sessions.find((x) => x.id === id) || null;
      // 链路那一列认的是这一轮的消息，预览那一列认的是这个会话刚写的文件，换了会话都不
      // 在手上了，跟着关掉；欢迎页是"还没有会话"时才有的东西，有了会话同样让位。
      if (get().panel === "chain" || get().panel === "preview" || get().panel === "welcome") {
        set({ panel: null, chainTurn: null, previewFile: null, previewMime: null });
      }
      // 指着哪一台终端也是跟着会话走的：那台终端是上一段对话开的，换会话就不该还接着它。
      previewedCalls.clear();
      // current 先用列表里那份（可能是旧的），紧接着拿服务端的真值覆盖。不清成 null 是
      // 因为 ChatPanel/Composer 靠 current.status 判断"本轮进行中"，null 会闪一下空闲态。
      set({
        currentID: id,
        current: listed,
        terminalFocus: null,
        scrollHold: false,
        messages: [],
        tasks: [],
        permissions: [],
        forms: [],
        inbox: [],
        compaction: { active: false },
        lastSeq: 0,
      });
      history.replaceState(null, "", `/?session=${encodeURIComponent(id)}`);
      await Promise.all([refreshMeta(id), resync(id)]);
      openStream(id);
      syncPoller();
    },

    // 「新建会话」不落库，只开本地草稿：会话归属是建它那一刻 sidecar 的 -dir 钉死的，而切工作区
    // 必然重启加整页重载，一点按钮就建等于把归属押在"点的时候恰好开着哪个目录"上。
    beginDraft() {
      closeStream();
      const { defaultAgent, configModel, models } = get();
      const usable = models.filter((m) => m.ref && !m.hidden);
      // 新建会话默认选哪个模型：配置里那一个（服务端不会把测试用的离线模型报进来）。
      // 没有配置默认就落到下拉的第一项 —— 留一个空选择等于每条新会话都要先手动点一次，
      // 而"第一项"至少和用户在同一处看得见的是同一个东西，所以排序跟 Composer 那份
      // pickable 一致（按 ref），不用服务端 map 的遍历顺序（每次重启都可能换）。
      const first = [...usable].sort((a, b) => a.ref.localeCompare(b.ref))[0];
      const model = configModel || first?.ref || "";
      set({
        drafting: true,
        draft: { agent: defaultAgent || "", model, mode: "default" },
        currentID: null,
        current: null,
        messages: [],
        tasks: [],
        permissions: [],
        forms: [],
        inbox: [],
        compaction: { active: false },
        lastSeq: 0,
        panel: null,
        chainTurn: null,
        previewFile: null,
        previewMime: null,
        scrollHold: false,
      });
      // 草稿还没有 id，URL 里那个 ?session= 指的是别的会话，留着只会骗到下一次 boot。
      history.replaceState(null, "", "/");
      syncPoller();
    },

    patchDraft(p) {
      set({ draft: { ...get().draft, ...p } });
    },

    async patchSession(id, body) {
      try {
        const s = await api<Session>(`/api/sessions/${id}`, { method: "PATCH", body });
        set({ sessions: mergeSession(get().sessions, s) });
        if (get().currentID === id) set({ current: s });
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    async deleteSession(id) {
      try {
        await api(`/api/sessions/${id}`, { method: "DELETE" });
        const views = { ...get().views };
        delete views[id];
        set({ sessions: get().sessions.filter((s) => s.id !== id), views });
        if (get().currentID === id) {
          closeStream();
          set({ currentID: null, current: null, messages: [], permissions: [], forms: [], tasks: [] });
          history.replaceState(null, "", "/");
          // 删的是最后一条时给一个新的输入处，而不是退回"要点一下才有的"空态。列表是跨
          // 工作区摊开的，照 sessions[0] 挑可能把人带出当前目录，所以按当前 project 找。
          const project = get().project;
          const next = get().sessions.find((s) => !project || s.projectID === project);
          if (next) await get().openSession(next.id);
          else get().beginDraft();
        }
        // 删掉的可能是最后一个"还在忙"的后台会话，而这里没有事件会来告诉轮询该停了。
        syncPoller();
        get().toast(get().t("session.deleted"), "success");
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    async forkSession(id, messageID, title) {
      try {
        const s = await api<Session>(`/api/sessions/${id}/fork`, { method: "POST", body: { messageID, title } });
        set({ sessions: [s, ...get().sessions] });
        set({ currentID: null });
        await get().openSession(s.id);
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    // 置顶/归档：先照着要点的那颗按钮改界面，服务端不认再退回来。侧栏一长就在滚动列表里
    // 点，等一个来回再动会把手感做成"点了没反应"。
    async setView(id, flags) {
      const before = get().views[id];
      const next: SessionView = {
        sessionID: id,
        pinned: flags.pinned ?? before?.pinned ?? false,
        archived: flags.archived ?? before?.archived ?? false,
        updatedAt: new Date().toISOString(),
      };
      set({ views: { ...get().views, [id]: next } });
      try {
        const saved = await api<SessionView>(`/api/sessions/${id}/view`, {
          method: "PATCH",
          body: { pinned: flags.pinned, archived: flags.archived },
        });
        set({ views: { ...get().views, [id]: saved } });
      } catch (e: any) {
        const views = { ...get().views };
        if (before) views[id] = before;
        else delete views[id];
        set({ views });
        get().toast(String(e?.message || e), "error");
      }
    },

    // 返回"这条消息发出去了没有"：正文和附件是用户唯一输过的东西，发送失败时调用方要
    // 把它们放回输入框，而不是让一次网络抖动吞掉整段草稿。
    async sendPrompt(text, attachments, delivery) {
      let id = get().currentID;
      // 草稿在这里变成真会话：此刻 POST 不带 location/projectID，后端 manager.Create 按
      // 当前 serve -dir 落 project，所以它必然落在用户此刻所在的这个工作区。
      if (!id) {
        if (!get().drafting) return false;
        const { draft } = get();
        let s: Session;
        try {
          s = await api<Session>("/api/sessions", {
            method: "POST",
            body: { agent: draft.agent || undefined, model: draft.model || undefined, mode: draft.mode || undefined },
          });
        } catch (e: any) {
          get().toast(String(e?.message || e), "error");
          return false;
        }
        set({ sessions: [s, ...get().sessions] });
        await get().openSession(s.id);
        id = s.id;
      }
      try {
        await api(`/api/sessions/${id}/prompt`, {
          method: "POST",
          body: { text, attachments: attachments?.length ? attachments : undefined, delivery },
        });
      } catch (e: any) {
        if (e?.status === 409) get().toast("busy", "error");
        else get().toast(String(e?.message || e), "error");
        return false;
      }
      return true;
    },

    async cancelQueued(promptID) {
      const id = get().currentID;
      if (!id || !promptID) return;
      try {
        await api(`/api/sessions/${id}/inbox/${encodeURIComponent(promptID)}`, { method: "DELETE" });
        // 先删：取消的记账事件也发 inbox.enqueued（带 cancelled），但那是异步的，
        // 界面等它的话点一下没反应。少删一次也不会多出一条——那条事件会过滤掉。
        set({ inbox: get().inbox.filter((x) => x.promptID !== promptID) });
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    async interrupt() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/interrupt`, { method: "POST" });
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    // 掐断一次调用、不掐整个回合：模型看见的是这一条没了，对话继续。
    async killTool(callID: string) {
      const id = get().currentID;
      if (!id || !callID) return;
      try {
        await api(`/api/sessions/${id}/tools/${callID}/interrupt`, { method: "POST" });
        get().toast(get().t("tool.killSent"), "info");
      } catch (e: any) {
        // 404 是按钮慢了调用一步——它已经自己结束了，不是按钮坏了。
        if (e?.status === 404) get().toast(get().t("tool.killGone"), "info");
        else get().toast(String(e?.message || e), "error");
      }
    },

    async wait() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/wait?timeout=10m`, { method: "POST" });
        await resync(id);
      } catch (e: any) {
        if (e?.status !== 504) get().toast(String(e?.message || e), "error");
      }
    },

    async compact() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/compact`, { method: "POST" });
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    async replyPermission(requestID, decision) {
      const id = get().currentID;
      if (!id) return;
      set({ permissions: get().permissions.filter((p) => p.id !== requestID) });
      try {
        await api(`/api/sessions/${id}/permissions/${requestID}`, { method: "POST", body: { decision } });
        // 答完了就把侧栏那颗标记摘掉，别等下一次心跳才想起来这里已经有人回过话。
        void get().refreshAwaiting();
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    async replyForm(formID, answers) {
      const id = get().currentID;
      if (!id) return;
      set({ forms: get().forms.filter((f) => f.id !== formID) });
      try {
        await api(`/api/sessions/${id}/forms/${formID}`, { method: "POST", body: { answers } });
        void get().refreshAwaiting();
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    // 显式换面板或关掉，回合 key、预览文件、终端定位都要跟着清：不然切到别的面板那一帧，
    // 链路列会拿着上一轮的 key 渲出旧内容，预览列会闪一下上一份文件，终端列会去接上一台。
    setPanel(p) {
      set({
        panel: p,
        chainTurn: null,
        previewFile: p === "preview" ? get().previewFile : null,
        previewMime: p === "preview" ? get().previewMime : null,
        terminalFocus: p === "terminal" ? get().terminalFocus : null,
        auditHost: p === "audit" ? get().auditHost : null,
      });
    },

    // 开链路列要走这一步：panel 与 key 必须同一帧生效。同一回合、同一格再点一次是关掉
    // —— 这颗按钮是开关，不是单向的"查看"；换一格（结论↔思考过程）才是切过去。
    openChain(turnKey, tab = "answer") {
      const { panel, chainTurn, chainTab } = get();
      if (panel === "chain" && chainTurn === turnKey && chainTab === tab) {
        set({ panel: null, chainTurn: null });
      } else {
        set({ panel: "chain", chainTurn: turnKey, chainTab: tab });
      }
    },

    setChainTab(tab) {
      set({ chainTab: tab });
    },

    // mime 是给无扩展名的那份（图片字节落在 blobs 目录里，文件名是 sha256）用的类型提示，
    // 有扩展名的文件不传它，kindOf 自己判。
    openPreview(path, mime) {
      set({ panel: "preview", previewFile: path, previewMime: mime || null });
    },

    setScrollHold(v) {
      // 滚动事件每帧都在，值没变就不要惊动整棵树
      if (get().scrollHold !== v) set({ scrollHold: v });
    },

    // 聊天里的一次工具调用把人带到终端页的那一台终端上。定位是"接着这一轮读"：能回放
    // 就从那一次的起点开始放，环形缓冲已经挤掉了那段，服务端会在流里说一声丢了几个字节。
    focusTerminal(focus) {
      set({ panel: "terminal", chainTurn: null, previewFile: null, previewMime: null, terminalFocus: focus });
    },

    clearTerminalFocus() {
      set({ terminalFocus: null });
    },

    async refreshRemote() {
      try {
        set({ remote: await fetchRemoteHosts() });
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    // 徽标和【服务器】那一列都要这份清单，而它不像模型列表那样非取不可：拿它是本机跑一次
    // ssh-add -l。所以只在第一次有人要看时取，进程内不重复；取失败留着 null，下次再试。
    async ensureRemote() {
      if (get().remote || remoteFetching) return;
      remoteFetching = true;
      try {
        set({ remote: await fetchRemoteHosts() });
      } catch {
        // 静默：徽标没有环境色照样能说清是哪台机器，而【服务器】那一列自己会报错重试
      } finally {
        remoteFetching = false;
      }
    },

    openAuditHost(host) {
      set({ panel: "audit", chainTurn: null, previewFile: null, previewMime: null, terminalFocus: null, auditHost: host });
    },

    setAuditHost(host) {
      set({ auditHost: host });
    },

    // 只读不回写：用户没手动选过语言/主题时，不该替他把它钉死在存储里
    syncPrefs() {
      set({
        // asTheme 而不是直接把存储里的值当主题：认不出的值必须回到浅色，让 store 和首屏
        // 那段 boot 脚本白名单同一套规矩，否则界面渲成一个 data-theme 里没有的名字。
        theme: asTheme(readJSON<string>(THEMED, "light")),
        lang: detectLang(),
        sound: readJSON<boolean>(SOUND_KEY, true),
        sidebarOpen: readJSON<boolean>(SIDEBAR_KEY, true),
      });
    },

    setTheme(v) {
      set({ theme: v });
      localStorage.setItem(THEMED, JSON.stringify(v));
      document.documentElement.dataset.theme = v;
    },

    setLang(v) {
      set({ lang: v });
      localStorage.setItem(LANG_KEY, v);
      document.documentElement.lang = v === "zh" ? "zh-CN" : "en";
    },

    setSound(v) {
      set({ sound: v });
      localStorage.setItem(SOUND_KEY, JSON.stringify(v));
    },

    // 收起与否是布局偏好，不是这一页的选择：存起来，下次开窗口还在原位
    setSidebarOpen(open) {
      set({ sidebarOpen: open });
      localStorage.setItem(SIDEBAR_KEY, JSON.stringify(open));
    },

    toast(text, kind = "info") {
      const id = toastSeq++;
      set({ toasts: [...get().toasts, { id, kind, text }] });
      setTimeout(() => get().dismissToast(id), 4200);
    },

    dismissToast(id) {
      set({ toasts: get().toasts.filter((t) => t.id !== id) });
    },
  };
});

// 侧栏要看到所有工作区的会话，而不只是 serve -dir 那一个：projectID=* 让不带 scope 的
// master token 拿到全量（README 里 session-views / audit 也是这个约定）。
// 一把作用域受限的 key 问不到"全部租户"，服务端按设计直接 403 而不是悄悄改写成它自己
// 那一份（server.go 的 allow()）。为这个把整个界面顶起来不值得：认下来，之后都不再带 *。
let wildcard = true;

function withAllTenants(path: string): string {
  return path + (path.includes("?") ? "&" : "?") + "projectID=*";
}

async function apiAllTenants<T>(path: string): Promise<T> {
  if (!wildcard) return api<T>(path);
  try {
    return await api<T>(withAllTenants(path));
  } catch (e) {
    if ((e as { status?: number })?.status !== 403) throw e;
    wildcard = false;
    return api<T>(path);
  }
}

// 面板要跨工作区取数时用这条：与侧栏同一套 wildcard 语义 —— 一把作用域受限的 key
// 问不到"全部"，服务端按设计 403（server.go 的 allow()），届时 wildcard 关掉，
// 之后所有请求都只列本项目，不再反复撞那堵墙。
export function fetchAllTenants<T>(path: string): Promise<T> {
  return apiAllTenants<T>(path);
}

// showsAllTenants 回答"上面那个请求真的拿到全部了吗"，界面得据此说自己是全量还是
// 只有本工作区，不能让一句"没有定时任务"盖住别处的排期。
export function showsAllTenants(): boolean {
  return wildcard;
}

// 服务端一页最多给 200 条，所以按游标接着翻；最多这么多页，免得攒了几千条会话的库把
// 首屏挂住。
const SESSION_PAGE_SIZE = 200;
const SESSION_MAX_PAGES = 10;

async function fetchSessionPage(cursor = ""): Promise<{ sessions: Session[] | null; next?: string }> {
  const q = new URLSearchParams({ limit: String(SESSION_PAGE_SIZE) });
  if (cursor) q.set("cursor", cursor);
  return apiAllTenants(`/api/sessions?${q}`);
}

async function fetchSessions(): Promise<Session[]> {
  const out: Session[] = [];
  let cursor = "";
  for (let page = 0; page < SESSION_MAX_PAGES; page++) {
    const res = await fetchSessionPage(cursor);
    out.push(...(res.sessions || []));
    if (!res.next) break;
    cursor = res.next;
  }
  return out;
}

function mergeSession(list: Session[], s: Session): Session[] {
  const i = list.findIndex((x) => x.id === s.id);
  if (i < 0) return [s, ...list];
  const next = [...list];
  next[i] = { ...next[i], ...s };
  return next;
}

function upsertTask(tasks: TaskItem[], t: TaskItem): TaskItem[] {
  const i = tasks.findIndex((x) => x.id === t.id);
  let next: TaskItem[];
  if (i < 0) next = [...tasks, t];
  else {
    next = [...tasks];
    next[i] = t;
  }
  return next.sort((a, b) => (a.position ?? 0) - (b.position ?? 0));
}
