import { create } from "zustand";
import { api, eventStreamURL, getToken, setToken as persistToken, clearAccountPassword, setAccountPassword, setUnauthorizedHandler, getBase, setBase, clearBase, apiURL, setApiLang, isManualToken, setManualToken } from "@/lib/api";
import { reduceEvent } from "@/lib/stream";
import { detectLang, translate, LANG_KEY, type Key } from "@/lib/i18n";
import { autoPreviewable } from "@/lib/filekind";
import { fmtDur } from "@/lib/format";
import { shortError } from "@/lib/errtext";
import { notify, getFcmToken, isDesktop, isMyGoShell, canPickWorkspaceDir, pickFolder, syncMyGoPrefs } from "@/lib/desktop";
import { fetchRemoteHosts, type RemoteHostsPayload } from "@/lib/remote";
import type {
  AgentInfo,
  BackgroundTask,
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

export type Panel = null | "models" | "skills" | "tools" | "mcp" | "jobs" | "sentry" | "workgroup" | "audit" | "files" | "vcs" | "terminal" | "remote" | "freetokens" | "settings" | "chain" | "preview" | "welcome" | "tree" | "flow" | "browser";

// 五套主题：深浅两色是界面自己长出来的，Monokai 是从编辑器里带来的那一套（底色 #272822、
// 粉关键字黄字符串紫数字），米色是 #e8e4d9 那张暖亚麻纸配蓝黑墨水，粉色是 #fdf2f7 樱花纸
// 配玫瑰粉。类型写成联合而不是 string，是为了让读存储的那一处（asTheme）和首屏那段 boot
// 脚本白名单保持同一份真相：脚本只认这几个值，认不得的一律回落浅色。
export type Theme = "dark" | "light" | "monokai" | "beige" | "pink";

const asTheme = (v: unknown): Theme =>
  v === "dark" || v === "monokai" || v === "beige" || v === "pink" ? v : "light";

// 右侧那一列的两格：这一轮的结论，与走到它中间经过的思考与工具调用。
export type ChainTab = "answer" | "process" | "system";

export interface Toast {
  id: number;
  kind: "info" | "error" | "success";
  text: string;
}

interface CompactionState {
  active: boolean;
  // 压缩跑动中的进度：startedAt 供界面自己走秒表，messages 是要折叠的条数，
  // received 是摘要已生成的 token 数（compaction.progress 节流送来的）。
  startedAt?: number;
  messages?: number;
  received?: number;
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
  // text 是孩子正文的完整累积（不再截尾）：对话框里要能在它的整个生命周期内上下
  // 滚动回看思考与输出，截成最后 6000 字就把早期内容抹掉了，滚动也无从谈起。
  text: string;
  // reasoning 是孩子思考通道的累积；与 text 分开存，对话框里标成「思考」一段。
  reasoning: string;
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
const blankDraft = { agent: "", model: "", mode: "default", location: "" };

interface AppState {
  // 连接状态
  authed: boolean;
  needsToken: boolean;
  serverUp: boolean;
  version: string;
  workdir: string;
  // 没选工作区的新任务会落在哪个目录：服务端把 os.TempDir 下的 copher-sessions 报上来，
  // 于是 /tmp 与 Windows 的 %TEMP% 是同一个答案，前端不用按平台猜。空串表示服务端没报
  // （老版本），此时草稿仍开在"没选工作区"上，等用户自己加一个。
  scratchWorkspace: string;
  project: string;
  bootError: string;
  // 登录后的账号信息（/api/auth/me）。token 登录/master token 登录时为 null，
  // 此时 A 区底部不画用户条；只有用户名登录（自己注册的账号）才有。
  authUser: { id: string; username: string; avatar?: string; nickname?: string } | null;
  // 账号登录失败时服务端给的理由（用户名或密码错误……）。登录页优先显示它；
  // bootError 在这条路径上会被 401 分支写成笼统的 unauthorized。
  authAccountError: string;
  // 服务端是否提供账号体系：true 时登录页显示用户名/密码表单，false 时退回旧的 token 卡片。
  authAccounts: boolean;
  connectionBase: string;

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
  // 未落库的草稿：点「新建会话」只置这个态，首次发送才 POST 出真会话。location 记的是
  // 在哪个工作区的「+」上开的草稿：空串交给后端按当前 serve -dir 落，非空则钉在那个目录。
  drafting: boolean;
  draft: { agent: string; model: string; mode: string; location: string };
  messages: Message[];
  // 首屏只拉会话尾部的消息窗口。historyAbove 记着服务端还有没有更早的，
  // 加载更早时把拿到的消息拼到 messages 前面 —— 2000 条的会话不再一次搬运 12 MB。
  historyAbove: boolean;
  tasks: TaskItem[];
  permissions: PermissionRequest[];
  forms: FormRequest[];
  inbox: { promptID: string; text: string; delivery: string }[];
  background: BackgroundTask[];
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
  splashEnabled: boolean;
  // 品牌标语：欢迎页与开屏动画共用，空串=使用内置 i18n 默认文案。
  tagline: string;
  // 金标徽章：A 区「新任务」按钮上方的自定义徽章内容，空串=不显示徽章（也不显示版本号）。
  goldBadge: string;
  // 3D 流水线是否随任务清单的出现自动弹出。关掉只是不弹这一列，动画本身还在：
  // 顶栏和任务条上的「执行流水线」按钮随时能手动打开。
  flowAuto: boolean;
  // 桌面壁纸：A=任务栏，B=对话框，C=设置页，三区各自独立。
  // image 是本地图片 data URL；clarity 0=完全被主题色盖住、100=原图；
  // position 是 background-position 的百分比，用来拖动选择展示图片的哪一部分。
  wallpaper: Record<"a" | "b" | "c", { image: string | null; clarity: number; position: [number, number] }>;
  // 关闭 C 区功能页后显示欢迎页，而不是让 B 区占满整个中间和右侧。
  welcomePersistent: boolean;
  // MyGo 桌面版：Bot群工作 入口是否开启。关闭后侧栏不再显示入口，面板也收起。
  workgroupEnabled: boolean;
  // A 列（左侧任务栏）的宽度，桌面端可拖右边缘调整；持久化到 localStorage。
  sidebarWidth: number;
  // C 列（含欢迎页）的宽度，桌面端可拖左边缘调整；持久化到 localStorage。
  panelWidth: number;
  // Bot群工作模式下群列（A 区右侧那一列）的宽度，两侧都可拖；持久化到 localStorage。
  workgroupColWidth: number;
  // 字体覆盖：空串=跟随内置栈。UI 字体喂 --font-sans-stack（菜单/标题/正文/输入框），
  // 代码字体喂 --font-mono-stack（代码块/文件预览/工具输出/终端）。
  fontUI: string;
  fontCode: string;
  // 字号百分比（100=默认）；与字体名配套，分别驱动界面与代码字号。
  fontUISize: number;
  fontCodeSize: number;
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
  // 图片弹窗预览：点聊天/预览里的图片时铺满窗口的放大层，与右侧面板互不干扰。
  lightbox: { path: string; mime: string | null; name: string } | null;
  // 切换会话时消息已清空、全文还在路上：这一帧若画空态引导图标会闪一下（长会话尤其
  // 明显），用这面旗子让聊天列改画骨架，resync 落地再撤。
  sessionLoading: boolean;
  // panel==="tree" 时右侧显示的树形目录根：点聊天里的结论路径时，以该文件所在目录为根。
  treeRoot: string | null;
  // 点的那一个文件：树从根沿路径自动展开到它并高亮，让人看见"路径的结构"而不只是父目录。
  treeFocus: string | null;
  // 用户在思考框里往上翻看之前的过程。外层会话列与那一格是两个滚动容器，scroll 事件不
  // 冒泡，所以里面翻了、外面并不知道，仍会把整列拍回底部把人正在读的那几行推走 —— 这份
  // 意图必须由两处共用的一个 store 字段来说。
  scrollHold: boolean;
  // panel==="terminal" 时右侧那一列该接哪一台终端：从聊天里的终端卡片跳过来时带上，
  // cursor 是那一轮在字节流里的起点，能回放就回放，环形缓冲已经挤掉了就直说。
  terminalFocus: TerminalFocus | null;
  // 哨兵Bot 那一列（panel === "sentry"）的开关真值：C 区标题带那颗按钮与正文里的
  // 滑块读同一份，null 表示还没读到服务端（此时两边都不画）。
  sentryEnabled: boolean | null;
  // 那一列正在跑一次巡逻：正文里的按钮与标题带那颗一起锁，不让连点排队。
  sentryScanning: boolean;
  // 从标题带发了「立即巡逻」后 +1：哨兵那一列见到它就重拉一次账目。
  sentryReload: number;
  // 【审计】那一列按哪台机器过滤（从【服务器】那一列点「看留痕」过来时带上）。
  auditHost: string | null;
  // 待发送的引用：点消息上的「引用」把那段话挂到输入框上方，随下一条消息以
  // blockquote 前缀发出。跟着会话走，换会话/开草稿即作废。
  quote: { name: string; text: string } | null;
  sidebarOpen: boolean;
  // 顶栏右半边那两个坑位：B 区（对话）与 C 区（功能面板）把自己的标题行 portal 到
  // 这里，于是窗口顶部只剩一行——收起按钮、会话标题、功能标题、交通灯同处一水平。
  // 两个不同的 DOM 节点各自装：元素引用不能进 React state 比较，会每次都「变」一次。
  topbarSlots: { chat: HTMLElement | null; panel: HTMLElement | null };
  // B 列实测宽度的版本号：page.tsx 的 ResizeObserver 每量到一次新的宽度就 +1，顶栏
  // 据此决定槽位是「吃掉剩余宽度」还是「跟着下面那列定宽」。宽度值本身走 CSS 变量，
  // 这里只负责让 React 知道该重算了。
  chatColTick: number;
  // A 区「工作区」分类里由用户自己加进来的目录（点「+」选的那几个）。传唤只存目录
  // 本身，不存派生的项目、会话分组：删一条会话、换一次工作目录都不应该把这些目录弄丢。
  workspaces: string[];
  // 这里存的只是「刚在对话框里选过」的目录。选中后的提示语放在 Sidebar 自己的 useState 里，
  // 不跟 "选到时本组件早就卸载了" 的卸载时序和全局提示档期打架。
  pickWorkspaceDir: () => Promise<string | null>;
  // 桌面版特有的「换目录」：壳弹原生目录框，选中的目录钉进草稿（并登记成一个分类）。
  // 返回 null 表示取消或不在壳里 —— 两条路调用方都不用分别处理。
  chooseDraftWorkspace: () => Promise<string | null>;
  // 手机端视图：当前停在哪个屏——"待办"（跨会话的审批与表单汇总，一屏全览）或
  // "任务"（会话列表与单会话对话）。桌面宽度不读这个字段，桌面布局原样不动。
  mobileTab: "home" | "tasks" | "settings";
  // 手机端首页跨会话拉取的待审批权限：权限请求自带 sessionID，审批时要能指定
  // 哪条会话，而不依赖当前选中会话（手机端首页可能还没打开任何会话）。
  mobilePermissions: PermissionRequest[];
  // 开屏动画：首帧恒 true（hydration 逐字一致），缩往右侧消失后由 endSplash 交棒欢迎页。
  splash: boolean;
  toasts: Toast[];

  // 动作
  t: (k: Key, vars?: Record<string, string | number>) => string;
  boot: () => Promise<void>;
  endSplash: () => void;
  reloadWorkspace: () => Promise<void>;
  submitToken: (t: string, manual?: boolean) => Promise<void>;
  // 用户名注册/登录：成功后把会话 token 经 submitToken 落库并 boot，与 token 登录同一条路。
  registerUser: (username: string, password: string, avatar?: string) => Promise<void>;
  loginUser: (username: string, password: string) => Promise<void>;
  setAvatar: (avatar: string) => Promise<void>;
  setNickname: (nickname: string) => Promise<void>;
  // 改密码要带当前密码：服务端用它挡掉拿到会话但不知道旧密码的人。
  changePassword: (currentPassword: string, newPassword: string) => Promise<void>;
  logoutUser: () => Promise<void>;
  clearToken: () => void;
  // 手机端远程连接：设好 base + token 后重新 boot。桌面端不用。
  connectRemote: (base: string, token: string) => Promise<void>;
  // 注册本机 FCM 设备到后端，让推送能送达。手机端连接成功后调用。
  registerDevice: () => Promise<void>;
  // 断开远程连接：清空 base，回到同源模式。
  disconnectRemote: () => Promise<void>;
  refreshSessions: () => Promise<void>;
  // 全量拉会话并替换本地列表（不是合并）——删除一条会话后必须靠它才会从列表消失。
  // 下拉刷新与手机 SSE 的会话增删改事件都走这里。
  refreshSessionsAll: () => Promise<void>;
  // 问一句"哪条会话正卡在没人回答的问题上"（GET /api/pending）。侧栏那颗标记的来源。
  refreshAwaiting: () => Promise<void>;
  refreshModels: () => Promise<void>;
  openSession: (id: string) => Promise<void>;
  // 主窗口收进后台（唤醒模式）时把长连接与心跳停掉，恢复时由 resumeSession 重连。
  suspendSession: () => void;
  // 不切会话地自愈当前会话：重拉消息/元数据并重连 SSE，清掉可能卡住的骨架屏。
  // 唤醒模式收起主窗口时 WKWebView 不触发 visibilitychange，SSE 静默死掉后
  // 恢复窗口需要壳显式发 ambient://resume 来走这里，而不是等前台自愈兜底。
  resumeSession: () => Promise<void>;
  // 把服务端更早的消息拼到当前列表前面。滚到顶时调，加载中/已到顶时直接返回。
  loadEarlier: () => Promise<void>;
  beginDraft: (location?: string) => void;
  // location 也在这里改：草稿开在系统临时目录上，换工作区就是在发送前换这条任务的目录。
  patchDraft: (p: Partial<{ agent: string; model: string; mode: string; location: string }>) => void;
  patchSession: (id: string, body: Record<string, unknown>) => Promise<void>;
  deleteSession: (id: string) => Promise<void>;
  deleteSessions: (ids: string[]) => Promise<void>;
  forkSession: (id: string, messageID?: string, title?: string) => Promise<void>;
  setView: (id: string, flags: { pinned?: boolean; archived?: boolean }) => Promise<void>;
  sendPrompt: (text: string, attachments?: any[], delivery?: string, context?: string) => Promise<boolean>;
  cancelQueued: (promptID: string) => Promise<void>;
  interrupt: () => Promise<void>;
  forceSteer: () => Promise<void>;
  killTool: (callID: string) => Promise<void>;
  wait: () => Promise<void>;
  compact: () => Promise<void>;
  replyPermission: (requestID: string, decision: string) => Promise<void>;
  replyForm: (formID: string, answers: Record<string, unknown>) => Promise<void>;
  // 手机端首页的跨会话审批：权限请求自带 sessionID，审批时直接指定会话，
  // 不必先把该会话设为当前会话。审批成功后同步刷新移动首页的待审批清单。
  replyPermissionFor: (sessionID: string, requestID: string, decision: string) => Promise<void>;
  setMobileTab: (tab: "home" | "tasks" | "settings") => void;
  // 手机端从会话详情返回：彻底关掉当前会话/草稿并清掉 URL 里的 ?session=，
  // 只切 tab 不够（drafting/URL 残留会让"返回"看起来没反应）。
  closeMobileSession: () => void;
  refreshMobilePermissions: () => Promise<void>;
  setPanel: (p: Panel) => void;
  openChain: (turnKey: string, tab?: ChainTab) => void;
  // 面板内部换 tab 只改这一格：openChain 那颗按钮的"再点一次收回去"不该被 tab 带着走。
  setChainTab: (tab: ChainTab) => void;
  openPreview: (path: string, mime?: string) => void;
  openLightbox: (path: string, mime?: string, name?: string) => void;
  closeLightbox: () => void;
  setSentryEnabled: (v: boolean | null) => void;
  toggleSentry: (on: boolean) => Promise<void>;
  setSentryScanning: (v: boolean) => void;
  bumpSentryReload: () => void;
  openTree: (root: string, focus?: string | null) => void;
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
  setQuote: (q: { name: string; text: string } | null) => void;
  // 撤回一条消息：后端真的删除，后续模型上下文与重启后都不再包含它。
  withdrawMessage: (sessionID: string, messageID: string) => Promise<void>;
  syncPrefs: () => void;
  setTheme: (v: Theme) => void;
  setLang: (v: string) => void;
  setSound: (v: boolean) => void;
  setSplashEnabled: (v: boolean) => void;
  setTagline: (v: string) => void;
  setGoldBadge: (v: string) => void;
  setFlowAuto: (v: boolean) => void;
  setWallpaper: (zone: "a" | "b" | "c", patch: Partial<{ image: string | null; clarity: number; position: [number, number] }>) => void;
  setWelcomePersistent: (v: boolean) => void;
  setWorkgroupEnabled: (v: boolean) => void;
  setSidebarWidth: (w: number) => void;
  setPanelWidth: (w: number) => void;
  setWorkgroupColWidth: (w: number) => void;
  setFontUI: (v: string) => void;
  setFontCode: (v: string) => void;
  setFontUISize: (v: number) => void;
  setFontCodeSize: (v: number) => void;
  setSidebarOpen: (open: boolean) => void;
  setTopbarSlot: (which: "chat" | "panel", el: HTMLElement | null) => void;
  bumpChatColTick: () => void;
  // A 区「工作区」分类：加的目录落 localStorage，不加不删就一直在；点一下即在该目录开草稿。
  addWorkspace: (dir: string) => void;
  removeWorkspace: (dir: string) => void;
  toast: (text: string, kind?: Toast["kind"]) => void;
  dismissToast: (id: number) => void;
  // 中止是否已经发出去、服务端是否应答了。运行中每一笔写入都走它：点了中止却停在
  // 转圈上，最要紧的是让人当场看见"这一下有没有发出去"，而不是等不到任何回音。
  halting: boolean;
  haltError: string;
  halt: () => Promise<void>;
}

// ---- SSE 传输层（模块级：连接不属于 React 生命周期） ----
let es: EventSource | null = null;
// 用户主动在登录页选「改用 API Token 登录」时置 false 以外的标记：boot 里的
// 「账号体系下残留 master token 要引到登录页」守卫据此放行手动粘贴的 token，
// 否则 token 登录会被守卫立刻清掉，变成死循环。
// 桌面壳把身份写在查询参数上（?shell=mygo），内联脚本首帧靠它给 <html> 上
// data-mygo，品牌名「Copher Pure」/标题栏布局都由它切。页面里每次改写地址栏
// （开/删会话、新建草稿）都只能带上自己的参数，不能把 shell 当噪音一并抹掉：
// 之后的刷新/重载会读不到它，Copher Pure 就退回成「Copher Aide」。
function keepShell(search = ""): string {
  const cur = typeof location !== "undefined" ? new URLSearchParams(location.search) : null;
  const next = new URLSearchParams(search);
  const shell = cur?.get("shell");
  if (shell && !next.has("shell")) next.set("shell", shell);
  const q = next.toString();
  return q ? `/?${q}` : "/";
}

let tokenLoginIntent = false;
// 账号登录（用户名/密码）失败时服务端给的真实理由。boot() 的 401 分支会写
// bootError="unauthorized"，把那句「invalid username or password」盖掉，登录页
// 于是永远只显示泛泛的 unauthorized（或干脆什么都不显示）。这里单独留一份，
// 由 loginUser/registerUser 写入，登录页优先读它；成功登录或换 token 登录时清空。
let accountError = "";
let pending: CopherEvent[] = [];
let rafId = 0;
let batchTimer = 0;
let esRetryTimer: ReturnType<typeof setTimeout> | null = null;
let subscribedID: string | null = null;
// 最近一次从流上收到事件的时刻，与 watchdog 共用（见 startStreamWatchdog）。
let lastEventAt = 0;
// 这次恢复问出来"服务端已经空闲"、而流上什么都还没补回来：下一次开流要重读一遍。
let streamBehind = false;

// 这次运行里已经被删掉的会话。删除之后仍可能有在途事件晚到（DELETE 走 HTTP，
// 事件走 SSE，两条路没有共同的顺序），而事件里带的是删除前那一份 session。
// 让它落到列表上，就正好把刚删掉的那条又放了回来。上限只是别让它一直涨。
const deletedSessions = new Set<string>();
function markDeleted(id: string) {
  deletedSessions.add(id);
  if (deletedSessions.size > 500) {
    for (const oldest of deletedSessions) {
      deletedSessions.delete(oldest);
      break;
    }
  }
}
// 删除请求失败时撤销乐观标记：那条会话还在服务端，下一次刷新得能把它带回来。
function unmarkDeleted(id: string) {
  deletedSessions.delete(id);
}

// ---- 移动端跨会话 SSE（模块级：长连接不属于 React 生命周期）----
// 手机连上远程 copher serve 后，保持一条到 /api/mobile/events 的长连接。
// 权限请求一产生，后端经此连接推送，收到即刷新审批首页，不依赖任何境外推送服务。
// EventSource 不能加 Authorization header，token 走 query（后端 auth 中间件已支持）。
let mobileEs: EventSource | null = null;

function openMobileSSE() {
  closeMobileSSE();
  const base = getBase();
  if (!base) return; // 桌面端同源模式不开移动端通道
  const token = getToken();
  if (!token) return;
  const url = `${apiURL("/api/mobile/events")}?token=${encodeURIComponent(token)}`;
  try {
    const src = new EventSource(url);
    src.onmessage = (e) => {
      try {
        const ev = JSON.parse(e.data);
        const st = useStore.getState();
        if (ev?.type === "permission.requested") {
          // 审批到达的信号：刷新待审批清单与等待状态。
          void st.refreshAwaiting();
          void st.refreshMobilePermissions();
        } else if (
          ev?.type === "session.deleted" ||
          ev?.type === "session.created" ||
          ev?.type === "session.updated"
        ) {
          // 会话在别处（桌面端）增删改：全量替换本地列表，删掉的当场消失。
          // 跨会话的事件不会走当前对话那条流，只有这条手机长连接能看到。
          void st.refreshSessionsAll();
        }
      } catch {
        // 忽略非 JSON 行（心跳、resync 等）
      }
    };
    src.onerror = () => {
      // EventSource 自动重连，无需手动处理；连接断开时由 closeMobileSSE 清理。
    };
    mobileEs = src;
  } catch {
    // EventSource 不可用或 URL 非法：静默跳过，不影响主流程。
  }
}

function closeMobileSSE() {
  if (mobileEs) {
    mobileEs.close();
    mobileEs = null;
  }
}

// ---- 后台会话的轮询定时器。和 EventSource 一样是模块级：它服务的是"当前没在看的那些会话"，
// 跟任何一个组件的生命周期都无关。
let busyTimer: ReturnType<typeof setTimeout> | null = null;
// 排下去的那一档，用来判断"要不要改点"：忙起来时不能干等一条已经排好的慢心跳。
let busyEvery = 0;
const busyPollEvery = 4000;
// 空闲心跳：只为发现"某个会话刚在别处忙起来"。一次请求是一条本地 SQLite 列表查询，
// 所以它常年开着也不贵；6s 是"定时任务刚触发"到"侧栏那个点开始闪"的延迟上限。
const idlePollEvery = 6000;

// 首屏拉多少条消息。一个会话平均十来个 block/条消息，80 条已经能铺满几屏，
// 而两千条的会话是十几兆 —— 首屏只背尾部这一窗，剩下的滚到顶再要。
const FIRST_PAGE = 80;
// 手机端首屏多要一截。窄屏一屏放得下好几个 block，80 条消息往往一屏刚填满就到底，
// 而再往下滚就是一条外网 RTT 的空白；服务端已经压了 gzip，多要这几百毫秒的字节
// 比多等一次往返便宜。
const FIRST_PAGE_TOUCH = 200;
// 首屏页大小。手机经代理走外网，多翻一次页就是多等一个 RTT，所以只按触屏/窄屏
// 区分：桌面窗口拉得再窄也仍按 80 条，不为了手机把桌面拖慢。
function firstPageSize(): number {
  const touch =
    typeof window !== "undefined" &&
    !!(window.matchMedia?.("(pointer: coarse)")?.matches || window.matchMedia?.("(max-width: 767px)")?.matches);
  return touch ? FIRST_PAGE_TOUCH : FIRST_PAGE;
}
// 向上取更早消息时一次要多少条。别一次拉几百条：滚到顶一页就把大半段历史
// 塞进 DOM，视口会像"闪到最开始"。每次只接一屏左右，用户使劲上翻时逐页往回接。
const EARLIER_PAGE = 40;
// loadEarlier 的重入锁：滚轮抖一下会连着触发几次，只该有一次请求在飞。
let loadingEarlier = false;

// 切会话是一个人能直接感知的等待，所以整条链路要能被作废：点了另一条，上一条还
// 在路上的消息请求就没有意义了（回来也会被 currentID 守卫丢掉），留着它只会占住
// 同源那几条连接，让真正要看的那条排在它后面。signal 一 abort，fetch 立刻结束。
let loadCtl: AbortController | null = null;
function beginLoad(): AbortSignal {
  loadCtl?.abort();
  loadCtl = new AbortController();
  return loadCtl.signal;
}

// 主窗口收进后台（唤醒模式）时挂起：隐藏的 webview 里再跑 SSE 重连和心跳只是空转，
// 而且连接被系统悄悄掐断后页面收不到任何信号。恢复时由 resumeSession 统一重拉重连。
let suspended = false;

// 一次 setTimeout(0) 实际被调度了多久。它在主线程被占满、或系统把整个进程降频
// （App Nap / 后台节流）时会从 1ms 涨到几百甚至上千毫秒 —— 这是"页面没坏但就是慢"
// 最直接的指纹，所以跟着慢切换一起报上去。
function timerDrift(): Promise<number> {
  return new Promise((resolve) => {
    const t = performance.now();
    setTimeout(() => resolve(performance.now() - t), 0);
  });
}

// 切会话慢到人能察觉时，把四段耗时交给服务端日志（/api/client-log）。以后用户说"慢"，
// 日志里就能直接看出是请求没发出去、还是发出去等回包、还是数据到了画不出来。
// 正常切换（<400ms）一声不响，不产生任何额外请求。
function reportSlowSwitch(fields: Record<string, number | string | boolean>) {
  if (Number(fields.total ?? 0) < 400) return;
  void api("/api/client-log", {
    method: "POST",
    body: {
      event: "session.switch.slow",
      ...fields,
      ua: typeof navigator !== "undefined" ? navigator.userAgent : "",
    },
    timeout: 5000,
  }).catch(() => {});
}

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
let themeFrame = 0;
const SOUND_KEY = "copher_sound";
const BADGE_KEY = "copher_gold_badge";
const SPLASH_KEY = "copher_splash";
const TAGLINE_KEY = "copher_tagline";
const SIDEBAR_KEY = "copher_sidebar";
const FLOW_AUTO_KEY = "copher_flow_auto";
const WALLPAPER_KEY = "copher_wallpaper_v2";
const WELCOME_PERSISTENT_KEY = "copher_welcome_persistent";
const WORKGROUP_ENABLED_KEY = "copher_workgroup_enabled";
const SIDEBAR_WIDTH_KEY = "copher_sidebar_width";
const WORKGROUP_COL_WIDTH_KEY = "copher_workgroup_col_width";
const PANEL_WIDTH_KEY = "copher_panel_width";
// A 列（左侧任务栏）的拖动范围与默认宽度：260 是它一直以来的定宽，往下留到 208
// 还能放下「工作区」那几个字的分类头，往上不比旧版窄屏断点更宽，免得对话列被挤没。
export const SIDEBAR_WIDTH_MIN = 208;
export const SIDEBAR_WIDTH_MAX = 420;
export const SIDEBAR_WIDTH_DEFAULT = 260;
// 工作群模式下并排在 A 区右侧的那一列（群成员 / 群任务 / 内置 Bot）的宽度：两侧都能拖，
// 默认 320 是它一直以来的定宽；往下留到 260 仍放得下 Bot 名 + 能力徽标一行，
// 往上到 560 再多就把对话列挤没了。
export const WORKGROUP_COL_WIDTH_MIN = 260;
export const WORKGROUP_COL_WIDTH_MAX = 560;
export const WORKGROUP_COL_WIDTH_DEFAULT = 320;
// C 列宽度拖动范围：太窄面板读不了，太宽挤压对话列。
export const PANEL_WIDTH_MIN = 280;
export const PANEL_WIDTH_MAX = 760;
// 默认取用户当前拖动后的宽度 352（原先 440）；新装/清缓存后也保持同样的布局。
export const PANEL_WIDTH_DEFAULT = 352;

type WallpaperZone = "a" | "b" | "c";
type WallpaperConfig = { image: string | null; clarity: number; position: [number, number] };
const DEFAULT_WALLPAPER: Record<WallpaperZone, WallpaperConfig> = {
  a: { image: null, clarity: 35, position: [50, 50] },
  b: { image: null, clarity: 35, position: [50, 50] },
  c: { image: null, clarity: 35, position: [50, 50] },
};

// 壁纸写盘去抖：图片是 base64 data URL，三区合起来可能好几 MB，JSON.stringify +
// localStorage.setItem 在主线程上同步执行。清晰度滑块每拖一个像素就写一次的话，
// 每次都要把这几 MB 重新序列化一遍，掉帧、百分比跟不上手。这里把写盘延迟到
// 停止拖动之后；store 本身照旧立即更新，百分比与壁纸仍然逐帧跟手。
let wallpaperSaveTimer: ReturnType<typeof setTimeout> | null = null;

function writeWallpaper() {
  try {
    localStorage.setItem(WALLPAPER_KEY, JSON.stringify(useStore.getState().wallpaper));
  } catch {
    // 图片 data URL 较大，私密模式/配额满时写不进去：这一会话里仍生效，不打断用户
  }
}

// 窗口在去抖窗口内被关掉时，定时器来不及跑；pagehide 上把待写的一份补上。
function flushWallpaper() {
  if (!wallpaperSaveTimer) return;
  clearTimeout(wallpaperSaveTimer);
  wallpaperSaveTimer = null;
  writeWallpaper();
}

function readWallpaper(): Record<WallpaperZone, WallpaperConfig> {
  const raw = readJSON<unknown>(WALLPAPER_KEY, null);
  if (!raw || typeof raw !== "object") return DEFAULT_WALLPAPER;
  const zones = raw as Partial<Record<WallpaperZone, Partial<WallpaperConfig>>>;
  const result = { ...DEFAULT_WALLPAPER };
  for (const zone of ["a", "b", "c"] as const) {
    const v = zones[zone];
    if (!v) continue;
    const pos = Array.isArray(v.position) && v.position.length === 2
      ? [Number(v.position[0]) || 50, Number(v.position[1]) || 50] as [number, number]
      : [50, 50] as [number, number];
    result[zone] = {
      image: typeof v.image === "string" ? v.image : null,
      clarity: typeof v.clarity === "number" ? Math.max(0, Math.min(100, Math.round(v.clarity))) : 35,
      position: pos,
    };
  }
  return result;
}
const FONT_UI_KEY = "copher_font_ui";
const FONT_CODE_KEY = "copher_font_code";
// 字号按百分比存（100 = 默认），与字体名一样落在本地：这是这台机器的阅读习惯，
// 不该塞进服务端会话数据。栈另存一份给首屏 boot 脚本用（见下）。
const FONT_UI_SIZE_KEY = "copher_font_ui_size";
const FONT_CODE_SIZE_KEY = "copher_font_code_size";
export const FONT_SIZE_DEFAULT = 100;
// 字号进度条范围：1%–150%，100% 即默认字号（缩放 1.0），所以默认值下既有布局不变。
export const FONT_SIZE_MIN = 1;
export const FONT_SIZE_MAX = 150;
export function normalizeFontSize(v: unknown): number {
  return typeof v === "number" && Number.isFinite(v)
    ? Math.max(FONT_SIZE_MIN, Math.min(FONT_SIZE_MAX, Math.round(v)))
    : FONT_SIZE_DEFAULT;
}
// 解析好的整段栈另存一份：首屏绘制前的 boot 脚本没有本文件的函数可用，
// 直接读它落地，省得把拼栈规则在 layout 里再抄一遍（layout.tsx 里是同样的键名）。
const FONT_UI_STACK_KEY = "copher_font_ui_stack";
const FONT_CODE_STACK_KEY = "copher_font_code_stack";

const SANS_FALLBACK = `-apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif`;
const MONO_FALLBACK = `ui-monospace, "SF Mono", Menlo, Consolas, "PingFang SC", monospace`;

// 用户填的字体名后面补上兜底栈：缺字形时逐字回退到系统字体，而不是浏览器的默认衬线。
type FontSlot = "ui" | "code";
export function fontStack(raw: string, slot: FontSlot): string {
  const v = raw.trim();
  if (!v) return "";
  const fallback = slot === "ui" ? SANS_FALLBACK : MONO_FALLBACK;
  return `${v}, ${fallback}`;
}

function applyFonts(uiRaw: string, codeRaw: string, uiSize: number, codeSize: number) {
  if (typeof document === "undefined") return;
  const root = document.documentElement;
  const ui = fontStack(uiRaw, "ui");
  const code = fontStack(codeRaw, "code");
  if (ui) root.style.setProperty("--font-sans-stack", ui);
  else root.style.removeProperty("--font-sans-stack");
  if (code) root.style.setProperty("--font-mono-stack", code);
  else root.style.removeProperty("--font-mono-stack");
  // 百分比缩放：字号写在 html 上，下面所有用 px 钉死的字号都经 html 的
  // font-size 换算（1rem = 16px * 缩放），对照默认 100% 不改变任何现有排版。
  root.style.setProperty("--ui-font-scale", String(normalizeFontSize(uiSize) / 100));
  root.style.setProperty("--code-font-scale", String(normalizeFontSize(codeSize) / 100));
}

// 侧栏折叠了哪几个项目组。存在 localStorage 而不是会话数据里：这是这台机器的浏览习惯,
// 不是这个会话的事实。键名放在这里，读它的是 Sidebar 自己的 useState（不能在初值里读）。
export const COLLAPSED_KEY = "copher_collapsed_projects";

// A 区「工作区」里用户自己加的目录。同样只存本地：它是一份快捷入口，不是服务端认得
// 的东西（后端没有“目录清单”这个概念，每一组都靠目录本身推出来）。
export const WORKSPACES_KEY = "copher_workspaces";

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
    // 空批无事可做。
    if (!batch.length) return;

    const st = get();
    let messages = st.messages;
    let delta: { messageID: string; partID: string; field: "text" | "reasoning"; text: string } | null = null;
    const flushDelta = () => {
      if (!delta) return;
      messages = reduceEvent(messages, {
        type: "message.part.delta",
        data: { messageID: delta.messageID, partID: delta.partID, field: delta.field, delta: delta.text },
      });
      delta = null;
    };
    const patch: Partial<AppState> = {};
    let tasks = st.tasks;
    let permissions = st.permissions;
    let forms = st.forms;
    let inbox = st.inbox;
    let background = st.background;
    let subagents = st.subagents;
    let compaction = st.compaction;
    let sessions = st.sessions;
    let current = st.current;
    let lastSeq = st.lastSeq;
    let jobsRev = st.jobsRev;
    let autoPreview: string | null = null;
    let autoBrowser = false;
    const notices: { level: string; text: string }[] = [];

    for (const ev of batch) {
      const d = ev.data || {};
      if (typeof ev.seq === "number" && ev.seq > lastSeq) lastSeq = ev.seq;

      if (ev.type === "message.part.delta") {
        const messageID = d.messageID;
        const partID = d.partID;
        const text = d.delta;
        if (typeof messageID === "string" && messageID && typeof partID === "string" && partID && typeof text === "string" && text) {
          const field = d.field === "reasoning" ? "reasoning" : "text";
          if (delta && delta.messageID === messageID && delta.partID === partID && delta.field === field) {
            delta.text += text;
          } else {
            flushDelta();
            delta = { messageID, partID, field, text };
          }
        }
        continue;
      }
      flushDelta();

      switch (ev.type) {
        case "message.updated": {
          messages = reduceEvent(messages, ev);
          break;
        }
        case "message.deleted": {
          // 撤回是删除，不是隐藏：回放历史事件和实时流都要把这条从消息列表摘掉，
          // 否则旧的 message.updated 会在删除之后又把它加回来。
          messages = reduceEvent(messages, ev);
          break;
        }
        case "tool.delta": {
          messages = reduceEvent(messages, ev);
          // AI 一调 browser 就把右侧切到浏览器面板，让人当场看到它正在操作的页面。
          // 按调用去重（换会话时 previewedCalls 统一清空），同一调用只顶开一次；
          // 用 d.tool 而非 part 里的名字，流式第一帧就有，不用等到 done。
          if (d.tool === "browser" && d.messageID && d.partID) {
            const mark = `browser:${d.messageID}:${d.partID}`;
            if (!previewedCalls.has(mark)) {
              previewedCalls.add(mark);
              autoBrowser = true;
            }
          }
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
            reasoning: "",
            trail: [],
            inflight: {},
          };
          const next = { ...prev, agent: d.agent || prev.agent, rootCallID: d.rootCallID || prev.rootCallID };
          // 一次调用在这一格里的坐标：孩子在同一批里并发三个调用，各自的 callID
          // 就是它们各自的那一格。没有 callID 的（合成事件、旧后端）落到 "_" 一格，
          // 那是今天单槽的行为，不算回归。
          const callID = typeof payload.callID === "string" && payload.callID ? payload.callID : "_";
          if (d.kind === "text" && typeof payload.delta === "string") {
            // field=reasoning 是孩子的思考，单独攒；正文仍是完整累积，只在这里不截尾。
            if (payload.field === "reasoning") {
              next.reasoning = (prev.reasoning || "") + (payload.delta as string);
            } else {
              next.text = prev.text + (payload.delta as string);
            }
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
            // 没有这一句就会"运行中"到下一回合开始。普通子智能体现在也由后端在
            // spawn 结束时补发这一条，于是对话框里的图标能和 list 的计数一致。
            if (payload.state === "done" || payload.state === "idle" || payload.state === "error") next.finished = true;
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
          // A deleted conversation is gone for good. Its turn may still be winding
          // down and re-announcing itself in the next instant, and the row it would
          // bring back is not one the person asked to keep.
          if (deletedSessions.has(s.id)) break;
          sessions = mergeSession(sessions, s);
          if (s.id === st.currentID) current = s;
          break;
        }
        case "session.deleted": {
          const id = d.sessionID || d.id;
          if (id) markDeleted(id);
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
          // 一次事件可能带一条（todo 工具的单次调用），也可能带一批（回合结束时把
          // 遗留的进行中步骤一并收尾）。两种都按"逐条 upsert"处理，客户端不需要知道
          // 自己收到的是哪一种。
          //
          // 删除走的是同一个事件名但带 action=delete：逐条 upsert 的约定下，一条不再
          // 被提及的步骤不会自己消失，必须显式说"这条没了"。
          if (d.action === "delete" && typeof d.taskID === "string") {
            tasks = tasks.filter((t) => t.id !== d.taskID);
            break;
          }
          const one = d.task as TaskItem | undefined;
          const many = Array.isArray(d.tasks) ? (d.tasks as TaskItem[]) : [];
          for (const t of one ? [one, ...many] : many) {
            if (t && t.id) tasks = upsertTask(tasks, t);
          }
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
        case "background.updated": {
          const task = d.task as BackgroundTask | undefined;
          if (task?.id) {
            const i = background.findIndex((x) => x.id === task.id);
            if (i < 0) background = [...background, task];
            else background = background.map((x) => (x.id === task.id ? task : x));
          }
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
          compaction = { active: true, startedAt: Date.now(), messages: d.messages || 0, received: 0, last: compaction.last };
          notices.push({ level: "info", text: get().t("usage.compacting") });
          break;
        }
        case "compaction.progress": {
          if (compaction.active) {
            compaction = {
              ...compaction,
              messages: d.messages || compaction.messages,
              received: typeof d.summaryTokens === "number" ? d.summaryTokens : compaction.received,
            };
          }
          break;
        }
        case "compaction.completed": {
          if (d.failed) {
            // 压缩失败也会发 completed（否则横幅永远转圈），但它不是一次成功：
            // 不能把“已压缩 N 条消息”报给用户，原因已由后端的 notice 说明。
            compaction = { active: false, last: compaction.last };
            notices.push({ level: "warn", text: get().t("usage.compactionFailed") });
            break;
          }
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
          // 原始错误常是三层嵌套 JSON，直接弹出来就是一大串。翻成人话短提示，
          // 详情留在消息气泡里可展开，这里只负责让人一眼看懂发生了什么。
          const raw = String(d.error || "");
          notices.push({ level: "warn", text: shortError(raw, get().lang).brief || "turn failed" });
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

    flushDelta();

    patch.messages = messages;
    patch.tasks = tasks;
    patch.permissions = permissions;
    patch.forms = forms;
    patch.inbox = inbox;
    patch.background = background;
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
    // 同一批里既写了文件又调了浏览器时，浏览器是"正在发生"的那件事，优先显示它。
    if (autoBrowser) patch.panel = "browser";
    set(patch as Partial<AppState>);

    for (const n of notices) get().toast(n.text, n.level === "warn" || n.level === "error" ? "error" : "info");
    // 这一批事件可能让某个后台会话变成"还在忙"（或不再忙），轮询的开关就跟着这里走。
    syncPoller();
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

  // 桌面壳把主窗口收进后台（唤醒模式的灵感球）再放出来时，WKWebView 经历一次挂起/
  // 恢复：会话 SSE 可能已经死在网络进程里而页面侧收不到 error 事件，此后事件增量
  // 全部丢失，切会话的首屏请求也可能因为恢复瞬间的重连风暴挤进同主机连接队列 ——
  // 表现就是切换卡、骨架屏一直不落内容。回到前台超过一秒才做一次恢复：强制重连
  // 当前会话的流并重拉首屏，代价是几条小请求，换来卡死状态的自愈。
  let hiddenAt = 0;
  let resumeInProgress = false;
  let resumePromise: Promise<void> | null = null;
  let lastResumeAt = 0;
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) {
        hiddenAt = Date.now();
        return;
      }
      if (!hiddenAt || Date.now() - hiddenAt < 1000 || resumeInProgress) return;
      const { currentID, authed } = get();
      if (!authed || !currentID) return;
      resumeInProgress = true;
      applyBatch();
      void get().resumeSession().finally(() => {
        resumeInProgress = false;
      });
    });
    // 从系统休眠 / 应用切换回来时 pageshow 也会触发，同一套恢复兜底。
    window.addEventListener("pageshow", () => {
      if (hiddenAt && Date.now() - hiddenAt >= 1000 && !resumeInProgress) {
        const { currentID, authed } = get();
        if (!authed || !currentID) return;
        resumeInProgress = true;
        void get().resumeSession().finally(() => {
          resumeInProgress = false;
        });
      }
    });
  }

  // 会话状态只有一个来源是服务端：一个在我们离开期间结束的回合，它的 session.updated
  // 发进了已经关掉的那条流，列表里那份 status 就永远停在 running。开一个会话时先问一次
  // 真实状态，别拿列表里的旧值当现状。
  async function refreshMeta(id: string, signal?: AbortSignal): Promise<void> {
    try {
      const meta = await api<Session>(`/api/sessions/${id}`, { signal });
      if (get().currentID !== id || signal?.aborted) return;
      set({ current: meta, sessions: mergeSession(get().sessions, meta) });
    } catch {
      // 留着列表里那份，至少标题和时间是对的
    }
  }

  async function refreshBackground(id: string): Promise<void> {
    try {
      const res = await api<{ tasks: BackgroundTask[] }>(`/api/sessions/${id}/background`);
      if (get().currentID === id) set({ background: res.tasks || [] });
    } catch {
      // 后台任务只是输入框提示的来源，拉不到不该把会话本身标成失败。
    }
  }

  // resync 分两阶段：先取事件游标，再取消息快照；权限与表单和游标并行。
  // 游标必须先在服务端落定，否则首条消息可能落在消息快照之后、游标之前，SSE 从游标
  // 续读时恰好跳过它，唤醒任务就会停在空白首屏。第二阶段不挡首屏。
  //
  // 消息只拉尾部一个窗口：两千条的会话是十几兆，而首屏只画最后几十个 block，
  // 把整份历史搬过来是纯等。更早的部分由 loadEarlier 在滚到顶时补。
  async function resync(id: string | null, signal?: AbortSignal) {
    if (!id) return;
    try {
      const eventsPromise = api<{ events: CopherEvent[]; lastSeq: number }>(
        `/api/sessions/${id}/events?after=0&limit=1`,
        { signal },
      ).catch(() => ({ events: [], lastSeq: 0 }));
      const permsPromise = api<{ permissions: PermissionRequest[] }>(`/api/sessions/${id}/permissions`, { signal });
      const formsPromise = api<{ forms: FormRequest[] }>(`/api/sessions/${id}/forms`, { signal });
      const eventsRes = await eventsPromise;
      const [msgs, perms, formsRes] = await Promise.all([
        api<{ messages: Message[]; hasMore?: boolean }>(`/api/sessions/${id}/messages?limit=${firstPageSize()}`, { signal }),
        permsPromise,
        formsPromise,
      ]);
      // 落地时还必须仍是这一条会话；切走之后回来的结果不能覆盖新选中的内容。
      if (get().currentID !== id || signal?.aborted) return;
      // compaction.progress 是 ephemeral 事件，切走再切回来时 SSE 游标续读拿不到；
      // 用后端留下的内存快照把压缩进度补回来，否则进度条会凭空消失。
      const compRes = await api<{ active?: boolean; startedAt?: number; messages?: number; summaryTokens?: number }>(
        `/api/sessions/${id}/compaction`,
        { signal },
      ).catch(() => ({ active: false } as { active?: boolean; startedAt?: number; messages?: number; summaryTokens?: number }));
      if (get().currentID !== id || signal?.aborted) return;
      set({
        messages: msgs.messages || [],
        historyAbove: !!msgs.hasMore,
        permissions: perms.permissions || [],
        forms: formsRes.forms || [],
        lastSeq: eventsRes.lastSeq || 0,
        compaction: compRes.active
          ? {
              active: true,
              startedAt: compRes.startedAt || Date.now(),
              messages: compRes.messages || 0,
              received: compRes.summaryTokens || 0,
              last: get().compaction.last,
            }
          : { active: false, last: get().compaction.last },
      });
    } catch (e: any) {
      if (e?.status !== 401 && !signal?.aborted) get().toast(String(e?.message || e), "error");
    }
    // 第二阶段完全后台：这几列晚几百毫秒出现没人察觉，但能省下详情页的等待。
    void (async () => {
      const [inboxRes, tasksRes, backgroundRes] = await Promise.all([
        api<{ prompts: any[] }>(`/api/sessions/${id}/inbox`, { signal }).catch(() => ({ prompts: [] })),
        // 任务清单读存储里的当前状态（和 CLI 同一个来源）。之前这里回放
        // events?after=0&limit=1000 的 task.updated：事件按 seq 升序取，长会话里
        // 只有最早一千条，后面的计划更新全落在窗口外——桌面画的是旧计划的残影，
        // CLI 画的却是完成的新计划，同一个会话两边对不上。
        api<{ tasks: TaskItem[] }>(`/api/sessions/${id}/tasks`, { signal }).catch(() => ({ tasks: [] as TaskItem[] })),
        api<{ tasks: BackgroundTask[] }>(`/api/sessions/${id}/background`, { signal }).catch(() => ({ tasks: [] as BackgroundTask[] })),
      ]);
      if (get().currentID !== id || signal?.aborted) return;
      set({
        inbox: (inboxRes.prompts || []).map((p: any) => ({ promptID: p.id || "", text: p.text || "", delivery: p.delivery || "queue" })),
        tasks: tasksRes.tasks || [],
        background: backgroundRes.tasks || [],
      });
    })();
  }

  function openStream(id: string) {
    closeStream();
    suspended = false;
    subscribedID = id;
    // 这条流上一次说话的时刻。服务端每 15 秒无论有没有事都发一次 ping，所以一条
    // 一句话都进不来的流不是"安静"，是已经死了——EventSource 自己察觉不到，页面却
    // 一直停在最后一个事件画出的样子上，转个不停的圈圈就是这么来的。watchdog 按
    // 这个时刻判定，见下面的 startStreamWatchdog。
    lastEventAt = Date.now();
    const connect = () => {
      if (subscribedID !== id) return;
      // 漏了结尾事件的那一条：先把消息和状态重读一遍，再开流。游标取自这一次重读，
      // 所以流不会把已经画出来的那段再送一遍。
      if (streamBehind) {
        streamBehind = false;
        void Promise.all([refreshMeta(id), resync(id)]).finally(() => {
          if (subscribedID === id) connect();
        });
        return;
      }
      const source = new EventSource(eventStreamURL(id, get().lastSeq));
      es = source;
      startStreamWatchdog();
      // 服务端不写 event: 行，一切类型都在 data.type 里 —— 只能统一监听 message
      source.onmessage = (e) => {
        lastEventAt = Date.now();
        // 流活着：上一次问出来的"空闲"若是误判（刚恢复时问到了旧记录），让下一次
        // resync 把这一段补全。会话确实空着时这条分支永远不会走到。
        streamBehind = false;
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
    if (streamWatch) {
      clearInterval(streamWatch);
      streamWatch = null;
    }
    if (esRetryTimer) {
      clearTimeout(esRetryTimer);
      esRetryTimer = null;
    }
    if (rafId) {
      cancelAnimationFrame(rafId);
      rafId = 0;
    }
    pending = [];
  }

  // streamWatch / lastEventAt / streamBehind：一条安静太久的流不会自己说自己死了，
  // 页面就一直停在转圈上。每 3 秒看一次：超过 5 秒没有事件（服务端 15 秒必发一次
  // ping），就问一次会话的真实状态；它说已经空闲，就把状态改成空闲，并在 nextSeq
  // 上补一次重读。事件全丢了时不补这一次，消息会停在半截，看着像"卡在中途"。
  //
  // 它同时是长回合里唯一还得着的两条更新通道之一：事件流若被代理掐死，界面至少
  // 还知道这一轮有没有结束。服务端若安安静静跑满 60 秒（没有心跳），这里最多多问
  // 几次，只读、不做任何写入，有事件一来就撤。
  let streamWatch: ReturnType<typeof setInterval> | null = null;
  function startStreamWatchdog() {
    if (streamWatch) return;
    streamWatch = setInterval(() => {
      const id = subscribedID;
      if (!id || suspended) return;
      if (Date.now() - lastEventAt < 5000) return;
      void (async () => {
        try {
          const meta = await api<Session>(`/api/sessions/${id}`);
          if (subscribedID !== id) return;
          const cur = get().current;
          if (cur?.id === id && isBusy(cur) && !isBusy(meta)) {
            streamBehind = true;
            set({
              current: { ...cur, status: meta.status, lastTurnOutcome: meta.lastTurnOutcome },
              sessions: mergeSession(get().sessions, meta),
            });
          }
        } catch {
          // still down: the EventSource error path owns the retry
        }
      })();
    }, 3000);
  }

  function requireToken() {
    // 旧 token 的 SSE 会自动重连，先关掉再等重新认证。
    persistToken("");
    clearAccountPassword();
    setManualToken(false);
    closeMobileSSE();
    closeStream();
    set({ needsToken: true, authed: false });
  }

  // 后台回合只能靠轮询知道：一条流只送得到被订阅的那个会话，而给每个运行中的会话各开
  // 一条 EventSource 是不可行的 —— 浏览器对同一主机的并发连接只有个位数，会话列表、
  // 消息、面板请求会把它们占满，界面会直接卡住。
  //
  // 也不能只在"已经知道有会话在忙"时才拉：会话是在别处忙起来的（定时任务触发、另一个
  // 终端里的 TUI、第二个标签页），本地那份列表还说它空闲，于是"开始忙"这件事本身永远
  // 看不到——该闪的圆点会一直idle到用户手动刷新。所以空闲时也留一条慢心跳，它只负责发现。
  function syncPoller() {
    if (suspended || !get().authed) return; // 没登录或窗口挂起时拉什么都只是空转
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
    // 挂起期间不空转：窗口在后台，这些请求既没人看也只会占连接；恢复时 resumeSession 会重来。
    if (suspended) {
      busyEvery = 0;
      return;
    }
    // 当前会话正在跑：它自己的事件流每 15 秒有一次 ping，忙不忙由流本身说。这是
    // 一次心跳全量重拉会话列表（几十条），一条跑上十几分钟的长回合里会把浏览器的
    // 同源并发槽一轮一轮占满，排在后面的中止请求于是迟迟轮不到。这里只问两件
    // 轻的事：会话列表（看清别人忙不忙）和这一轮的实时存量。
    const id = get().currentID;
    const cur = get().current;
    if (id && cur && isBusy(cur)) {
      void get().refreshSessions();
      void refreshBackground(id);
    } else {
      // 一次心跳问两件事：谁还在跑，以及谁在等人回答。后者不能等用户自己撞上去 ——
      // 一条卡在问题上的会话，在修好之前读起来就是"任务被悄悄打断了"。
      await Promise.all([get().refreshSessions(), get().refreshAwaiting()]);
      if (id) await refreshBackground(id);
    }
    syncPoller();
  }

  let toastSeq = 1;

  return {
    authed: !!getToken(),
    needsToken: false,
    halting: false,
    haltError: "",
    serverUp: true,
    version: "",
    workdir: "",
    scratchWorkspace: "",
    workspaces: [],
    project: "",
    bootError: "",
    authUser: null,
    authAccountError: "",
    authAccounts: false,
    // 远程连接地址初值取 localStorage，与 token 同理：App 启动即生效，不等到 boot。
    connectionBase: getBase(),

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
    historyAbove: false,
    tasks: [],
    permissions: [],
    forms: [],
    inbox: [],
    background: [],
    subagents: {},
    compaction: { active: false },
    lastSeq: 0,
    awaiting: {},

    // 初值写死，不读 localStorage：静态产物是构建时渲染的，客户端首帧必须逐字一致，
    // 否则 hydration 会对不上整棵文本树。真实偏好在 syncPrefs 里一次性补上。
    theme: "light",
    lang: "zh",
    sound: true,
    splashEnabled: true,
    tagline: "",
    goldBadge: "",
    flowAuto: true,
    wallpaper: DEFAULT_WALLPAPER,
    welcomePersistent: false,
    workgroupEnabled: true,
    sidebarWidth: SIDEBAR_WIDTH_DEFAULT,
    panelWidth: PANEL_WIDTH_DEFAULT,
    workgroupColWidth: WORKGROUP_COL_WIDTH_DEFAULT,
    fontUI: "",
    fontCode: "",
    fontUISize: FONT_SIZE_DEFAULT,
    fontCodeSize: FONT_SIZE_DEFAULT,
    panel: null,
    chainTurn: null,
    chainTab: "answer",
    previewFile: null,
    previewMime: null,
    lightbox: null,
    sentryEnabled: null,
    sentryScanning: false,
    sentryReload: 0,
    sessionLoading: false,
    treeRoot: null,
    treeFocus: null,
    scrollHold: false,
    terminalFocus: null,
    auditHost: null,
    quote: null,
    sidebarOpen: true,
    topbarSlots: { chat: null, panel: null },
    chatColTick: 0,
    // 初值恒为空：本地存储里的目录由 Sidebar 挂载后读进来，避免服务端预渲染与客户端
    // 首帧不一致（hydrate 会把整棵树重画）。
    // 手机端初值：默认停在待办首页，待审批清单为空，由 refreshMobilePermissions 拉取。
    mobileTab: "home",
    mobilePermissions: [],
    splash: true,
    toasts: [],

    t: (k, vars) => translate(get().lang, k, vars),

    async boot() {
      // 首次真实手势时建并解锁 AudioContext（WebKit 只认手势里开的音频线）
      window.addEventListener("pointerdown", unlockAudio, { capture: true });
      window.addEventListener("keydown", unlockAudio, { capture: true });
      setUnauthorizedHandler(requireToken);
      try {
        const health = await api<{ status: string; version: string }>("/healthz");
        set({ version: health.version, serverUp: true });
        // 待办首页要的 awaiting 也并进这一串：过去它是 boot 末尾的 fire-and-forget，
        // ready 先翻 true、refreshMobilePermissions 读到空 awaiting 就早退，用户得等
        // SSE 或下一次心跳才看到待办，感觉就是"一直加载"。并发拉，不额外增加墙钟时间。
        const [config, models, agents, all, views, pending, me] = await Promise.all([
          api<any>("/api/config"),
          api<{ models: ModelInfo[] }>("/api/models"),
          api<AgentsPayload>("/api/agents"),
          fetchSessions(),
          apiAllTenants<{ views: SessionView[] | null }>("/api/session-views"),
          api<{ waiting: Waiting[] }>("/api/pending").catch(() => ({ waiting: [] as Waiting[] })),
          // 账号信息：username 登录时带 user（A 区底部要显示它），token 登录时为 null。
          // 老服务端没有这个端点，按 null 处理，不阻断 boot。
          api<{ authenticated: boolean; accounts?: boolean; currentPassword?: string; user?: { id: string; username: string; avatar?: string; nickname?: string } }>("/api/auth/me").catch(() => null),
        ]);
        // 账号体系下，只靠一枚 master token 不算登录：桌面壳过去把 master token
        // 塞进地址栏，页面一开门就是主人，登录页永远不出现。这里把"服务端有账号、
        // 但这枚 token 不是会话"的情况打回登录页（并清掉它），让用户看到登录/注册。
        // 用户在登录页主动选「改用 API Token 登录」时 tokenLoginIntent 为真，放行。
        if (me?.accounts && !me.authenticated && !tokenLoginIntent && !isManualToken()) {
          persistToken("");
          clearAccountPassword();
          setManualToken(false);
          set({ authed: false, needsToken: true, authUser: null, authAccounts: true, bootError: "" });
          return;
        }
        // 已有会话（含升级前登录、换浏览器或清过本地缓存的会话）由服务端带回当前密码，
        // 补进本地缓存，用户设置里的「当前密码」才能默认填充。
        if (me?.authenticated && me.currentPassword) setAccountPassword(getToken(), me.currentPassword);
        set({
          authUser: me?.authenticated && me.user ? me.user : null,
          authAccounts: !!me?.accounts,
          // 模型列表：boot 早就把 /api/models 拉回来了，过去漏了写进 store，于是
          // 输入框里的模型选择在没人手动打开「模型」页（refreshModels）之前永远是
          // 空的 —— Copher Pure 的输入框内模型芯片因此显示「还没有可用模型」、按
          // 不了。开机就把这份结果落到状态里。
          models: models.models || [],
          // 服务端的 agents 是以名字为键的对象，不是数组；name 字段要自己补
          agents: agentList(agents.agents),
          defaultAgent: agents.default || "",
          configModel: config.model || "",
          workdir: config.workdir || "",
          scratchWorkspace: config.scratchWorkspace || "",
          project: config.project || "",
          sessions: all,
          views: Object.fromEntries((views.views || []).map((v) => [v.sessionID, v])),
          awaiting: (pending.waiting || []).reduce<Record<string, Waiting>>((acc, w) => {
            if (w && w.sessionID) acc[w.sessionID] = w;
            return acc;
          }, {}),
          authed: true,
          needsToken: false,
          bootError: "",
        });
        const urlSession = new URLSearchParams(location.search).get("session");
        // 开机跟着地址走：只有 ?session= 真的点名了当前工作区的一条会话，才把那条打开；
        // 否则一律开新会话的草稿输入框（地址干净、不落库，首次发送才建真会话）。
        // 过去这里还会兜底到当前工作区的第一条会话，于是「打开就是一条旧对话」——新任务
        // 要先手动点一次「新建会话」才能开始，而"我要记一条"最常见的那一下反而要多一步。
        // 那条兜底也不可靠：这一列跨工作区摊开（共享一个库），兜底到 all[0] 会把"在 test
        // 点了新建、切到 work"时那条 test 的会话抱回来。
        // URL 点名那条同样校验：切工作区会丢 ?session=，但手改地址和 webview 残留的旧 query 不会。
        const named =
          urlSession && all.some((s) => s.id === urlSession && (!config.project || s.projectID === config.project))
            ? urlSession
            : null;
        if (named) await get().openSession(named);
        else get().beginDraft();
        // 一个会话都没有时 openSession 不会发生，心跳就没人开：而"某个会话被定时任务跑起来
        // 了"恰恰要靠自己发现。
        syncPoller();
        // awaiting 已在上面并发拉到，不再重复请求。
        // 每次打开都先看到欢迎页。panel===null 的守卫是必需的：设置面板那颗「重试」直接调
        // boot()，不能一点重连就把用户正在看的那一列顶掉。开屏还活着时先不开：欢迎页
        // 会从开屏底下提前露出来，"缩走之后右侧才出现"的次序就没了，交给 endSplash。
        if (get().panel === null && !get().splash) set({ panel: "welcome" });
      } catch (e: any) {
        if (e?.status === 401) {
          requireToken();
          // 401 时 boot 没跑到 /api/auth/me，登录页要知道这个服务有没有账号体系
          // 才能选「用户名登录」还是「token 卡片」。单独再问一次；它本身免鉴权。
          try {
            const probe = await api<{ accounts?: boolean }>("/api/auth/me");
            if (probe?.accounts) set({ authAccounts: true });
          } catch {
            // 探不到就留在 token 卡片上，不比原来更差。
          }
          set({ bootError: accountError || "unauthorized", authAccountError: accountError });
          return;
        }
        set({ authed: false, needsToken: true, bootError: String(e?.message || e), serverUp: false });
      }
    },

    // 开屏缩往右侧收完：这时才把舞台交给右侧欢迎页，aside 自带的 anim-slide
    // 接管"右侧出现"那一半，开屏不必管欢迎页的入场。
    endSplash() {
      if (!get().splash) return;
      set({ splash: false });
      if (get().panel === null) set({ panel: "welcome" });
    },

    // 壳在同一 origin 上换好了工作目录：整页导航会白一下并丢掉窗口里的一切，所以这里只把
    // 会话态清掉再走一遍 boot()。数据是新 sidecar 的，窗口、地址和已滚到的位置都不动。
    async reloadWorkspace() {
      get().beginDraft();
      await get().boot();
    },

    // 手敲 token 登录（「改用 API Token 登录」入口）：记下这枚 token 是手动填的，
    // 让 boot 的登录门守卫跨刷新放行；账号登录拿到的是会话 token，不需要这个标记。
    async submitToken(t: string, manual = true) {
      tokenLoginIntent = manual;
      persistToken(t.trim());
      setManualToken(manual && t.trim() !== "");
      accountError = "";
      set({ authed: false, needsToken: true, bootError: "" });
      await get().boot();
    },

    // 首次登录即注册：服务端把建号和签发会话放在同一个响应里，这里拿到 token 后
    // 走与 token 登录完全相同的落库 + boot 路径，界面不会多闪一次登录页。
    async registerUser(username: string, password: string, avatar?: string) {
      tokenLoginIntent = false;
      try {
        const res = await api<{ token: string; user: { id: string; username: string; avatar?: string; nickname?: string } }>(
          "/api/auth/register",
          { method: "POST", body: { username, password, avatar: avatar || "" } },
        );
        if (!res.token) throw new Error("register did not return a session");
        accountError = "";
        setAccountPassword(res.token, password);
        await get().submitToken(res.token, false);
        set({ authUser: res.user || get().authUser, authAccountError: "" });
      } catch (e: any) {
        accountError = String(e?.message || e);
        set({ bootError: accountError, authAccountError: accountError });
        throw e;
      }
    },

    async loginUser(username: string, password: string) {
      try {
        const res = await api<{ token: string; user: { id: string; username: string; avatar?: string; nickname?: string } }>(
          "/api/auth/login",
          { method: "POST", body: { username, password } },
        );
        if (!res.token) throw new Error("login did not return a session");
        accountError = "";
        setAccountPassword(res.token, password);
        await get().submitToken(res.token, false);
        set({ authUser: res.user || get().authUser, authAccountError: "" });
      } catch (e: any) {
        accountError = String(e?.message || e);
        set({ bootError: accountError, authAccountError: accountError });
        throw e;
      }
    },

    async setAvatar(avatar: string) {
      try {
        const res = await api<{ user: { id: string; username: string; avatar?: string; nickname?: string } }>(
          "/api/auth/avatar",
          { method: "POST", body: { avatar } },
        );
        if (res.user) set({ authUser: res.user });
        else set({ authUser: get().authUser ? { ...get().authUser!, avatar } : null });
      } catch (e: any) {
        set({ bootError: String(e?.message || e) });
        throw e;
      }
    },

    async setNickname(nickname: string) {
      try {
        const res = await api<{ user: { id: string; username: string; avatar?: string; nickname?: string } }>(
          "/api/auth/nickname",
          { method: "POST", body: { nickname } },
        );
        if (res.user) set({ authUser: res.user });
        else set({ authUser: get().authUser ? { ...get().authUser!, nickname } : null });
      } catch (e: any) {
        set({ bootError: String(e?.message || e) });
        throw e;
      }
    },

    async changePassword(currentPassword: string, newPassword: string) {
      try {
        await api("/api/auth/password", {
          method: "POST",
          body: { currentPassword, newPassword },
        });
        setAccountPassword(getToken(), newPassword);
      } catch (e: any) {
        set({ bootError: String(e?.message || e) });
        throw e;
      }
    },

    async logoutUser() {
      try {
        await api("/api/auth/logout", { method: "POST" });
      } catch {
        // token 已失效也允许退出：本地清掉即可。
      }
      set({ authUser: null });
      requireToken();
      window.location.reload();
    },

    clearToken() {
      requireToken();
      // 整页重置，避免已挂载的移动设置页继续显示旧连接。
      window.location.reload();
    },

    // 手机端远程连接：设好 base + token，重新 boot 拉取远程服务端状态。
    // boot 成功后尝试取 FCM token 并注册到 /api/devices——推送失败不阻断连接，
    // 只是这台设备收不到推送。
    async connectRemote(base: string, token: string) {
      setBase(base);
      persistToken(token.trim());
      set({ connectionBase: getBase(), authed: false, needsToken: true, bootError: "" });
      await get().boot();
      if (!get().authed || get().needsToken || !get().serverUp) return;
      // 移动端长连接：连上后立即建立 SSE，权限请求可实时推送。FCM 注册作为
      // 推送兜底（海外可用时），失败不阻断 SSE。
      openMobileSSE();
      void get().registerDevice();
    },

    // 向后端注册本机 FCM 注册凭证，让权限审批推送能送到这台设备。
    // 设备 ID 在 localStorage 里持久化，重装 App 才会换新 ID；后端以 ID 为键，
    // 重复注册只是刷新凭证。取不到凭证或推送未启用时静默跳过。
    async registerDevice() {
      try {
        const fcm = await getFcmToken();
        if (!fcm) return;
        let deviceId = "";
        if (typeof localStorage !== "undefined") deviceId = localStorage.getItem("copher_device_id") || "";
        if (!deviceId) {
          deviceId = (crypto as any).randomUUID?.() || String(Date.now());
          if (typeof localStorage !== "undefined") localStorage.setItem("copher_device_id", deviceId);
        }
        await api("/api/devices", {
          method: "POST",
          body: { id: deviceId, name: "copher-mobile", token: fcm },
        });
      } catch {
        // 推送未启用（后端返回 503）或注册失败：不影响主流程，用户仍可在 App 内手动看审批。
      }
    },

    // 断开远程连接：清空 base 和 token，回到同源模式。
    async disconnectRemote() {
      clearBase();
      requireToken();
      set({ connectionBase: "", bootError: "" });
    },

    // 只刷新后台会话。当前会话那一条由还开着的流负责，轮询回来的快照可能比刚收到的事件
    // 更旧，覆盖回去会让界面在 running 和 idle 之间来回跳。
    async refreshSessions() {
      const currentID = get().currentID;
      try {
        const res = await fetchSessionPage();
        // 删除请求在途时发出的这次轮询可能带着删除前的快照回来：它晚于 DELETE 返回，
        // 若不过滤，mergeSession 会把刚删掉的那条又塞回列表。tombstone 必须在这里挡住。
        const others = (res.sessions || []).filter((s) => s && s.id !== currentID && !deletedSessions.has(s.id));
        if (!others.length) return;
        set({ sessions: others.reduce((acc, s) => mergeSession(acc, s), get().sessions) });
      } catch {}
    },

    // 全量替换：列表里已经不存在于服务端的会话（比如刚在桌面端删掉的）必须消失。
    // refreshSessions 只合并不删除，所以这里单独走一条全量路径。
    async refreshSessionsAll() {
      try {
        const all = await fetchSessions();
        // 同 refreshSessions：手动刷新/恢复会话时的全量拉取也要挡住在途删除的旧快照。
        set({ sessions: all.filter((s) => !deletedSessions.has(s.id)) });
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
      const started = performance.now();
      const drift = timerDrift();
      // 上一条会话还没回来的请求就此作废：它回来也只会被 currentID 守卫丢掉，
      // 留着只会占住同源连接，让这一条排在它后面。
      const signal = beginLoad();
      // 真会话进来了，草稿就此作废：两处同时活着，输入框就不知道该改谁的状态。
      if (get().drafting) set({ drafting: false, draft: blankDraft });
      const listed = get().sessions.find((x) => x.id === id) || null;
      // 链路那一列认的是这一轮的消息，预览那一列认的是这个会话刚写的文件，换了会话都不
      // 在手上了，跟着关掉。欢迎页若设了常驻就留着：设成 null 会被 PanelHost 的常驻
      // effect 同一帧设回 welcome，C 区整块卸载重挂、anim-slide 重播，壁纸闪一下。
      if (get().panel === "chain" || get().panel === "preview" || get().panel === "welcome") {
        const keepWelcome = get().welcomePersistent && get().panel === "welcome";
        set({
          panel: keepWelcome ? "welcome" : null,
          chainTurn: null,
          previewFile: null,
          previewMime: null,
        });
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
        quote: null,
        lightbox: null,
        sessionLoading: true,
        messages: [],
        historyAbove: false,
        tasks: [],
        permissions: [],
        forms: [],
        inbox: [],
        background: [],
        compaction: { active: false },
        lastSeq: 0,
      });
      history.replaceState(null, "", keepShell(`session=${encodeURIComponent(id)}`));
      // 上一条会话没跑完的翻页请求作废：它的 finally 才有资格清锁，
      // 但结果已经在 currentID 校验那里被丢掉了，这里先把锁放开。
      loadingEarlier = false;
      // meta + resync 第一阶段并行：从 7 个串行请求砍到两批并行，详情页不再久等。
      // 关键在 resync 落地的那一刻才撤 sessionLoading、再开 SSE：这样消息已在手上，
      // 既不会闪"还没消息"的空态，lastSeq 也已就位，SSE 从正确游标续读不重放。
      await Promise.all([refreshMeta(id, signal), resync(id, signal)]);
      if (get().currentID !== id || signal.aborted) return;
      const loaded = performance.now();
      set({ sessionLoading: false });
      // 收进后台的同时刚好在切会话：别把刚停掉的流又开回来，恢复时重连即可。
      if (!suspended) {
        openStream(id);
        syncPoller();
      }
      // 两帧之后才算真的"画上屏"：一帧提交、一帧合成。窗口被系统挂起时 rAF 根本不
      // 来，所以再挂一条兜底——那时 paint 会是一个很大的数，正好把这种情况记下来。
      let reported = false;
      const flush = () => {
        if (reported) return;
        reported = true;
        void drift.then((d) =>
          reportSlowSwitch({
            session: id,
            total: Math.round(performance.now() - started),
            api: Math.round(loaded - started),
            paint: Math.round(performance.now() - loaded),
            drift: Math.round(d),
            hidden: typeof document !== "undefined" ? document.hidden : false,
            focus: typeof document !== "undefined" ? document.hasFocus() : false,
          }),
        );
      };
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(() => requestAnimationFrame(flush));
      setTimeout(flush, 3000);
    },

    // 不换会话地把当前会话"再拉一遍 + 重连流"。唤醒模式收起主窗口时 WKWebView
    // 不触发 visibilitychange / pageshow，挂在网络进程里的 SSE 已经静默死掉而页面
    // 收不到 error；恢复窗口后会话首屏也可能因为恢复瞬间的重连风暴挤进同主机
    // 连接队列而迟迟不落。壳在 show_main / restore 时发 ambient://resume，页面走
    // 这里强制重连当前会话的流并重拉首屏 —— 比只靠 visibilitychange 更可靠。
    async resumeSession() {
      // 壳事件、visibilitychange、pageshow 可能同时到达，只允许一条恢复链路。
      if (resumePromise) return resumePromise;
      if (Date.now() - lastResumeAt < 500) return;
      const { currentID: id, authed } = get();
      if (!authed) return;
      resumePromise = (async () => {
        suspended = false;
        const signal = id ? beginLoad() : null;
        if (id) set({ sessionLoading: true });
        try {
          await Promise.all([
            get().refreshSessionsAll(),
            id && signal ? Promise.all([refreshMeta(id, signal), resync(id, signal)]) : Promise.resolve(),
          ]);
        } finally {
          // 无论如何都要撤骨架：refreshMeta/resync 内部虽各自兜了异常，但保险起见
          // 用 finally 确保 sessionLoading 不会因为任何漏网异常永远卡在 true（否则
          // 草稿/新会话会被骨架屏盖住，看起来"建不了任务"）。
          if (id && get().currentID === id) set({ sessionLoading: false });
        }
        // 恢复期间用户可能已经点了别的会话：那条的流已经开好了，这里不能再关掉它去
        // 订阅上一条（旧代码就会这么干，切过去后新会话不再实时更新，而骨架上方的
        // 内容却是对的，看起来像"卡住了"）。
        if (signal?.aborted || get().currentID !== id) return;
        lastResumeAt = Date.now();
        if (id) openStream(id);
        syncPoller();
      })().finally(() => {
        resumePromise = null;
      });
      return resumePromise;
    },

    // 主窗口收进后台（唤醒模式收起）：把流和心跳停掉。隐藏的 webview 里它们既收不到
    // 事件（连接被系统掐断但页面不知道），又一直在系统降频的计时器上排队；恢复时
    // resumeSession 会重新拉一遍并重连，一条增量都不会漏（从 lastSeq 续读）。
    suspendSession() {
      suspended = true;
      if (loadCtl) {
        loadCtl.abort();
        loadCtl = null;
      }
      closeStream();
      if (busyTimer) {
        clearTimeout(busyTimer);
        busyTimer = null;
        busyEvery = 0;
      }
    },

    // 滚到顶时把服务端更早的一页消息拼到前面。并发的第二次调用直接返回，
    // 否则快速上下滚动会叠出一串重复请求；已到顶（historyAbove 为假）时也不再问。
    async loadEarlier() {
      const { currentID: id, messages, historyAbove } = get();
      if (!id || !historyAbove || messages.length === 0) return;
      if (loadingEarlier) return;
      const head = messages[0]?.id;
      if (!head) return;
      loadingEarlier = true;
      try {
        const res = await api<{ messages: Message[]; hasMore?: boolean }>(
          `/api/sessions/${id}/messages?limit=${EARLIER_PAGE}&before=${encodeURIComponent(head)}`,
        );
        const older = res.messages || [];
        // 切换会话期间回来的结果属于上一条会话，不能接到这一条上面。
        if (get().currentID !== id) return;
        const known = new Set(get().messages.map((m) => m.id));
        const fresh = older.filter((m) => !known.has(m.id));
        set({
          messages: [...fresh, ...get().messages],
          historyAbove: !!res.hasMore,
        });
      } catch (e: any) {
        if (e?.status !== 401) get().toast(String(e?.message || e), "error");
      } finally {
        loadingEarlier = false;
      }
    },

    // 「新建会话」不落库，只开本地草稿。带 location 时草稿钉在那个工作区（侧栏哪个组的
    // 「+」被点，就落哪个目录）；不带则落在服务端报来的临时目录，也就是后端首次发送时
    // 真会用的那个 —— 显示"还没选工作区"再让人补一步，等于把后端的默认值藏起来。
    beginDraft(location) {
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
        draft: {
          agent: defaultAgent || "",
          model,
          mode: "default",
          location: location || get().scratchWorkspace || "",
        },
        currentID: null,
        current: null,
        messages: [],
        historyAbove: false,
        tasks: [],
        permissions: [],
        forms: [],
        inbox: [],
        background: [],
        compaction: { active: false },
        lastSeq: 0,
        panel: null,
        chainTurn: null,
        previewFile: null,
        previewMime: null,
        lightbox: null,
        scrollHold: false,
        quote: null,
        // 草稿态不该还留着上一轮会话的加载标志：否则 ChatPanel 会一直画骨架屏，
        // 用户点「新建任务」后既看不到输入框也看不到欢迎语，就像按钮没反应。
        sessionLoading: false,
      });
      // 草稿还没有 id，URL 里那个 ?session= 指的是别的会话，留着只会骗到下一次 boot。
      history.replaceState(null, "", keepShell());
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
      // 先立标记再发 DELETE：删除期间后台轮询（refreshSessions）可能正带着删除前的
      // 快照在路上，它晚于 DELETE 回来并把这条 merge 回列表。标记提前到请求之前，
      // 让那条旧快照无论何时回来都被挡住；失败再撤销，会话仍能被刷新带回来。
      markDeleted(id);
      try {
        await api(`/api/sessions/${id}`, { method: "DELETE" });
        const views = { ...get().views };
        delete views[id];
        set({ sessions: get().sessions.filter((s) => s.id !== id), views });
        if (get().currentID === id) {
          closeStream();
          set({ currentID: null, current: null, messages: [], permissions: [], forms: [], tasks: [], inbox: [], background: [] });
          history.replaceState(null, "", keepShell());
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
        unmarkDeleted(id);
        get().toast(String(e?.message || e), "error");
      }
    },

    // 分类头上那颗删除按钮走这里：逐条 DELETE 与单删同一条路，但状态只落一次、
    // 口播只报一条总数——几十条任务各弹一句"任务已删除"会把提示区淹掉。
    //
    // 每条删成功就先把这一条从列表里拿掉：以前是攒到全部删完才 set 一次，几十条的
    // 分类（COPHER 那种四十多条的）在删的过程中界面上一条都不动，看着就是"点了没反应"，
    // 用户以为坏了就再点一次。逐条更新让每一下删除都立刻看得见。
    async deleteSessions(ids) {
      const gone = new Set<string>();
      for (const id of ids) {
        markDeleted(id);
        try {
          await api(`/api/sessions/${id}`, { method: "DELETE" });
          gone.add(id);
          const views = { ...get().views };
          delete views[id];
          set({ sessions: get().sessions.filter((s) => s.id !== id), views });
        } catch (e: any) {
          unmarkDeleted(id);
          get().toast(String(e?.message || e), "error");
        }
      }
      if (!gone.size) return;
      const cur = get().currentID;
      if (cur && gone.has(cur)) {
        closeStream();
        set({ currentID: null, current: null, messages: [], permissions: [], forms: [], tasks: [] });
        history.replaceState(null, "", keepShell());
        const project = get().project;
        const next = get().sessions.find((s) => !project || s.projectID === project);
        if (next) await get().openSession(next.id);
        else get().beginDraft();
      }
      syncPoller();
      get().toast(get().t("session.groupDeleted", { n: gone.size }), "success");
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
    async sendPrompt(text, attachments, delivery, context) {
      let id = get().currentID;
      // 草稿在这里变成真会话：带了 location 就落在那个工作区（后端按目录推导 project），
      // 没带则按当前 serve -dir 落，即用户此刻所在的这个工作区。
      if (!id) {
        if (!get().drafting) return false;
        const { draft } = get();
        let s: Session;
        try {
          s = await api<Session>("/api/sessions", {
            method: "POST",
            body: {
              agent: draft.agent || undefined,
              model: draft.model || undefined,
              mode: draft.mode || undefined,
              location: draft.location || undefined,
            },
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
          body: { text, attachments: attachments?.length ? attachments : undefined, delivery, context: context?.trim() ? context : undefined, lang: get().lang },
        });
      } catch (e: any) {
        if (e?.status === 409) get().toast("busy", "error");
        else get().toast(String(e?.message || e), "error");
        return false;
      }
      return true;
    },

    // 中止是一个决定，不是一次通知：发出去之后它不做任何会改变会话的事（中止本身
    // 只是那个允许失败的 POST，失败了正文和上下文都还在，再点一次就是重发），所以
    // 请求不再被任何倒计时掐死，也不再和别的请求抢同一条连接。旧实现走的是普通的
    // api()：后台心跳一次心跳半屏重拉，服务器一慢就被浏览器的同源并发上限（6 条）
    // 挡在队尾；api 自带 20s 上限先判超时，真实原因是"还没轮到它"，人看到的就是
    // "点了没反应"。渲染进程被长回合刷屏拖慢时，连 fetch 都迟迟发不出去——所以先
    // 换掉状态，再等结果。
    async halt() {
      const id = get().currentID;
      if (!id || get().halting) return;
      set({ halting: true, haltError: "" });
      try {
        const res = await fetch(apiURL(`/api/sessions/${id}/interrupt`), {
          method: "POST",
          headers: { Authorization: `Bearer ${getToken()}`, "Cache-Control": "no-store" },
          keepalive: true,
        });
        if (res.status === 401) {
          requireToken();
          throw new Error("unauthorized");
        }
        if (!res.ok) {
          const text = await res.text();
          let message = text || res.statusText;
          try {
            const parsed = JSON.parse(text);
            if (parsed && typeof parsed.error === "string") message = parsed.error;
          } catch {}
          throw new Error(message);
        }
        const body = (await res.json().catch(() => ({}))) as { interrupted?: boolean };
        if (body.interrupted === false) {
          // 服务端的回答是"当前没有在跑的回合"。界面还显示转圈，说明本页漏掉了
          // 那个结束事件（流断过、或者窗口被挂起过）：把真实状态问回来。
          get().toast(get().t("notice.interruptNothing"), "info");
          void get().resumeSession();
        }
      } catch (e: any) {
        set({ haltError: String(e?.message || e) });
        get().toast(String(e?.message || e), "error");
      } finally {
        set({ halting: false });
      }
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

    // 立即采纳插话：掐断当前挡路的步骤、马上把插话读进回合，不等强制窗口。
    // 回合继续（不是 interrupt 的终结），采纳后 steer.forced 事件会清掉待读计数。
    async forceSteer() {
      const id = get().currentID;
      if (!id) return;
      try {
        await api(`/api/sessions/${id}/steer/force`, { method: "POST" });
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
      const preview = get().permissions.find((p) => p.id === requestID)?.action === "preview";
      set({ permissions: get().permissions.filter((p) => p.id !== requestID) });
      try {
        await api(`/api/sessions/${id}/permissions/${requestID}`, { method: "POST", body: { decision } });
        // 答完了就把侧栏那颗标记摘掉，别等下一次心跳才想起来这里已经有人回过话。
        void get().refreshAwaiting();
        // 预览门答完「验证完毕」后关闭预览浏览器；后端也会在 WaitPreview 退出时兜底关闭。
        if (preview) {
          void api("/api/browser/close", {
            method: "POST",
            body: { sessionID: id },
          }).catch(() => {});
        }
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    // 手机端首页用：指定会话审批，不依赖当前选中会话。审批成功后同时摘掉
    // 首页这条待审批、刷新跨会话标记。
    async replyPermissionFor(sessionID, requestID, decision) {
      try {
        await api(`/api/sessions/${sessionID}/permissions/${requestID}`, { method: "POST", body: { decision } });
        set({
          mobilePermissions: get().mobilePermissions.filter((p) => p.id !== requestID),
          permissions: get().permissions.filter((p) => p.id !== requestID),
        });
        void get().refreshAwaiting();
      } catch (e: any) {
        get().toast(String(e?.message || e), "error");
      }
    },

    setMobileTab(tab) {
      // 手机端切换 tab 时若正打开着某个会话，先关掉，回到列表/待办的概览视图。
      // 移动设备一屏只做一件事：要么看概览，要么看某条会话的对话。
      get().closeMobileSession();
      set({ mobileTab: tab });
    },

    closeMobileSession() {
      // 返回键/切 tab 都要真正退出会话详情。openSession 会把 ?session=id 写进 URL，
      // 不清的话 webview 重载或下次 boot 又把它抱回来；草稿态（currentID 为空但
      // drafting 为真）也必须一并关掉，否则 mobileInSession 仍成立，按钮就像没反应。
      closeStream();
      set({
        currentID: null,
        current: null,
        drafting: false,
        draft: blankDraft,
        messages: [],
        historyAbove: false,
        permissions: [],
        forms: [],
        tasks: [],
        inbox: [],
        background: [],
        sessionLoading: false,
      });
      const url = new URL(location.href);
      if (url.searchParams.has("session")) {
        url.searchParams.delete("session");
        history.replaceState(null, "", url.pathname + url.search + url.hash);
      }
    },

    // 手机端首页跨会话待审批清单：遍历 awaiting，逐条拉取该会话的待审批权限。
    // 先拿 pending 拿到哪些会话在等，再逐会话取权限请求，拼成首页列表。
    async refreshMobilePermissions() {
      const awaiting = get().awaiting;
      const ids = Object.keys(awaiting).filter((id) => awaiting[id]?.permissions > 0);
      if (!ids.length) {
        set({ mobilePermissions: [] });
        return;
      }
      const results: PermissionRequest[] = [];
      await Promise.all(
        ids.map(async (sid) => {
          try {
            const res = await api<{ permissions: PermissionRequest[] }>(`/api/sessions/${sid}/permissions`);
            results.push(...(res.permissions || []));
          } catch {
            // 单个会话拉不到不影响其余，首页至少还能看到拉到的那些。
          }
        }),
      );
      set({ mobilePermissions: results });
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
        treeRoot: p === "tree" ? get().treeRoot : null,
        treeFocus: p === "tree" ? get().treeFocus : null,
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

    openLightbox(path, mime, name) {
      set({ lightbox: { path, mime: mime || null, name: name || path.split("/").pop() || path } });
    },

    closeLightbox() {
      set({ lightbox: null });
    },

    // 哨兵那一列的开关：标题带那颗与正文滑块共用，所以动作放在 store 里而不是某一
    // 个组件里。先落值（两处同帧变色），失败回滚并弹 toast。
    setSentryEnabled(v) {
      if (get().sentryEnabled !== v) set({ sentryEnabled: v });
    },

    async toggleSentry(on) {
      set({ sentryEnabled: on });
      try {
        await api("/api/sentry", { method: "PATCH", body: { enabled: on } });
      } catch (e: any) {
        set({ sentryEnabled: !on });
        get().toast(String(e?.message || e), "error");
      }
    },

    setSentryScanning(v) {
      if (get().sentryScanning !== v) set({ sentryScanning: v });
    },

    bumpSentryReload() {
      set((s) => ({ sentryReload: s.sentryReload + 1 }));
    },

    // 点聊天里的结论路径：右侧展开树形目录并定位到该文件。工作区内的路径以根为树根、
    // 沿路径展开；工作区外的绝对路径以其所在目录为根（那里才是能列出它的地方）。
    openTree(root, focus = null) {
      set({ panel: "tree", treeRoot: root, treeFocus: focus, chainTurn: null, previewFile: null, previewMime: null, terminalFocus: null });
    },

    setScrollHold(v) {
      // 滚动事件每帧都在，值没变就不要惊动整棵树
      if (get().scrollHold !== v) set({ scrollHold: v });
    },

    // 聊天里的一次工具调用把人带到终端页的那一台终端上。定位是"接着这一轮读"：能回放
    // 就从那一次的起点开始放，环形缓冲已经挤掉了那段，服务端会在流里说一声丢了几个字节。
    focusTerminal(focus) {
      set({ panel: "terminal", chainTurn: null, previewFile: null, previewMime: null, terminalFocus: focus, treeRoot: null, treeFocus: null });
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
      set({ panel: "audit", chainTurn: null, previewFile: null, previewMime: null, terminalFocus: null, auditHost: host, treeRoot: null, treeFocus: null });
    },

    setAuditHost(host) {
      set({ auditHost: host });
    },

    setQuote(q) {
      set({ quote: q });
    },

    async withdrawMessage(sessionID, messageID) {
      // 后端删除是真相：消息离开上下文与持久化投影。本地先摘掉气泡给出即时反馈，
      // 失败则恢复；同时 SSE 会推来 message.deleted，让其它标签页也同步。
      const before = get().messages;
      set({ messages: before.filter((m) => m.id !== messageID) });
      try {
        await api(`/api/sessions/${sessionID}/messages/${encodeURIComponent(messageID)}`, {
          method: "DELETE",
        });
      } catch (e: any) {
        if (e?.status !== 401) {
          set({ messages: before });
          get().toast(String(e?.message || e), "error");
        }
      }
    },

    // 只读不回写：用户没手动选过语言/主题时，不该替他把它钉死在存储里
    syncPrefs() {
      const splashOn = readJSON<boolean>(SPLASH_KEY, true);
      const fontUI = readJSON<string>(FONT_UI_KEY, "");
      const fontCode = readJSON<string>(FONT_CODE_KEY, "");
      const fontUISize = normalizeFontSize(readJSON<unknown>(FONT_UI_SIZE_KEY, FONT_SIZE_DEFAULT));
      const fontCodeSize = normalizeFontSize(readJSON<unknown>(FONT_CODE_SIZE_KEY, FONT_SIZE_DEFAULT));
      applyFonts(fontUI, fontCode, fontUISize, fontCodeSize);
      set({
        // asTheme 而不是直接把存储里的值当主题：认不出的值必须回落到默认值，让 store 和
        // 首屏 boot 脚本白名单同一套规矩。手机 App（Tauri 壳）默认是深色：原生窗口底色
        // 已是深色画布、状态栏图标走浅色，Web 首帧必须同色；用户手动选过则以存储为准。
        theme: (() => {
          const raw = localStorage.getItem(THEMED);
          const fallback = isDesktop() || isMyGoShell() ? "dark" : "light";
          return raw === null ? fallback as Theme : asTheme(readJSON<string>(THEMED, fallback));
        })(),
        lang: detectLang(),
        sound: readJSON<boolean>(SOUND_KEY, true),
        tagline: (() => {
          const v = readJSON<unknown>(TAGLINE_KEY, "");
          return typeof v === "string" ? v : "";
        })(),
        goldBadge: readJSON<string>(BADGE_KEY, ""),
        sidebarOpen: readJSON<boolean>(SIDEBAR_KEY, true),
        splashEnabled: splashOn,
        flowAuto: readJSON<boolean>(FLOW_AUTO_KEY, true),
        // 工作区清单重启后要回来：加了不删就一直在，不受重启与换 serve 目录影响。
        // 去重与清空脏值在这里做一次，老存储里可能留着空串或重复目录。
        workspaces: (() => {
          const saved = readJSON<unknown>(WORKSPACES_KEY, []);
          if (!Array.isArray(saved)) return [];
          const dirs = saved.filter((d): d is string => typeof d === "string" && d.trim() !== "");
          return dirs.filter((d, i) => dirs.indexOf(d) === i);
        })(),
        wallpaper: readWallpaper(),
        welcomePersistent: readJSON<boolean>(WELCOME_PERSISTENT_KEY, false),
        workgroupEnabled: readJSON<boolean>(WORKGROUP_ENABLED_KEY, true),
        sidebarWidth: (() => {
          const w = readJSON<number>(SIDEBAR_WIDTH_KEY, SIDEBAR_WIDTH_DEFAULT);
          return typeof w === "number" && Number.isFinite(w)
            ? Math.max(SIDEBAR_WIDTH_MIN, Math.min(SIDEBAR_WIDTH_MAX, Math.round(w)))
            : SIDEBAR_WIDTH_DEFAULT;
        })(),
        panelWidth: (() => {
          const w = readJSON<number>(PANEL_WIDTH_KEY, PANEL_WIDTH_DEFAULT);
          return typeof w === "number" && Number.isFinite(w)
            ? Math.max(PANEL_WIDTH_MIN, Math.min(PANEL_WIDTH_MAX, Math.round(w)))
            : PANEL_WIDTH_DEFAULT;
        })(),
        workgroupColWidth: (() => {
          const w = readJSON<number>(WORKGROUP_COL_WIDTH_KEY, WORKGROUP_COL_WIDTH_DEFAULT);
          return typeof w === "number" && Number.isFinite(w)
            ? Math.max(WORKGROUP_COL_WIDTH_MIN, Math.min(WORKGROUP_COL_WIDTH_MAX, Math.round(w)))
            : WORKGROUP_COL_WIDTH_DEFAULT;
        })(),
        fontUI,
        fontCode,
        fontUISize,
        fontCodeSize,
        // 关着开屏时首帧就撤掉它：水合前那段脚本已用 data-splash-off 把 .splash
        // 藏住，这里补上状态，欢迎页照旧由 boot 接手，用户一眼开屏都看不见
        ...(splashOn ? null : { splash: false }),
      });
    },

    setTheme(v) {
      set({ theme: v });
      localStorage.setItem(THEMED, JSON.stringify(v));
      const root = document.documentElement;
      if (root.dataset.theme === v) return;
      root.dataset.themeSwitching = "1";
      root.dataset.theme = v;
      cancelAnimationFrame(themeFrame);
      themeFrame = requestAnimationFrame(() => {
        themeFrame = requestAnimationFrame(() => {
          delete root.dataset.themeSwitching;
          themeFrame = 0;
        });
      });
    },

    setLang(v) {
      set({ lang: v });
      localStorage.setItem(LANG_KEY, v);
      setApiLang(v);
      document.documentElement.lang = v === "zh" ? "zh-CN" : "en";
    },

    setSound(v) {
      set({ sound: v });
      localStorage.setItem(SOUND_KEY, JSON.stringify(v));
    },

    setTagline(v) {
      set({ tagline: v });
      try {
        localStorage.setItem(TAGLINE_KEY, JSON.stringify(v));
      } catch {
        // localStorage 不可用时仅本次会话生效
      }
      syncMyGoPrefs({ tagline: v });
    },

    setGoldBadge(v) {
      const trimmed = v.trim();
      set({ goldBadge: trimmed });
      localStorage.setItem(BADGE_KEY, JSON.stringify(trimmed));
    },

    // 只影响下次启动：这一屏已经放过了就不再补放，关掉也不把正在放的掐断
    setSplashEnabled(v) {
      set({ splashEnabled: v });
      localStorage.setItem(SPLASH_KEY, JSON.stringify(v));
      if (v) delete document.documentElement.dataset.splashOff;
      else document.documentElement.dataset.splashOff = "1";
    },

    setFlowAuto(v) {
      set({ flowAuto: v });
      localStorage.setItem(FLOW_AUTO_KEY, JSON.stringify(v));
    },

    setWallpaper(zone, patch) {
      const next = { ...get().wallpaper, [zone]: { ...get().wallpaper[zone], ...patch } };
      // 立即更新内存态：UI 上的百分比、展示位置与壁纸都是读它渲染的，必须逐帧跟手。
      set({ wallpaper: next });
      // 写盘去抖：拖动滑块时只在停手后落一次盘，避免每帧重新序列化几 MB 的 data URL。
      if (wallpaperSaveTimer) clearTimeout(wallpaperSaveTimer);
      // 写盘取最新的整份配置，而不是闭包里的 next（去抖窗口内可能又改了别的区）。
      wallpaperSaveTimer = setTimeout(() => {
        wallpaperSaveTimer = null;
        writeWallpaper();
      }, 250);
    },

    setWelcomePersistent(v) {
      set({ welcomePersistent: v });
      try {
        localStorage.setItem(WELCOME_PERSISTENT_KEY, JSON.stringify(v));
      } catch {
        // localStorage 不可用时仅本次会话生效
      }
    },

    setWorkgroupEnabled(v) {
      set({ workgroupEnabled: v });
      try {
        localStorage.setItem(WORKGROUP_ENABLED_KEY, JSON.stringify(v));
      } catch {
        // localStorage 不可用时仅本次会话生效
      }
      // 关闭时正停在 Bot群工作 面板上，就收起它，免得留下一列点不到入口的面板。
      if (!v && get().panel === "workgroup") set({ panel: get().welcomePersistent ? "welcome" : null });
    },

    setSidebarWidth(w) {
      const next = Math.max(SIDEBAR_WIDTH_MIN, Math.min(SIDEBAR_WIDTH_MAX, Math.round(w)));
      set({ sidebarWidth: next });
      try {
        localStorage.setItem(SIDEBAR_WIDTH_KEY, JSON.stringify(next));
      } catch {
        // localStorage 不可用时仅本次会话生效
      }
    },

    setPanelWidth(w) {
      const next = Math.max(PANEL_WIDTH_MIN, Math.min(PANEL_WIDTH_MAX, Math.round(w)));
      set({ panelWidth: next });
      try {
        localStorage.setItem(PANEL_WIDTH_KEY, JSON.stringify(next));
      } catch {
        // localStorage 不可用时仅本次会话生效
      }
    },

    setWorkgroupColWidth(w) {
      const next = Math.max(WORKGROUP_COL_WIDTH_MIN, Math.min(WORKGROUP_COL_WIDTH_MAX, Math.round(w)));
      set({ workgroupColWidth: next });
      try {
        localStorage.setItem(WORKGROUP_COL_WIDTH_KEY, JSON.stringify(next));
      } catch {
        // localStorage 不可用时仅本次会话生效
      }
    },

    setFontUI(v) {
      set({ fontUI: v });
      localStorage.setItem(FONT_UI_KEY, JSON.stringify(v));
      localStorage.setItem(FONT_UI_STACK_KEY, JSON.stringify(fontStack(v, "ui")));
      applyFonts(v, get().fontCode, get().fontUISize, get().fontCodeSize);
    },

    setFontCode(v) {
      set({ fontCode: v });
      localStorage.setItem(FONT_CODE_KEY, JSON.stringify(v));
      localStorage.setItem(FONT_CODE_STACK_KEY, JSON.stringify(fontStack(v, "code")));
      applyFonts(get().fontUI, v, get().fontUISize, get().fontCodeSize);
    },

    setFontUISize(v) {
      const next = normalizeFontSize(v);
      set({ fontUISize: next });
      localStorage.setItem(FONT_UI_SIZE_KEY, JSON.stringify(next));
      applyFonts(get().fontUI, get().fontCode, next, get().fontCodeSize);
    },

    setFontCodeSize(v) {
      const next = normalizeFontSize(v);
      set({ fontCodeSize: next });
      localStorage.setItem(FONT_CODE_SIZE_KEY, JSON.stringify(next));
      applyFonts(get().fontUI, get().fontCode, get().fontUISize, next);
    },

    // 只负责把目录选回来：桌面壳走原生选择器，浏览器里没有原生目录框，返回 null 由
    // 调用方叫用户手填。这里不读也不写 workspaces —— 那是 Sidebar 的本地列表。
    async pickWorkspaceDir() {
      if (!canPickWorkspaceDir()) return null;
      return pickFolder();
    },

    // 新任务在选工作区之前就有地方落（系统临时目录），于是换目录不能走「换 serve -dir
    // 并重启 sidecar」那条路 —— 那会把整个应用带去另一个目录。这里只换这条草稿的
    // location：它的消息从此写进选中的目录，别的工作区不动。
    async chooseDraftWorkspace() {
      if (!canPickWorkspaceDir()) return null;
      const dir = await pickFolder();
      if (!dir) return null;
      get().addWorkspace(dir);
      if (get().drafting) get().patchDraft({ location: dir });
      return dir;
    },

    // 加的目录存 localStorage：不加不删就一直在，不受重启与换 serve 目录影响。
    // 壳事件载荷的两种形状（目录 / Result 的 Err 对象）在 pickFolder 里已经收成
    // 字符串或 null，这里再挡一次：非字符串进来只会得到 dir.trim is not a function。
    addWorkspace(dir) {
      if (typeof dir !== "string") return;
      const path = dir.trim();
      if (!path) return;
      const next = [...new Set([...get().workspaces, path])];
      set({ workspaces: next });
      localStorage.setItem(WORKSPACES_KEY, JSON.stringify(next));
    },

    // 只从快捷入口里拿掉：目录本身和里面的会话都不动。
    removeWorkspace(dir) {
      const next = get().workspaces.filter((d) => d !== dir);
      set({ workspaces: next });
      localStorage.setItem(WORKSPACES_KEY, JSON.stringify(next));
    },

    // 收起与否是布局偏好，不是这一页的选择：存起来，下次开窗口还在原位
    setSidebarOpen(open) {
      set({ sidebarOpen: open });
      localStorage.setItem(SIDEBAR_KEY, JSON.stringify(open));
    },

    // 同值短路：稳定的 ref 回调在重渲染时不会再 detach/attach，但别处仍可能重复
    // 传同一个元素。每次都 set 会让订阅 topbarSlots 的 portal 多做一轮 null→元素
    // 的抖动，标题在那一瞬消失。相同就跳过，宿主元素没变就不惊动 React。
    setTopbarSlot(which, el) {
      if (get().topbarSlots[which] === el) return;
      set((s) => ({ topbarSlots: { ...s.topbarSlots, [which]: el } }));
    },

    bumpChatColTick() {
      set((s) => ({ chatColTick: s.chatColTick + 1 }));
    },

    toast(text, kind = "info") {
      // 服务端老版本或个别路径仍会把 Go 的裸取消文案送出来；用户按的是"中止"，
      // 看到的就该是确认，而不是一行库名腔的机器话。消息体里那句照原文展示。
      if (/^\s*context canceled\s*$/.test(text)) text = translate(get().lang, "turn.cancelled");
      const id = toastSeq++;
      set({ toasts: [...get().toasts, { id, kind, text }] });
      setTimeout(() => get().dismissToast(id), 4200);
    },

    dismissToast(id) {
      set({ toasts: get().toasts.filter((t) => t.id !== id) });
    },
  };
});

// 壁纸写盘去抖的兜底：窗口关闭/刷新（含桌面壳退出）时把还没落盘的那一帧补上。
if (typeof window !== "undefined") window.addEventListener("pagehide", flushWallpaper);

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
