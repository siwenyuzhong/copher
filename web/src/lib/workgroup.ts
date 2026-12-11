// 工作群 → 后端真实多 agent 执行的桥接。
//
// t3code 的三件套（能力矩阵 / 父子任务投影 / 委派工具）在 copher 后端已有对应物：
//   - 能力矩阵：每个内置 agent 有自己的 tools 白名单与 depth 预算（internal/agent/context.go）
//   - 委派工具：build agent 自带 subagent/fanout 工具，可派生子会话
//   - 父子投影：Manager.Spawn 派生子会话，结果汇总回父会话
// 工作群不重造这套机制，只负责把「成员 + 角色」翻译成一段明确的分工 prompt，
// 交给 wake 模式的 ambient 任务执行：后端 build agent 会按指令用 subagent 委派给
// 对应能力的 agent，任务状态与结果由 ambient 的任务记录聚合，前端轮询即可展示。

import { api } from "./api";

export type Role = "think" | "execute" | "verify";

// 能力矩阵：把每个内置 Bot 映射到后端真实存在的 agent + 它擅长的角色。
// agent 名取自 internal/config/config.go 的 defaultAgents()：
//   opencode —— 跑在 OpenCode 真实 harness 里的 agent（runtime: opencode），没装就回落内置引擎
//   plan   —— 只读规划（Tools 白名单 + deny edit/shell/远程）
//   build  —— 全能执行，带 subagent 委派工具（默认主 agent）
//   review —— 只读审查，核对产出质量
//   explore—— 快速只读探查，白名单里没有 git
//   general—— 通用子 agent，不写 Tools 即不限工具
//
// 这里只记录「哪个 Bot 用哪个后端 agent」这件后端不知道的事。agent 实际能不能编辑、
// 能不能跑命令，不在这张表里猜：那由 /api/agents 返回的真实 Tools / Permissions 决定，
// 见 fetchAgentCapabilities。表里写死一份能力描述，改后端白名单时它不会跟着变。
export interface BotCapability {
  agent: string;
  // 这个 Bot 默认更适合哪个角色（未手动指定角色时按此预选）。
  preferred: Role;
  // 入群时预选的默认模型；未指定时使用父会话模型。
  defaultModel?: string;
}

export const BOT_CAPABILITIES: Record<string, BotCapability> = {
  // 这五个 Bot 真的跑在自己的程序里：agent 与 botId 同名，runtime 由后端
  // internal/app/runtimes.go 的 registry 指定。程序没装时后端回落到内置引擎，
  // 界面上的 runtime 徽标读的是 /api/agents 的 Runtime 字段，所以不算撒谎。
  opencode: { agent: "opencode", preferred: "execute" },
  codex: { agent: "codex", preferred: "execute" },
  antigravity: { agent: "antigravity", preferred: "think" },
  "claude-code": { agent: "claude-code", preferred: "verify" },
  qoder: { agent: "qoder", preferred: "think" },
  // workbuddy 没有可驱动的协议，仍旧走 copher 自己的内置 agent。
  workbuddy: { agent: "general", preferred: "execute" },
};

export function agentFor(botId: string): string {
  return BOT_CAPABILITIES[botId]?.agent ?? "general";
}

// 一个 agent 实际能做什么，从后端的工具白名单与权限规则推出来。
//
// 这是能力矩阵的真实值：判断一个 Bot 能不能「改文件」「跑命令」，看的是它绑定的
// agent 在 /api/agents 里的 Tools 与 Permissions，而不是前端那张表。后端定义了
// 白名单却不说能做什么时，这里也不猜——读不到就返回 undefined，UI 就不显示徽标。
export interface AgentCapability {
  agent: string;
  // 能否写文件（有 edit/write 类工具且权限没禁 edit）。
  canEdit: boolean;
  // 能否执行命令（有 shell 工具且权限没禁 shell）。
  canShell: boolean;
  // 是否给了工具白名单；空表示不限。
  toolCount: number;
  // 是否跑在外部 agent runtime 里（后端 Agent.Runtime 非空）。
  runtime?: string;
}

// 会写文件的工具名。后端加新工具时要在这里补一行，否则能力徽标会低估这个 agent。
const WRITE_TOOLS = new Set(["edit", "multi_edit", "write", "patch", "apply_patch"]);
const SHELL_TOOLS = new Set(["shell", "shell_session", "terminal", "background"]);
const ADDITIVE_TOOLS = new Set(["edit", "multi_edit", "write", "patch", "apply_patch", "shell", "shell_session", "terminal", "notebook_edit"]);

interface RawAgent {
  tools?: string[] | null;
  disableTools?: string[] | null;
  permissions?: { action?: string; effect?: string }[] | null;
  runtime?: string | null;
  mode?: string;
}

// deriveCapability 把后端的 agent 配置翻译成能力徽标。
export function deriveCapability(name: string, raw: RawAgent | undefined): AgentCapability | undefined {
  if (!raw) return undefined;
  const allow = raw.tools ?? [];
  const deny = raw.disableTools ?? [];
  const denied = (action: string) =>
    (raw.permissions ?? []).some((r) => r.action === action && (r.effect ?? "").toLowerCase() === "deny");

  // 白名单为空表示不限工具：此时能做什么由 disableTools 与权限规则决定，
  // 而不是由「白名单里有什么」决定——这正是 defaultAgents() 里 general 的写法。
  const unrestricted = allow.length === 0;
  const has = (set: Set<string>) => {
    if (unrestricted) {
      for (const t of ADDITIVE_TOOLS) if (set.has(t) && !deny.includes(t)) return true;
      return false;
    }
    return allow.some((t) => set.has(t) && !deny.includes(t));
  };

  return {
    agent: name,
    canEdit: has(WRITE_TOOLS) && !denied("edit"),
    canShell: has(SHELL_TOOLS) && !denied("shell"),
    toolCount: allow.length,
    runtime: raw.runtime ?? undefined,
  };
}

// fetchAgentCapabilities 读取后端的 agent 表，产出 后端 agent 名 → 能力。
//
// 一个请求换来整张表：工作群里每个 Bot 的能力徽标都从这一份真值渲染，而不是各算各的。
export async function fetchAgentCapabilities(): Promise<Record<string, AgentCapability>> {
  const res = await api<{ agents?: Record<string, RawAgent> }>("/api/agents");
  const out: Record<string, AgentCapability> = {};
  for (const [name, raw] of Object.entries(res.agents ?? {})) {
    const cap = deriveCapability(name, raw);
    if (cap) out[name] = cap;
  }
  return out;
}

// capabilityForBot 找出某个 Bot 绑定的 agent 的能力。后端没返回这个 agent
// （例如用户删掉了默认 agent）时返回 undefined，调用方据此不画徽标。
export function capabilityForBot(
  botId: string,
  table: Record<string, AgentCapability> | null,
): AgentCapability | undefined {
  if (!table) return undefined;
  return table[agentFor(botId)];
}

// 角色 → 后端 agent 的推荐映射。用户没按角色指定具体 Bot 时，用这套兜底。
const ROLE_AGENT: Record<Role, string> = {
  think: "plan",
  execute: "build",
  verify: "review",
};

export interface MemberRole {
  botId: string;
  name: string;
  role: Role;
  // 该成员执行 subagent 时使用的模型；空值表示跟随父会话模型。
  model?: string;
}

// 生成分工 prompt。核心：让主 agent 用 subagent 工具按成员角色委派，
// 每个成员绑定一个真实 agent，最后汇总三方结果。这就是"父子任务投影"的落地。
//
// 这份文本只在用户真实下令时拼在他那句话前面（见 Composer 的 groupBrief），
// 所以不再包含「先报到」那一阶段：签到全在前端本地完成，模型根本不参与。
// 开头也不再写任务标题——它会被 makeTitle 当成首句去起会话名，而标题现在
// 应该完全取决于用户输入的命令。
export function buildDelegatePrompt(desc: string, members: MemberRole[], workdir?: string): string {
  const lines: string[] = [];
  if (workdir?.trim()) {
    lines.push(
      `## 工作目录（最高优先级）`,
      `所有读写与命令都必须限定在这个目录：${workdir.trim()}`,
      "不要去 ambient/唤醒模式 或其它目录找项目文件；本任务的实际工作区就是这里。",
    );
  }
  const brief = desc.trim();
  if (brief) {
    if (lines.length) lines.push("");
    lines.push("## 背景", brief);
  }

  lines.push("", "## 分工（按角色委派，不要一个人全做完）");
  for (const role of ["think", "execute", "verify"] as Role[]) {
    const assigned = members.filter((m) => m.role === role);
    if (assigned.length === 0) continue;
    const label = role === "think" ? "思考/规划" : role === "execute" ? "执行/实现" : "测试/验收";
    for (const m of assigned) {
      const agent = agentFor(m.botId);
      const model = m.model?.trim();
      lines.push(
        `- **${label}** — ${m.name}（agent: ${agent}${model ? `, model: ${model}` : ""}）：用 subagent 委派给 ${agent}${model ? ` 并指定 model=${model}` : ""}，${roleInstruction(role)}`,
      );
    }
  }
  const unassigned = members.filter((m) => !m.role);
  if (unassigned.length) {
    lines.push(
      "",
      "未分配角色的成员，可按需作为辅助：",
      ...unassigned.map((m) => {
        const model = m.model?.trim();
        return `- ${m.name}（agent: ${agentFor(m.botId)}${model ? `, model: ${model}` : ""}）`;
      }),
    );
  }
  lines.push(
    "",
    "## 输出要求",
    "调用 subagent 工具时，每个任务都要带上对应成员的 agent 与 model（若已指定），不要用其他模型代替。",
    "按「思考 → 执行 → 测试验收」三段汇总每个角色的产出，明确哪个结论来自哪个 Bot。",
  );
  return lines.join("\n");
}

function roleInstruction(role: Role): string {
  switch (role) {
    case "think":
      return "先分析任务、拆解方案、给出可执行的计划";
    case "execute":
      return "按计划落地实现，改动真实文件并自行验证";
    case "verify":
      return "检查前两方产出，测试并给出验收结论";
  }
}

// 群成员的 @handle，就是 Bot 在群里被人点名的那个词：OpenCode、WorkBuddy……。
// 显示名去掉空白与标点，所以「Claude Code」打成 @ClaudeCode 也能对上。
export function mentionHandle(name: string): string {
  return (name || "").replace(/[^\p{L}\p{N}_-]/gu, "");
}

// 找出用户这句话里 @ 了谁。返回成员数组，按在句子里出现的先后。
//
// 只在群成员里找：@hum 这样的技能名、@别人的邮箱都不该被当成点名。比较忽略大小写，
// 因为没人会在中文句子里精确打全 OpenCode 的每个字母。
export function mentionedMembers(text: string, members: MemberRole[]): MemberRole[] {
  const hits: { at: number; m: MemberRole }[] = [];
  for (const m of members) {
    const handle = mentionHandle(m.name) || mentionHandle(m.botId);
    if (!handle) continue;
    const at = (text || "").toLowerCase().indexOf(`@${handle.toLowerCase()}`);
    if (at >= 0) hits.push({ at, m });
  }
  return hits.sort((a, b) => a.at - b.at).map((h) => h.m);
}

// 点名委派的指令：补在分工说明后面，只让被 @ 到的人动手。
//
// 不分段的话，主 agent 看到分工表就会把三段全派出去——用户点名是想省掉别人，
// 结果还是三个都在跑。所以这里明确写出「本次只派这些人」以及没点到的人别动。
export function buildMentionBrief(members: MemberRole[]): string {
  if (members.length === 0) return "";
  const who = members.map((m) => {
    const agent = agentFor(m.botId);
    const model = m.model?.trim();
    return `- **${m.name}**（agent: ${agent}${model ? `, model: ${model}` : ""}）`;
  });
  return [
    "## 本次点名（用户用 @ 指定了执行者）",
    "这条指令只交给下面这些成员，用 subagent 委派给他们：",
    ...who,
    "没有被点名的成员这次不要派活，也不要替他们产出。",
    "其余规则（工作目录、角色的职责、汇总要求）照旧。",
  ].join("\n");
}

// 提交工作群任务：创建一条普通会话，不建 wake/ambient 任务。
//
// 不要把 wake 任务当群任务的载体：后端一建任务就起 build 会话、拿 input 当首句话
// 去调模型，于是用户刚进对话框就看到一整段模型思考。群任务的开场与报到全在本地
// 渲染（GroupSignIn / WorkgroupPanel），模型只在用户真的下令时才被调用。
export async function submitGroupTask(workdir?: string): Promise<{ id: string; sessionID: string }> {
  const s = await api<{ id: string }>("/api/sessions", {
    method: "POST",
    body: { mode: "default", location: workdir?.trim() || undefined },
  });
  return { id: s.id, sessionID: s.id };
}

// 群任务进对话框时「你」说的第一句话。它只存在于界面里：不发接口、不进对话、
// 不触发模型，所以永远不会成为会话标题的素材。
export const GROUP_KICKOFF = "大家好，准备开工～";

// 让后端把一条会话已有的对话总结成一句标题。新建群任务不再要求手写标题和描述：
// 标题从当前对话里读出来，描述字段整个去掉。
// 会话里还没有可读的用户/助手消息时后端返回 400，调用方自己降级（留空或沿用旧标题）。
export async function summarizeSessionTitle(sessionID: string): Promise<string> {
  const res = await api<{ title?: string }>(`/api/sessions/${encodeURIComponent(sessionID)}/title`, {
    method: "POST",
    // 总结要点一次模型，按普通请求的 20s 上限很容易超时（长对话 + 小模型排队）。
    timeout: 60000,
  });
  return (res.title ?? "").trim();
}

// 群任务开在 A 区之外：任务列在中部的工作群区，对话走 C 区，而侧栏的「当前任务 /
// 唤醒模式 / 目录分类」是给普通会话准备的三摞，群任务会话混进去就会同时出现在两处。
// 这里把本地记录的群任务会话 id 全部交出去，让侧栏把它们整体摘掉。
//
// 两代存档都要认：早期群任务是一条 wake 任务（记 taskID = amb_*），现在是一条
// 普通会话（记 sessionID = ses_*）。读不到就返回空集——宁可多显示一条，也不要
// 因为一个坏存档让整列群任务在侧栏里冒出来。
export function groupSessionIDs(): Set<string> {
  const ids = new Set<string>();
  if (typeof localStorage === "undefined") return ids;
  try {
    const raw = localStorage.getItem("copher.workgroup.v1");
    if (!raw) return ids;
    const parsed = JSON.parse(raw) as { tasks?: { taskID?: string; sessionID?: string; id?: string }[] };
    for (const t of parsed.tasks ?? []) {
      if (t.sessionID) ids.add(t.sessionID);
      if (t.id?.startsWith("ses_")) ids.add(t.id);
    }
  } catch {
    return ids;
  }
  return ids;
}

// 群任务也是 wake 任务，会和 A 区「历史任务」共用同一份 wakewatchdog 数据。
// 侧栏要能把它们摘出去（群任务只在中部的工作群区里出现），所以这里暴露
// 本地已记录的群任务 id 集合。读不到就返回空集：宁可多显示一条，也不要漏掉。
export function groupTaskIDs(): Set<string> {
  const ids = new Set<string>();
  if (typeof localStorage === "undefined") return ids;
  try {
    const raw = localStorage.getItem("copher.workgroup.v1");
    if (!raw) return ids;
    const parsed = JSON.parse(raw) as { tasks?: { taskID?: string; sessionID?: string; id?: string }[] };
    for (const t of parsed.tasks ?? []) {
      if (t.taskID) ids.add(t.taskID);
      if (t.sessionID) ids.add(t.sessionID);
      if (t.id?.startsWith("amb_")) ids.add(t.id);
    }
  } catch {
    return ids;
  }
  return ids;
}

export interface GroupTaskStatus {
  id: string;
  status: "running" | "done" | "error" | string;
  // 后端 ambient 绑定的真实会话：ambient id 是 amb_*，sessionID 是 ses_*，打开对话框必须用后者。
  sessionID?: string;
  progress?: string;
  result?: string;
  resultBrief?: string;
}

// 拉取任务状态：wakewatchdog?done=1 返回全部 wake 任务（含 running/completed/failed），
// 与侧栏任务中心共用同一份数据源，不额外造轮子。
export async function fetchGroupTaskStatuses(): Promise<GroupTaskStatus[]> {
  const res = await api<{ running?: GroupTaskStatus[]; completed?: GroupTaskStatus[]; failed?: GroupTaskStatus[] }>(
    "/api/ambient/wakewatchdog?done=1",
  );
  return [...(res.running || []), ...(res.completed || []), ...(res.failed || [])];
}

export async function deleteGroupTask(id: string): Promise<void> {
  await api(`/api/ambient/tasks/${encodeURIComponent(id)}`, { method: "DELETE" });
}

// 群任务进入会话后要展示的成员信息。它跟着会话 id 存在本地：点「新建群任务」
// 拿到 ambient 的真实 sessionID 后写入，ChatPanel 打开这条会话时读出来，
// 在消息列顶部画出每个 Bot 的图标、名字、角色和模型。
export interface GroupDialogMember {
  botId: string;
  name: string;
  role: Role;
  model?: string;
}

export interface GroupDialog {
  sessionID: string;
  taskID: string;
  title: string;
  members: GroupDialogMember[];
  // 分工说明（成员、角色、工作区、输出要求）。首条消息只发开工语，所以它存在这里；
  // 用户在对话框里真正下令时，ChatPanel 把它拼到那条指令前面再发。
  brief?: string;
  startedAt: number;
}

const DIALOG_KEY = "copher.workgroup.dialogs.v1";

function loadDialogs(): Record<string, GroupDialog> {
  if (typeof localStorage === "undefined") return {};
  try {
    const raw = localStorage.getItem(DIALOG_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw) as Record<string, GroupDialog>;
    return parsed && typeof parsed === "object" ? parsed : {};
  } catch {
    return {};
  }
}

// 只保留最近 20 条，群任务多起来也不让 localStorage 无限长。
export function saveGroupDialog(dialog: GroupDialog): void {
  if (typeof localStorage === "undefined") return;
  try {
    const all = loadDialogs();
    all[dialog.sessionID] = dialog;
    const kept = Object.fromEntries(
      Object.values(all)
        .sort((a, b) => b.startedAt - a.startedAt)
        .slice(0, 20)
        .map((d) => [d.sessionID, d]),
    );
    localStorage.setItem(DIALOG_KEY, JSON.stringify(kept));
  } catch {
    /* 本地存储不可用时只是不展示开场卡片，不阻断任务 */
  }
}

export function groupDialogFor(sessionID: string | null | undefined): GroupDialog | null {
  if (!sessionID || typeof localStorage === "undefined") return null;
  return loadDialogs()[sessionID] ?? null;
}

// botForAgent 把一条消息上的 agent 名还原成群里的那个 Bot（返回 botId）。
//
// 群任务里 Bot 是作为 subagent 跑的，消息落回来只有 agent 名。可 agent 名并不唯一
// 对应一个 Bot：workbuddy 用 general —— 这个名字 Copher 自己的子 agent 也在用。
// 所以先查这个群的成员表：agent 名对得上成员绑定的 agent，才算那个 Bot 说的；
// 对不上（或者这条会话根本不是群任务）就返回 null，由调用方按 Copher 自己画。
//
// 两个成员绑同一个 agent 时这里不猜：猜错会把一个人的活记到另一个人头上，
// 比不显示更糟，所以这种情况也返回 null。
export function botForAgent(sessionID: string | null | undefined, agent: string | undefined): string | null {
  const name = (agent || "").trim();
  if (!sessionID || !name) return null;
  const dialog = groupDialogFor(sessionID);
  if (!dialog) return null;
  // Bot 的 agent 名与它的 botId 同名时（opencode/codex/antigravity/claude-code/qoder），
  // 直接命中就是最确切的证据。
  for (const m of dialog.members) {
    if (m.botId === name) return m.botId;
  }
  const byAgent = dialog.members.filter((m) => agentFor(m.botId) === name);
  return byAgent.length === 1 ? byAgent[0].botId : null;
}


// 每个 agent 的能力一句话说明。
//
// Deprecated: 这是前端写的座右铭，不是能力。它描述的「只读」「可委派」只在默认
// 配置下成立，用户改了 agent 的 tools/permissions 之后它就开始撒谎。新的 UI 读
// deriveCapability 从 /api/agents 推出的真实徽标。保留这个导出只为不破坏还在引用
// 它的旧调用点，不要在新代码里用它。
export const CAPABILITY_LABEL: Record<string, string> = {
  opencode: "外部 OpenCode harness",
  codex: "外部 Codex harness",
  antigravity: "外部 Antigravity harness",
  "claude-code": "外部 Claude Code harness",
  qoder: "外部 Qoder harness",
  build: "全能执行 · 可委派子任务",
  general: "通用执行 · 多步骤研究",
  plan: "只读规划 · 设计不落地",
  explore: "快速探查 · 只读定位",
  review: "审查验收 · 只读核对",
};
