"use client";

import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  FolderPlus,
  Languages,
  LayoutGrid,
  Loader,
  MessageSquarePlus,
  Plus,
  Radar,
  RefreshCw,
  Search,
  Settings,
  Timer,
  Trash2,
  Bot,
  Volume2,
  X,
  XCircle,
} from "lucide-react";
import { cn, Spin } from "./ui";
import { APP_VERSION } from "@/lib/appVersion";
import { AnchoredPopover } from "./AnchoredPopover";
import { ConfirmPopover } from "./ConfirmPopover";
import { SessionRow } from "./sidebarSessionRow";
import { PANELS, type IconType } from "./sidebarEntries";
import { useGatewayUp } from "./freetokens";
import { api } from "@/lib/api";
import { ambientOpenTasks, canPickWorkspaceDir, isDesktopNative, onTasksRefresh, onWakeWatchdog, signalTaskDeleted, signalTasksRefresh } from "@/lib/desktop";
import { fmtWhen } from "@/lib/format";
import { AMBIENT_WAKE_GROUP, JOB_SCHEDULED_GROUP, ARCHIVED, CURRENT_TASKS, HISTORY_START, WORKSPACES_START, TEMP_SESSIONS, buildSidebarGroups } from "@/lib/sessionGroups";
import type { ShownGroup } from "@/lib/sessionGroups";
import { COLLAPSED_KEY, readJSON, useStore } from "@/store/useStore";
import type { Session } from "@/lib/types";
import { groupSessionIDs, groupTaskIDs } from "@/lib/workgroup";
import type { AmbientTask, WakeWatchdogReport } from "./AmbientTasks";
import type { Key } from "@/lib/i18n";
import type { Panel } from "@/store/useStore";

// 侧栏顶部那一组入口：新任务下面各占一行的按钮，顺序就是屏幕上的顺序。
const NAV_ROWS: { id: Panel; icon: IconType; label: Key }[] = [
  { id: "models", icon: Cpu, label: "nav.models" },
  { id: "jobs", icon: Timer, label: "nav.jobs" },
];

export function Sidebar() {
  const t = useStore((s) => s.t);
  const sessions = useStore((s) => s.sessions);
  const views = useStore((s) => s.views);
  const workdir = useStore((s) => s.workdir);
  // 系统临时目录里的会话不参与分类名推导，否则同项目其它几十条的组名会掉到「/」。
  const scratchWorkspace = useStore((s) => s.scratchWorkspace);
  const goldBadge = useStore((s) => s.goldBadge);
  const currentID = useStore((s) => s.currentID);
  const awaiting = useStore((s) => s.awaiting);
  const openSession = useStore((s) => s.openSession);
  const beginDraft = useStore((s) => s.beginDraft);
  const patchSession = useStore((s) => s.patchSession);
  const deleteSession = useStore((s) => s.deleteSession);
  const panel = useStore((s) => s.panel);
  const setPanel = useStore((s) => s.setPanel);
  // 弹窗宽度跟侧栏内宽（px-3 两侧各 12）走：它 portal 到 body 后拿不到父级宽度了。
  const sidebarWidth = useStore((s) => s.sidebarWidth);
  const welcomePersistent = useStore((s) => s.welcomePersistent);
  const workgroupEnabled = useStore((s) => s.workgroupEnabled);
  const sound = useStore((s) => s.sound);
  const setSound = useStore((s) => s.setSound);
  const lang = useStore((s) => s.lang);
  const setLang = useStore((s) => s.setLang);
  const deleteSessions = useStore((s) => s.deleteSessions);
  const forkSession = useStore((s) => s.forkSession);
  const setView = useStore((s) => s.setView);
  const refreshSessionsAll = useStore((s) => s.refreshSessionsAll);
  const refreshAwaiting = useStore((s) => s.refreshAwaiting);
  const toast = useStore((s) => s.toast);
  // 工作区清单与它的增删都在 store 里：目录存 localStorage，重启与换 serve 目录都不受影响。
  const workspaces = useStore((s) => s.workspaces);
  const addWorkspace = useStore((s) => s.addWorkspace);
  const removeWorkspace = useStore((s) => s.removeWorkspace);
  const pickWorkspaceDir = useStore((s) => s.pickWorkspaceDir);

  const [query, setQuery] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState("");
  const [confirming, setConfirming] = useState<string | null>(null);
  const [confirmingGroup, setConfirmingGroup] = useState<string | null>(null);
  // 删除确认浮层的锚点：Portal 到 body 后仍要贴在触发按钮旁，按钮元素存这里。
  const [groupAnchor, setGroupAnchor] = useState<HTMLElement | null>(null);
  const [showArchived, setShowArchived] = useState(false);
  // 搜索框平时收在工作区行右侧那颗放大镜里：常驻一条输入框会占掉一整个分类的高度，
  // 而搜索是偶尔才用的动作。点一下展开，点叉或 Esc 收回并清空。
  const [searchOpen, setSearchOpen] = useState(false);
  const searchRef = useRef<HTMLInputElement | null>(null);
  // 「工作区」是范围不是分类，它的开合不进 COLLAPSED_KEY：那份清单里存的是目录路径，
  // 混进去以后用户删了又加回同一个目录时，它会带着上一次的收起状态回来。
  const [wsFolded, setWsFolded] = useState(false);
  // 目录选择器在 Tauri 与 MyGo 两个桌面壳里都调得到（浏览器没有原生对话框），挂载后问一次。
  const [canPickFolder, setCanPickFolder] = useState(false);
  useEffect(() => setCanPickFolder(canPickWorkspaceDir()), []);
  // 「任务历史」也是范围，不是目录：「它的开合同样不进 COLLAPSED_KEY（那份存的是目录路径）。
  const [histFolded, setHistFolded] = useState(false);
  // 「更多」弹窗的开合。这是浮层，不进 localStorage：重载后收起，不然每次打开侧栏都摊着。
  const [moreOpen, setMoreOpen] = useState(false);
  // 锚点：弹窗 portal 到 body，收起判定和定位都在 AnchoredPopover 里，不再自己监听 mousedown。
  const moreRef = useRef<HTMLDivElement | null>(null);
  // 桌面壳判定放在 state 里：服务端预渲染时读不到 __TAURI__，两边首帧不一样会让
  // hydration 对不上。挂载后再定，弹窗里 desktop 专用的入口随之出现。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => {
    setDesktop(isDesktopNative());
  }, []);
  const gatewayUp = useGatewayUp(isDesktopNative());
  const [collapsed, setCollapsed] = useState<string[]>([]);
  // 侧栏的任务区展示全部已结束的后台任务：wake 任务与 watch-task 等后台技能交上来的
  // notice 都在里面。done=1 才是完整历史（brief=1 只是看这一轮），所以这里必须用
  // done=1，否则那 42 条成功记录只剩 4 条失败给用户看。
  const [ambientTasks, setAmbientTasks] = useState<AmbientTask[]>([]);
  const [confirmingTask, setConfirmingTask] = useState<string | null>(null);
  const [deletingTask, setDeletingTask] = useState<string | null>(null);
  const [taskAnchor, setTaskAnchor] = useState<HTMLElement | null>(null);
  const [confirmingAmbientGroup, setConfirmingAmbientGroup] = useState<string | null>(null);
  const [ambientGroupAnchor, setAmbientGroupAnchor] = useState<HTMLElement | null>(null);
  const [deletingAmbientGroup, setDeletingAmbientGroup] = useState<string | null>(null);

  const loadAmbientTasks = useCallback(async () => {
    try {
      // 不带 brief=1：那条路会清空每条的 Result，只剩摘要。这里的工作是列标题和
      // 分组，Result 用不上，但和任务中心保持同一份数据，避免出现「这边有那边没有」。
      const report = await api<WakeWatchdogReport>("/api/ambient/wakewatchdog?done=1");
      // 群任务是 wake 任务的一种，但它的历史属于中部工作群区，不该混进 A 区的
      // 「历史任务」。按本地记录的群任务 id 剔掉。
      const groupIDs = groupTaskIDs();
      setAmbientTasks(
        [...(report.completed || []), ...(report.failed || [])].filter((tk) => !groupIDs.has(tk.id)),
      );
    } catch {
      return;
    }
  }, []);

  useEffect(() => {
    void loadAmbientTasks();
    const offRefresh = onTasksRefresh(() => void loadAmbientTasks());
    const offWatchdog = onWakeWatchdog(() => void loadAmbientTasks());
    return () => {
      offRefresh?.();
      offWatchdog?.();
    };
  }, [loadAmbientTasks]);

  // 折叠是这台机器的浏览习惯，不进 store 的初值：静态产物在服务端预渲染时没有
  // localStorage，两边读出的第一帧不一样会让整棵树 hydration 对不上。
  useEffect(() => {
    setCollapsed(readJSON<string[]>(COLLAPSED_KEY, []));
  }, []);

  function toggleCollapse(key: string) {
    setCollapsed((prev) => {
      const next = prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key];
      localStorage.setItem(COLLAPSED_KEY, JSON.stringify(next));
      return next;
    });
  }

  // 「添加工作区」：弹原生的目录选择器，选中的目录登记成一个分类。要求目录已经存在
  // —— 新建会话时后端会 os.Stat 校验 location，选中一个不存在的路径只会得到一个报错。
  async function addWorkspaceDir() {
    let dir: string | null = null;
    try {
      dir = await pickWorkspaceDir();
    } catch (e: any) {
      toast(e?.message || t("common.error"), "error");
      return;
    }
    if (!dir) return;
    // 选中目录就立刻开一条钉在这个工作区的新会话：只登记分类、界面什么都不变，
    // 用户会以为点了个寂寞。draft.location 就是这条会话的工作目录。
    addWorkspace(dir);
    beginDraft(dir);
    // 新加的分类默认是展开的：刚加完就藏起来，用户会以为没生效。同一个目录上一次
    // 收起过也一样——这是「我刚把它加回来」，不是恢复旧浏览状态。
    setCollapsed((prev) => {
      const clean = prev.filter((k) => k !== dir);
      localStorage.setItem(COLLAPSED_KEY, JSON.stringify(clean));
      return clean;
    });
  }

  const searching = query.trim() !== "";
  const q = query.trim().toLowerCase();
  const visibleTasks = ambientTasks.filter((task) => {
    // 全部终态任务都进侧栏：wake 任务有 sessionID，watch-task 交上来的 notice 没有。
    // 不能因为「会话那一行已经在侧栏里」就把任务藏掉——那样 38 条 wake 成功记录
    // 又只剩 4 条 notice 失败，正是这次要修的问题。
    if (!q) return true;
    return [task.input, task.resultBrief, task.progress, task.sessionID, task.id].some((value) =>
      (value || "").toLowerCase().includes(q),
    );
  });
  const visibleDone = visibleTasks.filter((task) => task.status === "done");
  const visibleFailed = visibleTasks.filter((task) => task.status !== "done");

  const groups = useMemo(
    () =>
      buildSidebarGroups({
        sessions,
        views,
        workdir,
        query,
        pinnedLabel: t("session.pinned"),
        archivedLabel: t("session.archived"),
        ambientLabel: t("settings.wakeMode"),
        scheduledLabel: t("nav.jobs"),
        // 「当前任务」的组头名字由 i18n 给：漏传就用会话分组那份中文兜底，英文界面下
        // 这一个分类会单独变成中文。
        currentLabel: t("session.currentTasks"),
        workspaces,
        workspacesLabel: t("session.workspaces"),
        historyLabel: t("session.history"),
        historyTasksLabel: t("session.historyTasks"),
        tempLabel: t("session.tempSessions"),
        scratchWorkspace,
        // 群任务会话不在 A 区的任何分组里出现：它们属于中部的工作群区。
        excludeIDs: groupSessionIDs(),
      }),
    [sessions, query, views, workdir, t, workspaces, scratchWorkspace],
  );

  useEffect(() => {
    if (!currentID) return;
    const el = document.getElementById(`session-${currentID}`);
    if (el && !isInView(el)) el.scrollIntoView({ block: "nearest" });
  }, [currentID]);

  function startEdit(s: Session) {
    setEditing(s.id);
    setDraft(s.title || "");
  }
  function commitEdit(s: Session) {
    if (draft.trim() !== (s.title || "").trim()) void patchSession(s.id, { title: draft.trim() });
    setEditing(null);
  }

  async function refreshHistory() {
    setRefreshing(true);
    try {
      await Promise.all([refreshSessionsAll(), refreshAwaiting(), loadAmbientTasks()]);
    } finally {
      setRefreshing(false);
    }
  }

  // 搜索框一展开就聚焦：点放大镜本来就是为了打字，落进去再点一下是多余的一步。
  // 放进下一帧：这一帧里输入框刚刚挂上，React 还没提交布局，直接 focus 会落在不可见的节点上。
  useEffect(() => {
    if (!searchOpen) return;
    const id = requestAnimationFrame(() => searchRef.current?.focus());
    return () => cancelAnimationFrame(id);
  }, [searchOpen]);

  async function deleteTask(task: AmbientTask) {
    if (deletingTask) return;
    setConfirmingTask(null);
    setDeletingTask(task.id);
    try {
      await api(`/api/ambient/tasks/${encodeURIComponent(task.id)}`, { method: "DELETE" });
      setAmbientTasks((prev) => prev.filter((item) => item.id !== task.id));
      signalTaskDeleted(task.id);
      signalTasksRefresh();
      toast(t("tasks.deleted"), "success");
    } catch (e: any) {
      toast(e?.message || t("tasks.deleteFailed"), "error");
    } finally {
      setDeletingTask(null);
    }
  }

  // 整组删除走现有单条 DELETE：没有为侧栏单独开后端协议。全部成功后一次广播。
  async function deleteAmbientGroup(key: string, tasks: AmbientTask[]) {
    if (deletingTask || deletingAmbientGroup) return;
    setConfirmingAmbientGroup(null);
    setDeletingAmbientGroup(key);
    try {
      await Promise.all(tasks.map((task) => api(`/api/ambient/tasks/${encodeURIComponent(task.id)}`, { method: "DELETE" })));
      const ids = new Set(tasks.map((task) => task.id));
      setAmbientTasks((prev) => prev.filter((item) => !ids.has(item.id)));
      tasks.forEach((task) => signalTaskDeleted(task.id));
      signalTasksRefresh();
      toast(t("tasks.deleted"), "success");
    } catch (e: any) {
      toast(e?.message || t("tasks.deleteFailed"), "error");
    } finally {
      setDeletingAmbientGroup(null);
    }
  }

  // 搜索时折叠一律让路：搜出来的东西被藏住是纯粹的难受。
  // 归档走抽屉开关而不是持久化的折叠习惯：重载后回到收起，不然每次打开侧栏都摊开一长串旧会话。
  function isFolded(key: string): boolean {
    if (searching) return false;
    return key === ARCHIVED ? !showArchived : collapsed.includes(key);
  }

  function toggleGroup(key: string) {
    if (key === ARCHIVED) setShowArchived((v) => !v);
    else toggleCollapse(key);
  }

  // 「历史任务」范围标题：它之下是当前任务、置顶、唤醒与归档，刷新按钮跟着它走
  // ——它刷新的是这批历史会话。与「工作区」同级：加粗、正常大小写、可折叠。
  const historyHead = (
    <div className="group/hist mb-1 flex items-center justify-between rounded-md px-2 py-1 text-[11.5px] font-semibold tracking-wide text-muted">
      <button
        type="button"
        onClick={() => setHistFolded((v) => !v)}
        aria-expanded={!histFolded}
        title={t("session.history")}
        className="flex min-w-0 items-center gap-1 rounded transition-colors hover:text-accent"
      >
        {histFolded ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
        <span className="min-w-0 truncate">{t("session.history")}</span>
      </button>
      <button
        type="button"
        onClick={() => void refreshHistory()}
        disabled={refreshing}
        aria-busy={refreshing}
        aria-label={t("session.refresh")}
        title={t("session.refresh")}
        className="flex h-4 w-4 shrink-0 items-center justify-center rounded text-faint opacity-0 transition-all hover:bg-raised hover:text-accent focus-visible:opacity-100 group-hover/hist:opacity-100 disabled:cursor-wait disabled:opacity-50"
      >
        <RefreshCw size={10} className={cn(refreshing && "anim-spin")} />
      </button>
    </div>
  );

  // 单个分类（含「当前任务」）的完整渲染。抽成函数是因为它现在要在两个地方画：
  // 「当前任务」挂在滚动区外的固定块里，其余分类留在滚动容器内。两边必须是同一份
  // 结构——头部、折叠、删除确认、会话行——否则固定出来的那一组会先和别处长得不一样。
  const renderGroup = (g: ShownGroup) => {
    const folded = isFolded(g.key);
    const isCurrent = g.key === CURRENT_TASKS;
    return (
      <Fragment key={g.key}>
        <div data-group={g.key} className="group relative mb-2">
          <div
            onClick={() => toggleGroup(g.key)}
            title={g.title || undefined}
            className={cn(
              "flex cursor-pointer items-center gap-1 rounded-md px-2 py-1 transition-colors hover:bg-raised/60 hover:text-fg",
              isCurrent
                ? "text-[11.5px] font-semibold tracking-wide text-muted"
                : "bg-group-bg text-[10px] font-semibold uppercase tracking-wider text-group",
            )}
          >
            {folded ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
            {/* 名称 · 数量：数字跟着名字走，不顶到行尾。顶到行尾时它和右侧按钮
                （+ / 删除 / 移除）挤在同一头，扫一眼分不清哪个数字属于哪个分类。
                数字不上那层 font-semibold：这是分类名与「当前任务」范围标题共用的头部，
                跟着加粗会比正文还重，像被强调过。字号钉死 10px 而不是继承行字号：
                「当前任务」的标题是 11.5px，数字跟着它会比目录分类的数字大一号。 */}
            <span className="min-w-0 truncate">{g.label}</span>
            <span className="shrink-0 text-fg/70">·</span>
            <span className="shrink-0 font-sans text-[10px] font-normal text-fg/70">{g.list.length}</span>
            <span className="ml-auto flex shrink-0 items-center gap-1.5">
              {/* 分类头部的 + 按钮：在这组自己的工作目录下新建任务，而不是当前
                  serve 的那个。stopPropagation 防止触发分类的折叠点击。 */}
              {g.key !== AMBIENT_WAKE_GROUP && g.key !== JOB_SCHEDULED_GROUP && g.key !== TEMP_SESSIONS ? (
                <button
                  onClick={(e) => {
                    e.stopPropagation();
                    beginDraft(g.dir || undefined);
                  }}
                  title={t("session.new")}
                  className="rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-raised hover:text-accent group-hover:opacity-100"
                >
                  <Plus size={12} />
                </button>
              ) : null}
              {/* 分类的删除：清掉这一组全部任务，先问一句再动手。 */}
              <button
                onClick={(e) => {
                  e.stopPropagation();
                  setGroupAnchor(e.currentTarget);
                  setConfirmingGroup(confirmingGroup === g.key ? null : g.key);
                }}
                title={t("session.deleteGroup")}
                className={cn(
                  "rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err group-hover:opacity-100",
                  confirmingGroup === g.key && "opacity-100",
                )}
              >
                <Trash2 size={12} />
              </button>
              {/* 自己加的目录多一个「移除分类」：只从清单里拿掉，目录和里面的
                  会话都不动，所以不需要确认框。 */}
              {workspaces.includes(g.key) ? (
                <button
                  onClick={(e) => {
                    e.stopPropagation();
                    removeWorkspace(g.key);
                  }}
                  title={t("session.removeWorkspace")}
                  className="rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-raised hover:text-fg group-hover:opacity-100"
                >
                  <X size={12} />
                </button>
              ) : null}
            </span>
          </div>
          {confirmingGroup === g.key ? (
            <ConfirmPopover
              anchorEl={groupAnchor}
              message={
                <p className="mb-2 text-[11.5px] leading-snug text-muted">
                  {t("session.confirmDeleteGroup", { label: g.label, n: g.list.length })}
                </p>
              }
              onCancel={() => setConfirmingGroup(null)}
              onConfirm={() => {
                setConfirmingGroup(null);
                void deleteSessions(g.list.map((s) => s.id));
              }}
              cancelLabel={t("common.cancel")}
              deleteLabel={t("common.delete")}
              width={224}
            />
          ) : null}
          {folded ? null : (
            <div className="space-y-0.5">
              {g.list.map((s) => (
                <SessionRow
                  key={s.id}
                  s={s}
                  active={s.id === currentID}
                  wait={awaiting[s.id]}
                  view={views[s.id]}
                  draft={editing === s.id ? draft : null}
                  editing={editing === s.id}
                  confirming={confirming === s.id}
                  onOpen={(id) => void openSession(id)}
                  onStartEdit={() => startEdit(s)}
                  onCommitEdit={(id, title) => {
                    if (title.trim() !== (s.title || "").trim()) void patchSession(id, { title: title.trim() });
                    setEditing(null);
                  }}
                  onCancelEdit={() => setEditing(null)}
                  onToggleConfirm={setConfirming}
                  onDelete={(id) => {
                    setConfirming(null);
                    void deleteSession(id);
                  }}
                  onSetView={(id, patch) => void setView(id, patch)}
                  onFork={(id) => void forkSession(id)}
                />
              ))}
            </div>
          )}
        </div>
      </Fragment>
    );
  };

  return (
    <aside className="flex h-full w-full shrink-0 flex-col bg-surface/40">
      {/* 品牌行：图标 + 名字 + 金标徽章（自定义内容来自设置页；空时给一句引导，点了去设置）。 */}
      <div className="flex items-center gap-2 px-3 pb-2 pt-3">
        <span className="min-w-0 truncate text-[17px] font-semibold tracking-tight text-fg"><span className="brand-aide">Copher Aide</span><span className="brand-pure">Copher <span className="pure-gold">Pure</span></span><span className="brand-ft">Copher <span className="ft-gold">Freetokens</span></span></span>
        {goldBadge ? (
          // 徽章高度由上下内距给出来，不再只靠 leading-none 贴着字：那样盒子只有
          // 10px 高、金底在字的上下两沿就没了，看上去是一条扁黄条而不是一枚徽章。
          // -translate-y-[2px]：金色块的盒子明明与文字居中（items-center），但 1px 的下投影
          // 与上缘高光让视觉重心偏下，单看就像坠在基线下面；上移 2px 才与「Copher Aide」
          // 的帽高中心对得上。未填徽章的虚线提示用同一偏移，两态切换时不会跳一下。
          // 字色用固定的深棕而非 text-white：白字压在渐变最亮的 #ffd86b 上对比度只有
          // 1.37:1（WCAG 正文要 4.5:1），浅色主题下几乎看不见。深棕在这条渐变的三档
          // 分别是 10.1 / 7.4 / 4.9，最暗的那一档也过线；徽章底色是固定的，所以字色
          // 也固定，不随主题走。
          <span
            className="inline-flex shrink-0 -translate-y-[2px] items-center rounded-[4px] px-1.5 py-[3px] font-mono text-[10px] font-semibold leading-none text-[#3d2900]"
            style={{ background: "linear-gradient(135deg, #ffd86b 0%, #f0b429 55%, #c98f12 100%)", boxShadow: "inset 0 1px 0 rgba(255,255,255,0.55), 0 1px 2px rgba(120,80,0,0.35)" }}
          >
            {goldBadge}
          </span>
        ) : (
          // 没填徽章时不渲染金标，改显示版本号：这行本来就该告诉人当前是哪一版，
          // 清空徽章后至少还能看到版本。保留与金标同位的描边字牌，点击去设置里填徽章。
          <button
            type="button"
            onClick={() => setPanel(panel === "settings" ? (welcomePersistent ? "welcome" : null) : "settings")}
            title={t("settings.goldBadgeHint")}
            className="shrink-0 -translate-y-[2px] rounded-[4px] border border-dashed border-line px-1.5 py-[3px] font-mono text-[10px] leading-none text-faint transition-colors hover:border-line-strong hover:text-fg"
          >
            {APP_VERSION ? `v${APP_VERSION}` : t("sidebar.goldBadgeUnset")}
          </button>
        )}
      </div>

      <div className="space-y-2 px-3 pb-2 pt-1">
        {/* 新对话：主按钮沿用默认工作路径（草稿落系统临时目录）。 */}
        <button
          onClick={() => beginDraft()}
          aria-label={t("session.newChat")}
          title={t("session.newChat")}
          className="flex h-8 w-full items-center justify-center gap-1.5 rounded-lg border border-line bg-raised text-[12.5px] font-semibold text-fg transition-all hover:border-line-strong hover:bg-sunken active:scale-[0.99]"
        >
          <MessageSquarePlus size={14} className="shrink-0 text-fg" />
          {t("session.newChat")}
        </button>

        {/* 模型与定时任务原本在顶栏最右边，和设置挤在一排；它们其实是任务栏这边的入口，
            所以放到了「新对话」下面，紧跟其后是「更多」。整组只画这一处。 */}
        <div className="space-y-0.5">
          {/* 新任务：单独选工作区——点它弹原生目录框，选中即以该目录开新任务，不改
              serve 的 cwd。放在「模型」上方。 */}
          <button
            onClick={() => void addWorkspaceDir()}
            aria-label={t("session.newInWorkspace")}
            title={t("session.newInWorkspace")}
            className="flex h-7 w-full items-center gap-2 rounded-md px-2 text-[13.5px] text-muted transition-colors hover:bg-raised/60 hover:text-fg"
          >
            <FolderPlus size={15} className="shrink-0" />
            <span className="truncate">{t("session.new")}</span>
          </button>
          {NAV_ROWS.map(({ id, icon: Icon, label }) => (
            <button
              key={id}
              onClick={() => setPanel(panel === id ? (welcomePersistent ? "welcome" : null) : id)}
              title={t(label)}
              aria-label={t(label)}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-md px-2 text-[13.5px] transition-colors",
                panel === id ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
              )}
            >
              <Icon size={14} className="shrink-0" />
              <span className="truncate">{t(label)}</span>
            </button>
          ))}
          {/* 哨兵Bot 也是 C 区的一列（panel === "sentry"），与「模型」「定时任务」同一个
              开法：点了在右边展开，再点一次收起。 */}
          <button
            onClick={() => setPanel(panel === "sentry" ? (welcomePersistent ? "welcome" : null) : "sentry")}
            title={t("nav.sentry")}
            aria-label={t("nav.sentry")}
            className={cn(
              "flex h-7 w-full items-center gap-2 rounded-md px-2 text-[13.5px] transition-colors",
              panel === "sentry" ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
            )}
          >
            <Radar size={14} className="shrink-0" />
            <span className="truncate">{t("nav.sentry")}</span>
          </button>
          {/* 工作群：C 区的一列（panel === "workgroup"），在哨兵Bot 下方。多 Bot 协作编排：
              把不同 Agent 编进一个群，为群任务分配思考 / 执行 / 测试验收角色。 */}
          {workgroupEnabled ? (
            <button
              onClick={() => setPanel(panel === "workgroup" ? (welcomePersistent ? "welcome" : null) : "workgroup")}
              title={t("nav.workgroup")}
              aria-label={t("nav.workgroup")}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-md px-2 text-[13.5px] transition-colors",
                panel === "workgroup" ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
              )}
            >
              <Bot size={14} className="shrink-0" />
              <span className="truncate">{t("nav.workgroup")}</span>
            </button>
          ) : null}
          <div ref={moreRef} className={cn("relative", moreOpen && "z-50")}>
            <button
              onClick={(e) => {
                e.stopPropagation();
                setMoreOpen((v) => !v);
              }}
              aria-expanded={moreOpen}
              title={t("nav.more")}
              aria-label={t("nav.more")}
              className={cn(
                "flex h-7 w-full items-center gap-2 rounded-md px-2 text-[13.5px] font-semibold transition-colors",
                moreOpen ? "bg-raised/60 text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
              )}
            >
              {/* 四个方块：这一格底下装的是一整片功能，不是「还有几项」。 */}
              <LayoutGrid size={14} className="shrink-0" />
              <span className="truncate">{t("nav.more")}</span>
            </button>
            {moreOpen ? (
              // 弹窗挂到 body 上：A 区（page.tsx:373）是 overflow-hidden，按钮又在侧栏顶部，
              // 用原来的 absolute 时窗口一矮，弹窗底部就被裁在侧栏里。portal + fixed 之后
              // 它浮在整个应用页面之上；下方放不下会翻到按钮上方，再放不下就在视口内滚。
              <AnchoredPopover
                anchorRef={moreRef}
                width={sidebarWidth - 24}
                onClose={() => setMoreOpen(false)}
                className="grid max-h-[calc(100vh-16px)] grid-cols-3 gap-1 overflow-y-auto">
                  {/* 面板入口清单见 ./sidebarEntries 的 PANELS：这里就是唯一一处，
                      C 区顶栏不再重复摆一排。desktop 专用的（终端、流水线）在浏览器里不给。 */}
                  {PANELS.filter((p) => !p.desktop || desktop).map(({ id, icon: Icon, label }) => (
                    <button
                      key={id}
                      onClick={() => {
                        setMoreOpen(false);
                        setPanel(panel === id ? (welcomePersistent ? "welcome" : null) : id);
                      }}
                      title={t(label)}
                      className={cn(
                        "flex flex-col items-center gap-1 rounded-md px-1 py-2 text-[11px] transition-colors",
                        panel === id ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
                      )}
                    >
                      <Icon size={15} className="shrink-0" />
                      <span className="w-full truncate text-center">{t(label)}</span>
                    </button>
                  ))}
                  {/* 原来 C 区顶栏最右边那几颗也一起搬了下来：提示音、中英切换、M 网关、设置。 */}
                  <div className="col-span-3 my-0.5 h-px bg-line" />
                  <button
                    onClick={() => setSound(!sound)}
                    title={t("settings.sound")}
                    className={cn(
                      "flex flex-col items-center gap-1 rounded-md px-1 py-2 text-[11px] transition-colors",
                      !sound && "text-faint",
                      sound ? "text-muted hover:bg-raised/60 hover:text-fg" : "hover:bg-raised/60 hover:text-fg",
                    )}
                  >
                    <Volume2 size={15} className={cn("shrink-0", !sound && "opacity-45")} />
                    <span className="w-full truncate text-center">{t("settings.sound")}</span>
                  </button>
                  <button
                    onClick={() => setLang(lang === "zh" ? "en" : "zh")}
                    title={t("settings.language")}
                    className="flex flex-col items-center gap-1 rounded-md px-1 py-2 text-[11px] text-muted transition-colors hover:bg-raised/60 hover:text-fg"
                  >
                    <Languages size={15} className="shrink-0" />
                    <span className="w-full truncate text-center">{lang === "zh" ? "中文" : "EN"}</span>
                  </button>
                  <button
                    data-mygo-hide-gateway
                    onClick={() => {
                      setMoreOpen(false);
                      setPanel(panel === "freetokens" ? (welcomePersistent ? "welcome" : null) : "freetokens");
                    }}
                    title={t("nav.freetokens")}
                    className={cn(
                      "flex flex-col items-center gap-1 rounded-md px-1 py-2 text-[11px] transition-colors",
                      panel === "freetokens" ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
                    )}
                  >
                    {/* 呼吸圆点贴在 M 左侧：它表示网关进程活着，是 M 的状态灯。 */}
                    <span className="flex shrink-0 items-center gap-1">
                      {gatewayUp ? (
                        <span
                          aria-hidden
                          className="h-[5px] w-[5px] shrink-0 rounded-full bg-[var(--c-ok)]"
                          style={{ animation: "breathe 1s ease-in-out infinite" }}
                        />
                      ) : null}
                      <span className="text-[13px] font-semibold leading-[15px]">M</span>
                    </span>
                    <span className="w-full truncate text-center">{t("nav.gateway")}</span>
                  </button>
                  <button
                    onClick={() => {
                      setMoreOpen(false);
                      setPanel(panel === "settings" ? (welcomePersistent ? "welcome" : null) : "settings");
                    }}
                    title={t("settings.title")}
                    className={cn(
                      "flex flex-col items-center gap-1 rounded-md px-1 py-2 text-[11px] transition-colors",
                      panel === "settings" ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
                    )}
                  >
                    <Settings size={15} className="shrink-0" />
                    <span className="w-full truncate text-center">{t("settings.title")}</span>
                  </button>
              </AnchoredPopover>
            ) : null}
          </div>
        </div>
      </div>

      {/* 「工作区」标题行与搜索框固定在列表上方，不跟着滚动：这两样是这一整片
          列表的开关与筛子，滚到一半还想点它却已经滚出去了，只能先把列表拉回顶。
          只有分类与会话本身放进下面那个滚动区。横向内边距跟着一起上移，两边对齐。
          「当前任务」也挂在这一层（见下面那块）：它是在跑的任务，翻历史列表时
          仍然要能看见进度；跟着列表一起滚走，就变成滑到哪算哪。 */}
      <div className="shrink-0 pb-1 pl-2 pr-3">
        {/* 「工作区」是范围标题，不是某个目录的分类名：正常大小写、加粗，与「当前任务」
            同级。点它收起/展开范围下那一整段（当前任务、置顶、各目录分类）。 */}
        {/* 「工作区」比「当前任务」「任务历史」两个范围标题大一号（13px 对 11.5px）：
            它管的是整段（目录分类 + 历史），层级在上面，三者同一号字就分不出主次。 */}
        <div className="group/ws mb-1 flex items-center justify-between rounded-md px-2 py-1 text-[13px] font-semibold tracking-wide text-muted">
          <button
            type="button"
            onClick={() => setWsFolded((v) => !v)}
            aria-expanded={!wsFolded}
            title={t("session.workspaces")}
            className="flex min-w-0 items-center gap-1 rounded transition-colors hover:text-accent"
          >
            {wsFolded ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
            <span className="min-w-0 truncate">{t("session.workspaces")}</span>
          </button>
          {/* 这三颗平时隐形，鼠标进到这一行才现形：它们不是常用入口，常驻只会抢走标题的注意力。
              搜索排在「添加工作区」前面：它管的是这一整片列表，不是某一个目录。 */}
          <span className="flex items-center gap-1 opacity-0 transition-opacity focus-within:opacity-100 group-hover/ws:opacity-100">
            <button
              type="button"
              onClick={() => {
                setSearchOpen((v) => {
                  // 收起时一并清空：留着一句看不见的过滤条件，会让人以为任务丢了。
                  if (v) setQuery("");
                  return !v;
                });
              }}
              aria-expanded={searchOpen}
              aria-label={t("session.search")}
              title={t("session.search")}
              className={cn(
                "flex h-4 w-4 shrink-0 items-center justify-center rounded text-faint transition-colors hover:bg-raised hover:text-accent",
                searchOpen && "text-accent",
              )}
            >
              <Search size={11} />
            </button>
            {/* 浏览器里没有原生目录选择器，按钮就不渲染 —— 点了弹不出东西的按钮不如不给。 */}
            {canPickFolder ? (
              <button
                type="button"
                onClick={() => void addWorkspaceDir()}
                aria-label={t("session.addWorkspace")}
                title={t("session.addWorkspace")}
                className="flex h-4 w-4 shrink-0 items-center justify-center rounded text-faint transition-colors hover:bg-raised hover:text-accent"
              >
                <Plus size={12} />
              </button>
            ) : null}
            <button
              type="button"
              onClick={() => void refreshHistory()}
              disabled={refreshing}
              aria-busy={refreshing}
              aria-label={t("session.refresh")}
              title={t("session.refresh")}
              className="flex h-4 w-4 shrink-0 items-center justify-center rounded text-faint transition-colors hover:bg-raised hover:text-accent disabled:cursor-wait disabled:opacity-50"
            >
              <RefreshCw size={10} className={cn(refreshing && "anim-spin")} />
            </button>
          </span>
        </div>
        {/* 搜索框：点放大镜才展开，占在工作区标题行下面、分类之上。 */}
        {searchOpen ? (
          <div className="relative mb-1.5 px-1">
            <Search size={12} className="pointer-events-none absolute left-3.5 top-1/2 -translate-y-1/2 text-faint" />
            <input
              ref={searchRef}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  setSearchOpen(false);
                  setQuery("");
                }
              }}
              placeholder={t("session.search")}
              className="h-7 w-full rounded-lg border border-line bg-canvas pl-7 pr-7 text-[12px] outline-none transition-colors placeholder:text-faint focus:border-accent"
            />
            <button
              type="button"
              onClick={() => {
                setSearchOpen(false);
                setQuery("");
              }}
              aria-label={t("common.cancel")}
              title={t("common.cancel")}
              className="absolute right-2.5 top-1/2 flex h-5 w-5 -translate-y-1/2 items-center justify-center rounded text-faint transition-colors hover:bg-raised hover:text-fg"
            >
              <X size={12} />
            </button>
          </div>
        ) : null}
      </div>

      {/* 「当前任务」固定在滚动区之上：它是正在跑的那批任务，翻历史列表时仍要能看见
          进度，跟着列表滚走就变成滑到哪算哪。max-h 与下方留白让它即使任务很多也只占
          一截，超出的部分自己滚，不把下面整片列表挤没；列表本身仍由下面那个容器滚。
          搜索时不出：那时用户要的是筛出来的结果，钉住一组不受筛选影响的内容会打架。 */}
      {wsFolded && !searching ? null : (() => {
        const current = groups.find((g) => g.key === CURRENT_TASKS);
        if (!current || searching) return null;
        return (
          <div className="shrink-0 max-h-[45%] overflow-y-auto pb-1 pl-2 pr-3">{renderGroup(current)}</div>
        );
      })()}

      {/* 会话列表：滚动条静置收起，鼠标进到这列才现形（样式在 globals.css，全局） */}
      {/* 「工作区」是整片列表的总开关：收起时连「任务历史」的范围标题一起藏。 */}
      {wsFolded && !searching ? null : (
      <div className="min-h-0 flex-1 overflow-y-auto pb-3 pl-2 pr-3">
        {groups.length === 0 ? (
          <div className="px-2 py-8 text-center text-[12px] text-faint">{t("session.empty")}</div>
        ) : null}
        {/* 「任务历史」那一段的起点：折叠它时按这个位置切，而不是按 key 排除——
            「当前任务」如今挂在「工作区」段里，按 key 判断会连它一起藏掉。 */}
        {(() => {
          const historyIndex = groups.findIndex((g) => g.key === HISTORY_START);
          return groups.map((g, i) => {
          // 零宽区间标记：它的标题行与按钮由上面专门的那一段画，不进普通分类的循环。
          if (g.key === WORKSPACES_START) return null;
          // 「当前任务」已经上移到滚动区外那个固定块里，这里不再重复画一遍。
          if (g.key === CURRENT_TASKS) return null;
          // 「工作区」是整片列表的总开关：收起时连「任务历史」和它下面那一整段一起藏起。
          if (wsFolded && !searching) return null;
          // 收起「任务历史」时只藏它那一段（HISTORY_START 之后的组），工作区段里的
          // 「当前任务」不受影响。搜索时折叠一律让路：搜出来的结果被藏住是纯粹的难受。
          if (histFolded && !searching && historyIndex >= 0 && i > historyIndex) return null;
          // 「任务历史」范围标题：它之下是置顶、唤醒与归档，刷新按钮跟着它走
          // ——它刷新的是这批历史会话。「当前任务」已经提到滚动区外的固定块里。
          if (g.key === HISTORY_START) {
            return (
              <Fragment key={g.key}>
                {historyHead}
              </Fragment>
            );
          }
          return renderGroup(g);
          });
        })()}

        {/* 后台任务：完成与失败两组与历史任务分类同一套头部——可折叠，可整组删除。
            watch-task 等 notice 没有 sessionID，仍留在「失败」组里，不按会话过滤。
            它们归「任务历史」范围，画在所有历史分组之后（最下面）；收起「任务历史」时
            一并收纳——它们不在 groups.map 的 i > historyIndex 过滤路径上，得自己看 histFolded。 */}
        {histFolded && !searching ? null : [
          { key: "completed", label: t("tasks.groupCompleted"), icon: CheckCircle2, tasks: visibleDone, done: true },
          { key: "failed", label: t("tasks.failedTasks"), icon: XCircle, tasks: visibleFailed, done: false },
        ].map((group) =>
          group.tasks.length ? (
            <div key={group.key} className="group relative mb-2" data-group={`ambient:${group.key}`}>
              <div
                onClick={() => toggleCollapse(`ambient:${group.key}`)}
                title={group.label}
                className="flex cursor-pointer items-center gap-1 rounded-md bg-group-bg px-2 py-1 text-[10px] font-semibold uppercase tracking-wider text-group transition-colors hover:bg-raised/60 hover:text-fg"
              >
                {isFolded(`ambient:${group.key}`) ? <ChevronRight size={12} className="shrink-0" /> : <ChevronDown size={12} className="shrink-0" />}
                <group.icon size={12} className={cn("shrink-0", group.done ? "text-ok" : "text-err")} />
                <span className="min-w-0 truncate">{group.label}</span>
                <span className="ml-auto font-sans text-[10px] font-normal text-fg/70">{group.tasks.length}</span>
                {/* 这组是后台任务分类，没有工作目录可建新任务，所以不画「+」；
                    只有和历史分类一致的整组删除。 */}
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    setAmbientGroupAnchor(e.currentTarget);
                    setConfirmingAmbientGroup(confirmingAmbientGroup === group.key ? null : group.key);
                  }}
                  title={t("session.deleteGroup")}
                  aria-label={t("session.deleteGroup")}
                  disabled={deletingAmbientGroup !== null}
                  className={cn(
                    "rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err group-hover:opacity-100 disabled:cursor-not-allowed",
                    confirmingAmbientGroup === group.key && "opacity-100",
                  )}
                >
                  {deletingAmbientGroup === group.key ? <Loader size={11} className="animate-spin" /> : <Trash2 size={12} />}
                </button>
              </div>
              {confirmingAmbientGroup === group.key ? (
                <ConfirmPopover
                  anchorEl={ambientGroupAnchor}
                  message={
                    <p className="mb-2 text-[11.5px] leading-snug text-muted">
                      {t("session.confirmDeleteGroup", { label: group.label, n: group.tasks.length })}
                    </p>
                  }
                  onCancel={() => setConfirmingAmbientGroup(null)}
                  onConfirm={() => void deleteAmbientGroup(group.key, [...group.tasks])}
                  cancelLabel={t("common.cancel")}
                  deleteLabel={t("common.delete")}
                  width={224}
                />
              ) : null}
              {isFolded(`ambient:${group.key}`) ? null : (
              <div className="space-y-0.5">
                {group.tasks.map((task) => (
                  <div
                    key={task.id}
                    className="group/failed relative rounded-lg transition-colors hover:bg-raised/60"
                  >
                    <button
                      type="button"
                      onClick={() => void ambientOpenTasks()}
                      title={t("tasks.title")}
                      className="w-full cursor-pointer rounded-lg px-2.5 py-2 pr-8 text-left"
                    >
                      <div className="flex items-center gap-1.5">
                        {group.done ? (
                          <CheckCircle2 size={13} className="shrink-0 text-ok" />
                        ) : (
                          <XCircle size={13} className="shrink-0 text-err" />
                        )}
                        <span className="min-w-0 flex-1 truncate text-[12.5px] text-muted">
                          {task.input || task.resultBrief || task.progress || task.sessionID || task.id}
                        </span>
                        <span className="shrink-0 text-[10px] text-faint">{fmtWhen(task.updatedAt)}</span>
                      </div>
                      <div className="mt-0.5 truncate pl-3 text-[10.5px] text-faint">
                        {task.resultBrief || task.progress || (group.done ? t("tasks.statusDone") : t("tasks.statusFailed"))}
                      </div>
                    </button>
                    <button
                      type="button"
                      onClick={(e) => {
                        setTaskAnchor(e.currentTarget);
                        setConfirmingTask(confirmingTask === task.id ? null : task.id);
                      }}
                      title={t("tasks.delete")}
                      aria-label={t("tasks.delete")}
                      disabled={deletingTask !== null}
                      className={cn(
                        "absolute right-1 top-1/2 -translate-y-1/2 rounded p-1 text-faint opacity-0 transition-opacity hover:bg-err-soft hover:text-err focus:opacity-100 group-hover/failed:opacity-100 disabled:cursor-not-allowed",
                        (confirmingTask === task.id || deletingTask === task.id) && "opacity-100",
                      )}
                    >
                      {deletingTask === task.id ? <Loader size={11} className="animate-spin" /> : <Trash2 size={11} />}
                    </button>
                    {confirmingTask === task.id ? (
                      <ConfirmPopover
                        anchorEl={taskAnchor}
                        message={<p className="text-[11.5px] leading-snug text-muted">{t("tasks.confirmDelete")}</p>}
                        onCancel={() => setConfirmingTask(null)}
                        onConfirm={() => void deleteTask(task)}
                        cancelLabel={t("common.cancel")}
                        deleteLabel={t("common.delete")}
                        width={192}
                      />
                    ) : null}
                  </div>
                ))}
              </div>
              )}
            </div>
          ) : null,
        )}
      </div>
      )}

    </aside>
  );
}

function isInView(el: Element): boolean {
  const parent = el.closest(".overflow-y-auto");
  if (!parent) return true;
  const r = el.getBoundingClientRect();
  const p = parent.getBoundingClientRect();
  return r.top >= p.top && r.bottom <= p.bottom;
}

export function SidebarSkeleton() {
  return (
    <div className="space-y-2 p-3">
      {[0, 1, 2].map((i) => (
        <div key={i} className="h-9 animate-pulse rounded-lg bg-raised/60" />
      ))}
      <Spin className="mx-auto text-faint"><Loader size={14} /></Spin>
    </div>
  );
}
