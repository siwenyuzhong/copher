// 会话分组的共享逻辑：桌面侧栏和手机任务列表用的是同一套“项目/置顶/归档”分组，
// 以及同一个按分类新建的目录规则。放在这里避免两处各写一份、目录语义慢慢漂移。

import { baseName, commonAncestor, shortRef } from "@/lib/format";
import type { Session, SessionView } from "@/lib/types";

export const ARCHIVED = "archived";
export const AMBIENT_WAKE_GROUP = "ambient:wake";
// 定时任务的会话：与唤醒模式同一套做法——后端在建会话时写死这个 groupID，
// 这里据此把它们从目录分类里摘出来，放进「任务历史」自己的那一摞。
export const JOB_SCHEDULED_GROUP = "job:scheduled";
export const CURRENT_TASKS = "current-tasks";
// 侧栏里那个总根：「工作区」下面是用户自己加的目录分类（以及所有项目分组），
// 同时也是不按目录走的那几摞（置顶/唤醒/归档）所在的范围。
export const WORKSPACES = "workspaces";
// 侧栏顶上那个「工作区」不是分类头，而是一段范围：下面平铺的就是各目录分类。
export const WORKSPACES_START = "workspaces:start";
// 「任务历史」同样是范围：它之下是当前任务、置顶、唤醒、定时任务与归档这几摞不按目录走的会话。
// 它与 WORKSPACES_START 一样是零宽区间标记，`workspaceGroups` 必须把它挡在外面，
// 否则它会被当成一个没有会话的目录分类。
export const HISTORY_START = "history:start";

export interface ShownGroup {
  key: string;
  label: string;
  title: string;
  // 这组会话所在的工作目录：组头「+」新建时把草稿钉在这里，而不是当前 serve 的目录。
  dir: string;
  list: Session[];
}

// 「任务历史」范围里那一摞已经跑完的会话。与「当前任务」对称：它装的是 idle/error
// 的、没置顶也没归档的，也就是「这条聊完了，我看过就算」的那一堆。
// 以前它们落在各自的目录分类里，于是任务历史那一整段底下只有「当前任务」，
// 一跑完就滑到上面去了——历史反倒不在「历史」里。
export const HISTORY_TASKS = "history-tasks";
// 「没选工作区」的新任务落在服务端临时目录（scratchWorkspace），其 projectID 会按
// serve 所在项目推导，于是跟那个项目的其它会话混进同一个目录分类。给它们单独一个
// 「临时会话」分类，按 location 识别后从目录分类里摘出来。
export const TEMP_SESSIONS = "temp-sessions";

export function byNewest(a: Session, b: Session): number {
  // 运行中的会话用 createdAt 固定排序：并发执行时 updatedAt 被事件流不断刷新，
  // 两条任务会因此来回换位。用创建时间排序后，开始早的始终在上面，位置不再跳动。
  const aRun = a.status === "running" || a.status === "waiting";
  const bRun = b.status === "running" || b.status === "waiting";
  if (aRun && bRun) {
    return b.createdAt > a.createdAt ? 1 : b.createdAt < a.createdAt ? -1 : 0;
  }
  return b.updatedAt > a.updatedAt ? 1 : b.updatedAt < a.updatedAt ? -1 : 0;
}

// label/title 来自 t()，由调用方传入，避免这个纯函数依赖 store。
export function buildSessionGroups(opts: {
  sessions: Session[];
  views: Record<string, SessionView>;
  workdir: string;
  query: string;
  pinnedLabel: string;
  archivedLabel: string;
  ambientLabel?: string;
  scheduledLabel?: string;
  currentLabel?: string;
  // 群任务会话的 id：它们开在工作群区，A 区的任何分组（当前任务、唤醒模式、
  // 目录分类）都不该再列一遍——同一个对话在两处各出现一次，用户分不清哪个是真的。
  excludeIDs?: Set<string>;
  // 「没选工作区」的任务落在服务端的系统临时目录里（见 store 的 scratchWorkspace）。
  // 这类目录不参与组名推导：会话是按 projectID 摞在一起的，一条临时目录的会话会把
  // 同项目其余几十条的公共祖卡拉到根上，分类名于是变成孤零零一个「/」。
  scratchWorkspace?: string;
  tempLabel?: string;
}): ShownGroup[] {
  const { sessions, views, workdir, query, pinnedLabel, archivedLabel } = opts;
  const tempLabel = opts.tempLabel || "临时会话";
  const scratch = opts.scratchWorkspace || "";
  const ambientLabel = opts.ambientLabel || "唤醒模式";
  const scheduledLabel = opts.scheduledLabel || "定时任务";
  const currentLabel = opts.currentLabel || "当前任务";
  const exclude = opts.excludeIDs;
  // 空壳会话不进侧栏：点「新对话」会在后端立刻建出一条会话，之后用户没发消息就走了，
  // 它就永远停在「标题为空、没跑过任何回合」的样子。以前这种会话会顶着 ses_xxx 的 id
  // 排在历史任务里，点开一片空白。判定要求两条同时成立——标题是空的**且**没有回合
  // 记录——所以哪怕模型标题还没生成、但已经聊过一轮的会话（lastTurnOutcome 有值、
  // usage 非零）照旧列出来，不会把真任务藏掉。
  const isBlank = (s: Session) => {
    if ((s.title || "").trim()) return false;
    if (s.status === "running" || s.status === "waiting") return false;
    if (s.lastTurnOutcome) return false;
    const u = s.usage;
    return !u || ((u.input || 0) === 0 && (u.output || 0) === 0 && (u.cacheRead || 0) === 0 && (u.cacheWrite || 0) === 0 && (u.cost || 0) === 0);
  };
  const base = (exclude?.size ? sessions.filter((s) => !exclude.has(s.id)) : sessions).filter((s) => !isBlank(s));
  const q = query.trim().toLowerCase();
  const filtered = q
    ? base.filter(
        (s) =>
          (s.title || "").toLowerCase().includes(q) ||
          s.id.toLowerCase().includes(q) ||
          (s.model || "").toLowerCase().includes(q),
      )
    : base;

  const current: Session[] = [];
  const pinned: Session[] = [];
  const archived: Session[] = [];
  const ambient: Session[] = [];
  const scheduled: Session[] = [];
  const temp: Session[] = [];
  let hasScratch = false;
  // 正在执行的会话（running/waiting）统一抽到最顶部的「当前任务」：执行完回到
  // idle/error 自然落回各自的置顶/目录分类，不需要额外记录归属。
  // 运行中优先于置顶和归档——否则一条正在跑的置顶任务会同时出现在两处，反而分散。
  const byProject = new Map<string, Session[]>();
  for (const s of filtered) {
    const isActive = s.status === "running" || s.status === "waiting";
    if (isActive) {
      current.push(s);
      continue;
    }
    const v = views[s.id];
    if (v?.archived) {
      archived.push(s);
      continue;
    }
    if (v?.pinned) {
      pinned.push(s);
      continue;
    }
    if (s.groupID?.startsWith("ambient:") || /^\[wake\]/.test(s.title || "")) {
      // 老版本群任务是一条 wake 任务，标题被固定成 "[wake] 大家好，准备开工～" 或
      // "[wake] # 团队任务：…"。这类会话在本地存档里已经没有 sessionID，只能按标题
      // 认出来；它们归中部的工作群区，不进「唤醒模式」，否则同一个群在两处各列一遍。
      if (/^\[wake\]\s*(大家好，准备开工|#\s*团队任务)/.test(s.title || "")) continue;
      ambient.push(s);
      continue;
    }
    if (s.groupID?.startsWith("job:")) {
      // 定时任务的会话不是某个目录里的任务：任务面板把「目标任务」交给排期自己，
      // 每次触发就落进这同一摞，和唤醒模式一样按分组归位，不跟着工作目录漂。
      scheduled.push(s);
      continue;
    }
    // 点「新对话」没自己选工作区时，草稿把 scratchWorkspace 写进 location；
    // 后端没有把这段路径反推成独立 project，而是留在 serve 项目的租户下。
    // 按路径认出它们，归到「临时会话」而不是那个项目的目录分类。
    if (scratch && s.location && s.location === scratch) {
      hasScratch = true;
      temp.push(s);
      continue;
    }
    const key = s.groupID || s.projectID || s.location || "default";
    const list = byProject.get(key);
    if (list) list.push(s);
    else byProject.set(key, [s]);
  }

  // 组名与组目录都只看「真工作区」：系统临时目录不参与，否则一条落在
  // /var/folders 的会话会把同项目其它几十条的公共祖卡拉到根上。
  // 整组都落在临时目录里时留空，让调用方退回 workdir/短 id：临时目录的末段
  // 是一串随机字符，当项目名比不显示更糟。
  const groupDirs = (list: Session[]): string[] =>
    list.map((s) => s.location).filter((d) => !!d && d !== scratch);

  // 组名要让人看出是哪个项目，而 projectID 是一串哈希：优先用会话自带的目录，
  // 一个项目横跨几个子目录时命名到它们共同的祖先上。
  function nameOf(key: string, list: Session[]): { label: string; title: string } {
    const ancestor = commonAncestor(groupDirs(list));
    if (ancestor) return { label: baseName(ancestor) || ancestor, title: ancestor };
    if (workdir) return { label: baseName(workdir), title: workdir };
    return { label: shortRef(key) || key, title: key };
  }

  // 临时目录的会话已在第一遍直接摘进 temp，不会进入 byProject；
  // 这样组名和目录也只看真工作区，serve 项目的目录分类不会再被临时路径污染。
  if (hasScratch) temp.sort(byNewest);

  const projects: ShownGroup[] = [];
  for (const [key, list] of byProject) {
    list.sort(byNewest);
    const dir = commonAncestor(groupDirs(list)) || workdir;
    projects.push({ key, list, dir, ...nameOf(key, list) });
  }
  // 组之间也按最新一条倒排，不然刚聊过的项目会卡在列表中间。
  projects.sort((a, b) => byNewest(a.list[0], b.list[0]));

  const out: ShownGroup[] = [];
  if (current.length) {
    current.sort(byNewest);
    out.push({
      key: CURRENT_TASKS,
      label: currentLabel,
      title: "",
      dir: workdir,
      list: current,
    });
  }
  if (pinned.length) {
    pinned.sort(byNewest);
    out.push({ key: "pinned", label: pinnedLabel, title: "", dir: workdir, list: pinned });
  }
  out.push(...projects);
  if (hasScratch) {
    out.push({
      key: TEMP_SESSIONS,
      label: tempLabel,
      title: scratch || tempLabel,
      dir: scratch || workdir,
      list: temp,
    });
  }
  if (ambient.length) {
    ambient.sort(byNewest);
    const dir = commonAncestor(ambient.map((s) => s.location)) || workdir;
    out.push({
      key: AMBIENT_WAKE_GROUP,
      label: ambientLabel,
      title: ambientLabel,
      dir,
      list: ambient,
    });
  }
  if (scheduled.length) {
    scheduled.sort(byNewest);
    const dir = commonAncestor(scheduled.map((s) => s.location)) || workdir;
    out.push({
      key: JOB_SCHEDULED_GROUP,
      label: scheduledLabel,
      title: scheduledLabel,
      dir,
      list: scheduled,
    });
  }
  // 归档这一摞始终只有一个头：点开是它自己展开，平时收着只显示条数。
  if (archived.length) {
    archived.sort(byNewest);
    out.push({ key: ARCHIVED, label: archivedLabel, title: "", dir: workdir, list: archived });
  }
  return out;
}

// 「工作区」两段之间的切法：按目录走的那几组（项目组）归工作区，其余（当前任务、
// 置顶、唤醒、定时任务、归档）不按目录走。只看 key 就够了，不用再看会话本身。
// 「当前任务」不归工作区：它不是目录分类，而是与「任务历史」同级的范围标题，
// 单独渲染成 11.5px 加粗。若留在这里，它会被 workspaceGroups 按 workdir 并进
// 目录分类，最后以 10px 小字的身份混进历史任务那一摞里。
export function isWorkspaceGroup(g: ShownGroup): boolean {
  return (
    g.key !== CURRENT_TASKS &&
    g.key !== "pinned" &&
    g.key !== AMBIENT_WAKE_GROUP &&
    g.key !== JOB_SCHEDULED_GROUP &&
    g.key !== ARCHIVED &&
    g.key !== HISTORY_START &&
    g.key !== HISTORY_TASKS &&
    g.key !== TEMP_SESSIONS
  );
}

// 用户在「工作区」里自己加的目录。目录里可能还没有任何会话，所以它不能只靠会话推出来：
// 这份清单单独存（store 的 workspaces，一串目录路径），空目录也要有一个头可以点进去新建任务。
export interface WorkspaceRef {
  dir: string;
  label: string;
}

export function workspaceGroups(refs: WorkspaceRef[], groups: ShownGroup[]): ShownGroup[] {
  const byKey = new Map<string, ShownGroup>();
  for (const g of groups) {
    if (!isWorkspaceGroup(g)) continue;
    const key = g.dir || g.key;
    const existing = byKey.get(key);
    if (!existing) {
      byKey.set(key, { ...g, list: [...g.list] });
      continue;
    }
    // 同一目录可能摊出多组（projectID/groupID 不同，例如新任务落进了另一个项目）。
    // 目录分类是按目录聚合的：只留第一组会让新任务那一组把同目录的历史任务整组盖掉
    // ——COPHER 只剩一条「你当前是什么模型」、删掉它才冒出二十几条就是这个原因。
    // 这里按目录合并，把被遮住的那批会话并回来。
    existing.list = [...existing.list, ...g.list].sort(byNewest);
  }
  const out: ShownGroup[] = refs.map((ref) => {
    const hit = byKey.get(ref.dir);
    if (hit) {
      byKey.delete(ref.dir);
      return { ...hit, label: ref.label || hit.label };
    }
    return { key: ref.dir, label: ref.label || baseName(ref.dir) || ref.dir, title: ref.dir, dir: ref.dir, list: [] };
  });
  out.push(...byKey.values());
  return out;
}

// 侧栏摊开的顺序：搜索时摊平成一摞（搜的是那条会话，中间夹分类只会把结果藏起来）；
// 平时就是「工作区」标题行 + 全部目录分类，历史那几摞（当前任务、置顶、唤醒、归档）
// 直接跟在后面，不再套一级「任务历史」—— 侧栏里只留一层分类头。
//
// WORKSPACES_START 是一个零宽的区间标记：它之上是工作区标题行与「添加工作区」，
// 之下直到列表末尾全是分类。找不到分界会让「不在工作区里」变得含糊，所以留一个。
export function buildSidebarGroups(opts: Parameters<typeof buildSessionGroups>[0] & {
  workspaces: string[];
  workspacesLabel: string;
  historyLabel: string;
  historyTasksLabel: string;
}): ShownGroup[] {
  const groups = buildSessionGroups(opts);
  // 存的是路径，名字就地由路径末段得来（同一份 baseName 兜底，不再另存一份 label）。
  const refs: WorkspaceRef[] = opts.workspaces.map((dir) => ({ dir, label: baseName(dir) || dir }));
  // 「工作区」只拿目录分类（按目录走的那几摞），会话本身随后由历史那一摞接手：
  // 一条跑完的任务挂在「任务历史」下，不再同时出现在目录分类里。
  const ws = workspaceGroups(refs, groups);
  const history = groups.filter((g) => !isWorkspaceGroup(g));
  // 「临时会话」是独立分类，和目录分类同级地排在「历史任务」下，不参与工作区合并。
  const temp = history.find((g) => g.key === TEMP_SESSIONS);
  // 「历史任务」底下再按工作区分一层：以前二十几条跑完的任务混在一摞里，看不出哪条
  // 属于哪个目录。子分组的 key 用目录本身，label 复用目录末段，与工作区那边同一套名字。
  // 目录下没有跑完的会话就不出这一层，免得空壳把列表撑长。
  const historyTasks: ShownGroup[] = [];
  for (const g of ws) {
    if (!g.list.length) continue;
    historyTasks.push({
      key: g.dir || g.key,
      label: g.label,
      title: g.title || g.dir,
      dir: g.dir,
      list: [...g.list].sort(byNewest),
    });
  }
  historyTasks.sort((a, b) => byNewest(a.list[0], b.list[0]));
  if (opts.query.trim() !== "") {
    const merged = [...ws, ...history];
    const list = merged.flatMap((g) => g.list).sort(byNewest);
    if (!list.length) return [];
    return [
      {
        key: "search",
        label: opts.historyLabel,
        title: "",
        dir: opts.workdir,
        list,
      },
    ];
  }
  return [
    { key: WORKSPACES_START, label: opts.workspacesLabel, title: "", dir: opts.workdir, list: [] },
    // 「当前任务」挂在「工作区」下、与「任务历史」同级：它是在跑的任务，不是
    // 某个目录的历史分类，因此放在 WORKSPACES_START 之后、HISTORY_START 之前。
    ...history.filter((g) => g.key === CURRENT_TASKS),
    // 「工作区」这一段只留标题行（见 Sidebar）：目录分类已经搬进「任务历史」，
    // 否则同一批会话在上下两处各挂一遍，数字一样、名字一样，看着像两批任务。
    { key: HISTORY_START, label: opts.historyLabel, title: "", dir: opts.workdir, list: [] },
    // 历史任务按工作区拆开，组头自带「+」，目录能点进去新建，与原来的目录分类同款。
    ...historyTasks,
    ...(temp ? [temp] : []),
    // 「置顶」是用户的显式选择，排在当前任务与历史任务之下。
    ...history.filter((g) => g.key === "pinned"),
    ...history.filter((g) => g.key !== CURRENT_TASKS && g.key !== "pinned" && g.key !== TEMP_SESSIONS),
  ];
}
