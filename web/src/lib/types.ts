// 与 internal/core/types.go 对齐的客户端类型

export interface Usage {
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
  cost: number;
  contextTokens?: number;
}

export interface Session {
  id: string;
  projectID: string;
  groupID?: string;
  location: string;
  parentID?: string;
  depth?: number;
  title: string;
  agent: string;
  model: string;
  mode?: string;
  status: string; // idle | running | waiting | error
  // 上一回合的结局：completed / failed / cancelled。后端 core.Session 有这个字段，
  // 侧栏用它给已结束的历史任务画绿点（成功）/红点（失败）。
  lastTurnOutcome?: string;
  revision: number;
  usage: Usage;
  createdAt: string;
  updatedAt: string;
}

// 侧栏的标记，对齐 internal/store/views.go —— 不在 core.Session 里，所以也不跟着
// 会话事件跑：没被标记过的会话在这里根本不存在，缺席就是「既没置顶也没归档」。
export interface SessionView {
  sessionID: string;
  pinned: boolean;
  archived: boolean;
  updatedAt: string;
}

// 与 internal/core/types.go 的 TerminalRef 对齐：一次工具调用挪进/看过的那个实时会话。
// 它是往程序自己的字节流里定位，而不是把输出再抄一份：终端页那份环带着渲染要的控制序列，
// 聊天里那份是模型读的正文，两边各留一份必然有一份会过期。
export interface TerminalRef {
  terminalID: string;
  // scope 是开这终端的那段对话，可能和写这行的对话不是同一个 —— 这个 ref 存在的意义
  // 正是把这件事说明白。
  scope?: string;
  host?: string;
  state?: string; // idle | running | exited
  // remoteSession 是远端那台机器上保住这个 shell 的 tmux 会话名：有它，用户在自己的
  // 终端里也能 attach 上去。
  remoteSession?: string;
  offsetStart: number;
  offsetEnd: number;
  cols?: number;
  rows?: number;
  startedAt?: string;
}

export interface ToolPartState {
  callID: string;
  name: string;
  input?: Record<string, unknown>;
  rawInput?: string;
  output?: string;
  error?: string;
  // queued 与 running 的分界是"这一条的波启动了没有"：参数完整、也放行执行了，
  // 但排在独占调用后面，就在 queued 待着。startedAt 只会在真正开跑那一刻被填上。
  state: string; // streaming | queued | running | done | error
  startedAt?: string;
  endedAt?: string;
  // terminal 只有 message.updated 那份权威快照才带：tool.delta 只报工具名和状态。
  terminal?: TerminalRef;
  // 这次调用开出来的子会话。它随消息落盘，重启后 ToolCard 仍能从这里给出跳转；
  // 实时 feed（store.subagents）只有流事件才有，冷启动是空的。
  subagents?: SubagentRef[];
}

export interface SubagentRef {
  sessionID: string;
  agent: string;
  id?: string;
}

export interface Part {
  id: string;
  type: string; // text | reasoning | tool | file
  text?: string;
  state?: string;
  tool?: ToolPartState;
  mime?: string;
  url?: string;
}

export interface Message {
  id: string;
  sessionID: string;
  role: string; // user | assistant | system | tool | synthetic | compaction
  agent?: string;
  model?: string;
  parts: Part[];
  error?: string;
  summaryOf?: number;
  createdAt: string;
  completedAt?: string;
  usage?: Usage;
}

export interface PermissionRequest {
  id: string;
  sessionID: string;
  action: string;
  resources: string[];
  title?: string;
  createdAt: string;
}

// 与 internal/session/manager.go 的 Waiting 对齐：一条会话正卡在没人回答的问题上。
// 浏览器一条流只喂得起一个会话，看不见的问题不会自己冒出来 —— 侧栏靠这一份给卡住的
// 会话挂一个「在等你回答」，而不是等用户自己撞上去。
export interface BackgroundTask {
  id: string;
  scope?: string;
  kind: "command" | "wait";
  label: string;
  state: "running" | "finished" | "failed" | "timeout" | "killed";
  pid?: number;
  timeoutMs?: number;
  seconds?: number;
  detail?: string;
  startedAt: string;
  finishedAt?: string;
}

export interface Waiting {
  sessionID: string;
  title: string;
  permissions: number;
  forms: number;
  watching: boolean;
  asking: string;
}

export interface FormOption {
  label: string;
  description?: string;
  value?: string;
}

export interface FormQuestion {
  id: string;
  header: string;
  prompt: string;
  options?: FormOption[];
  multiple?: boolean;
}

export interface FormRequest {
  id: string;
  sessionID: string;
  title?: string;
  questions: FormQuestion[];
  createdAt: string;
}

export interface ModelInfo {
  ref: string;
  provider?: string;
  name?: string;
  context: number;
  output?: number;
  reasoning?: boolean;
  reasoningEffort?: string;
  vision?: boolean;
  free?: boolean;
  // 测试用的离线模型带的标记：服务端不会把它报给列表，前端再挡一道。
  hidden?: boolean;
  inputCost?: number;
  outputCost?: number;
}

export interface AgentInfo {
  name: string;
  description?: string;
  mode?: string;
  [k: string]: unknown;
}

export interface ToolInfo {
  name: string;
  description: string;
  mutating: boolean;
  schema: unknown;
}

export interface SkillInfo {
  // id is the path-derived name a person types after @; name is the display
  // name from the frontmatter and may differ from it.
  id?: string;
  name: string;
  description?: string;
  path?: string;
  dir?: string;
  builtin?: boolean;
  [k: string]: unknown;
}

export interface McpServerInfo {
  name?: string;
  [k: string]: unknown;
}

export interface JobInfo {
  id: string;
  cron: string;
  prompt: string;
  sessionID?: string;
  mode?: string;
  agent?: string;
  model?: string;
  projectID?: string;
  workdir?: string;
  enabled: boolean;
  nextRun: string;
  lastRun?: string;
  lastResult?: string;
  createdAt: string;
  catchUp?: string;
  maxMissed?: number;
}

export interface AuditInfo {
  id: string;
  projectID: string;
  sessionID: string;
  action: string;
  resource?: string;
  // host names the machine a remote command ran on, empty for one that ran here.
  host?: string;
  // agent and model name the persona that asked, so a row is not anonymous.
  agent?: string;
  model?: string;
  decision: string;
  origin: string;
  // callID is the tool call this decision belongs to; the outcome lands on the
  // same row after the work, so the two halves are one line.
  callID?: string;
  // exitCode is filled in after the command reports back. ACP/Qoder tool calls
  // have no exit status, and a denied action never ran, so both stay undefined.
  exitCode?: number;
  createdAt: string;
}

export interface ApprovalInfo {
  id: string;
  projectID: string;
  action: string;
  resource: string;
  createdBy?: string;
  createdAt: string;
}

export interface FsEntry {
  name: string;
  path: string;
  dir: boolean;
  symlink?: boolean;
  size: number;
  modified: string;
}

export interface FsFile {
  path: string;
  content: string;
  offset: number;
  lines: number;
  size: number;
  truncated: boolean;
  binary: boolean;
}

export interface VcsStatus {
  [k: string]: unknown;
}

export interface VcsCommit {
  [k: string]: unknown;
}

export interface TaskItem {
  id: string;
  sessionID: string;
  subject: string;
  description?: string;
  status: string; // pending | in_progress | done | skipped
  position: number;
  blockedBy?: string[]; // ids this step waits on
}

// 哨兵 Bot 的一条处理记录，对齐 internal/core/types.go 的 SentryEvent。
// append-only：它说的是「我不在的时候它做了什么」，所以没有可改的字段。
export interface SentryEvent {
  id: string;
  projectID: string;
  sessionID: string;
  sessionTitle?: string;
  kind: "nudged" | "resolved" | "failed" | string;
  open?: TaskItem[];
  text?: string;
  round: number;
  createdAt: string;
}

// GET /api/sentry 的回答：开关、边界、上一次巡逻与本会话相关的记录一次给全。
export interface SentryState {
  events: SentryEvent[];
  enabled: boolean;
  available?: boolean;
  tick?: string;
  cooldown?: string;
  maxNudges?: number;
  last?: {
    at: string;
    scanned: number;
    nudged?: { sessionID: string; title: string; reason: string; open: number }[];
    skipped?: { sessionID: string; title: string; reason: string; open: number }[];
  };
}

export interface InboxPrompt {
  id?: string;
  text: string;
  delivery?: string;
  [k: string]: unknown;
}

// 浏览器上传的附件：字节走 base64 data，服务端自己识别图片 / PDF / 文本
export interface AttachmentDraft {
  kind: "file" | "image" | "text";
  name: string;
  mime: string;
  data: string;
  size: number;
}

// SSE 帧：core.Event = { seq, type, time, data }
export interface CopherEvent {
  seq?: number;
  type: string;
  time?: string;
  data?: any;
}
