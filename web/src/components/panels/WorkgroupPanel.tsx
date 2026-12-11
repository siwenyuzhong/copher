"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Brain,
  CheckCircle2,
  FolderOpen,
  Loader,
  Plus,
  Sparkles,
  Trash2,
  Settings,
  Bot,
  Wrench,
  X,
} from "lucide-react";
import { BotBrandIcon } from "./BotBrandIcon";
import { AnchoredPopover } from "../AnchoredPopover";
import { btnOutline, btnPrimary, cn, EmptyState, Spin } from "../ui";
import { useStore } from "@/store/useStore";
import { api } from "@/lib/api";
import { fmtWhen } from "@/lib/format";
import { isDesktopNative } from "@/lib/desktop";
import type { Key } from "@/lib/i18n";
import {
  agentFor,
  BOT_CAPABILITIES,
  buildDelegatePrompt,
  capabilityForBot,
  deleteGroupTask,
  fetchAgentCapabilities,
  fetchGroupTaskStatuses,
  saveGroupDialog,
  submitGroupTask,
  type AgentCapability,
  type GroupTaskStatus,
  type Role,
} from "@/lib/workgroup";

// CapabilityBadges 画出一个 Bot 绑定 agent 的真实能力：能不能写文件、能不能跑命令、
// 是不是跑在外部 runtime 里。值来自后端 /api/agents，读不到就什么都不画——一个空着
// 的位置比一个猜错的徽标诚实。
function CapabilityBadges({ botId, table }: { botId: string; table: Record<string, AgentCapability> | null }) {
  const t = useStore((s) => s.t);
  const cap = capabilityForBot(botId, table);
  if (!cap) return null;
  return (
    <span className="flex shrink-0 items-center gap-1">
      {cap.canEdit ? (
        <span title={t("workgroup.cap.editHint")} className="rounded border border-line px-1 text-[9px] leading-4 text-muted">
          {t("workgroup.cap.edit")}
        </span>
      ) : null}
      {cap.canShell ? (
        <span title={t("workgroup.cap.shellHint")} className="rounded border border-line px-1 text-[9px] leading-4 text-muted">
          {t("workgroup.cap.shell")}
        </span>
      ) : (
        <span title={t("workgroup.cap.readOnlyHint")} className="rounded border border-line px-1 text-[9px] leading-4 text-faint">
          {t("workgroup.cap.readOnly")}
        </span>
      )}
      {cap.runtime ? (
        <span title={t("workgroup.cap.runtimeHint", { runtime: cap.runtime })} className="rounded border border-accent/30 bg-accent-soft px-1 text-[9px] leading-4 text-accent">
          {cap.runtime}
        </span>
      ) : null}
    </span>
  );
}

// 工作群页：C 区的一列（panel === "workgroup"），从 A 区「哨兵Bot」下方点开。
//
// 它回答的是「多个 Bot 怎么分工干一件事」：上面是群成员与各自的角色，往下是可添加的
// 内置 Bot 清单，底部是群任务——为每一项任务把成员分配到思考 / 执行 / 测试验收三条
// 线上，充分发挥每个模型的长处。角色分配是本地态，持久化在 localStorage，先做桌面版
// 样式与交互；群任务已接后端 ambient 执行（见 @/lib/workgroup）。

interface BuiltinBot {
  id: string;
  name: string;
  tone: "accent" | "ok" | "warn" | "muted";
}

// 内置 Bot 清单：图标走 BotBrandIcon（各自真实的品牌图形，按 id 取）。
// 后期加新 Bot 只需在这里加一行 + 在 BotBrandIcon 里加一条 path。
const BUILTIN_BOTS: BuiltinBot[] = [
  { id: "opencode", name: "OpenCode", tone: "accent" },
  { id: "codex", name: "Codex", tone: "ok" },
  { id: "antigravity", name: "Antigravity", tone: "warn" },
  { id: "qoder", name: "Qoder", tone: "accent" },
  { id: "workbuddy", name: "WorkBuddy", tone: "ok" },
  { id: "claude-code", name: "Claude Code", tone: "muted" },
];

const ROLE_META: Record<Role, { icon: React.ComponentType<{ size?: number; className?: string }>; tone: "accent" | "ok" | "warn"; key: Key; hint: Key }> = {
  think: { icon: Brain, tone: "accent", key: "workgroup.role.think", hint: "workgroup.thinkHint" },
  execute: { icon: Wrench, tone: "ok", key: "workgroup.role.execute", hint: "workgroup.executeHint" },
  verify: { icon: CheckCircle2, tone: "warn", key: "workgroup.role.verify", hint: "workgroup.verifyHint" },
};

const ROLE_ORDER: Role[] = ["think", "execute", "verify"];

interface Member {
  botId: string;
  role: Role | null;
  // 空值=跟随会话模型；非空时写入委派 prompt 的 model 字段。
  model?: string;
}

interface GroupTask {
  id: string;
  title: string;
  desc: string;
  // 本地卡片创建时间：历史列表第二行显示，和侧栏历史任务一致。
  createdAt?: string;
  updatedAt?: string;
  // 这条群任务的工作区：成员们全部在这里干活。空值表示沿用全局 workdir。
  workdir?: string;
  roles: Record<string, Role>;
  // 后端 ambient 任务 id：有它才说明真的提交执行了；没有则是旧本地存档。
  taskID?: string;
  // 后端 ambient 的 ses_* 会话 id：打开对话框用这个，不能用 amb_* 任务 id。
  sessionID?: string;
  // 建任务时记录的成员模型，供 Bot 卡片展示。
  models?: Record<string, string>;
  status?: string;
  progress?: string;
  // 需要一直留在任务行上的说明（工作目录失效、建会话被拒等）。和 progress 分开：
  // progress 是执行途中的动态进度，跑起来就会被覆盖；这条是「你得知道」的静态提示。
  stateNote?: string;
  // 这张卡在这一回里真的跑起来过。会话回到 idle 时只有它为真才判成「已完成」，
  // 否则一条刚建好、还在等用户指令的卡会被误标成做完。
  everRan?: boolean;
  result?: string;
  resultBrief?: string;
}

const STORE_KEY = "copher.workgroup.v1";
interface WorkgroupState {
  members: Member[];
  tasks: GroupTask[];
}

function loadState(): WorkgroupState {
  try {
    const raw = localStorage.getItem(STORE_KEY);
    if (raw) {
      const parsed = JSON.parse(raw) as WorkgroupState;
      if (Array.isArray(parsed.members) && Array.isArray(parsed.tasks)) return parsed;
    }
  } catch {
    /* 损坏的存档直接丢弃，回到空群 */
  }
  return { members: [], tasks: [] };
}

// 角色选择器：三个角色按钮 + 一个「未分配」。选哪个就把该角色点亮，再点取消。
function RolePicker({ role, onChange }: { role: Role | null; onChange: (r: Role | null) => void }) {
  const t = useStore((s) => s.t);
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-1">
      <button
        onClick={() => onChange(null)}
        title={t("workgroup.role.none")}
        aria-label={t("workgroup.role.none")}
        className={cn(
          "flex h-6 shrink-0 items-center gap-1 rounded-md border px-1.5 text-[10.5px] transition-colors",
          role === null ? "border-line-strong bg-raised text-fg" : "border-line text-faint hover:text-muted",
        )}
      >
        <X size={10} />
      </button>
      {ROLE_ORDER.map((r) => {
        const meta = ROLE_META[r];
        const Icon = meta.icon;
        const active = role === r;
        return (
          <button
            key={r}
            onClick={() => onChange(active ? null : r)}
            title={t("workgroup.setRole", { role: t(meta.key) })}
            aria-label={t("workgroup.setRole", { role: t(meta.key) })}
            aria-pressed={active}
            className={cn(
              "flex h-6 shrink-0 items-center gap-1 rounded-md border px-1.5 text-[10.5px] transition-colors",
              active
                ? cn(
                    "border-transparent text-fg",
                    meta.tone === "accent" && "bg-accent-soft text-accent",
                    meta.tone === "ok" && "bg-ok/15 text-ok",
                    meta.tone === "warn" && "bg-warn/15 text-warn",
                  )
                : "border-line text-faint hover:text-muted",
            )}
          >
            <Icon size={10} />
            <span className="hidden sm:inline">{t(meta.key)}</span>
          </button>
        );
      })}
    </div>
  );
}

// 建群大厅的一格：Bot 图标 + 名字（可改成角色）+ 配置、移除按钮。
// 大厅里既有「点图标添加」的成员，也有「从上方拖进来」的成员；两者共用这一份渲染。
function HallCard({
  bot,
  role,
  model,
  models,
  capabilities,
  onRoleChange,
  onModelChange,
  onRemove,
  onDropBot,
}: {
  bot: BuiltinBot;
  role: Role | null;
  model?: string;
  models: { ref: string }[];
  capabilities: Record<string, AgentCapability> | null;
  onRoleChange: (r: Role | null) => void;
  onModelChange: (model: string) => void;
  onRemove: () => void;
  onDropBot: (botId: string) => void;
}) {
  const t = useStore((s) => s.t);
  const [open, setOpen] = useState(false);
  const [dragOver, setDragOver] = useState(false);
  const rowRef = useRef<HTMLDivElement>(null);
  return (
    <div
      ref={rowRef}
      onDragOver={(e) => { e.preventDefault(); setDragOver(true); }}
      onDragLeave={() => setDragOver(false)}
      onDrop={(e) => {
        e.preventDefault();
        setDragOver(false);
        const id = e.dataTransfer.getData("text/copher-bot");
        if (id && id !== bot.id) onDropBot(id);
      }}
      className={cn(
        "group/row relative rounded-panel border bg-surface transition-colors",
        dragOver ? "border-accent bg-accent-soft/40" : "border-line",
      )}
    >
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        title={t("workgroup.cfgBot")}
        aria-label={t("workgroup.cfgBot")}
        className="flex h-11 w-full items-center gap-2 rounded-[inherit] px-2 text-left transition-colors hover:bg-raised/60"
      >
        <span
          className={cn(
            "flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border",
            bot.tone === "accent" && "border-accent/30 bg-accent-soft text-accent",
            bot.tone === "ok" && "border-ok/30 bg-raised text-ok",
            bot.tone === "warn" && "border-warn/30 bg-raised text-warn",
            bot.tone === "muted" && "border-line bg-sunken text-muted",
          )}
        >
          <BotBrandIcon id={bot.id} size={15} />
        </span>
        <span className="min-w-0 flex-1">
          <span className="block truncate text-[12px] font-medium text-fg">{bot.name}</span>
          <span className="block truncate text-[10px] text-faint">
            {role ? t(`workgroup.role.${role}` as Key) : t("workgroup.role.none")}
          </span>
        </span>
      </button>
      <span className="absolute right-1 top-1 flex items-center gap-0.5 rounded-md bg-surface pl-1 opacity-0 transition-opacity focus-within:opacity-100 group-hover/row:opacity-100">
        <span
          role="button"
          tabIndex={0}
          onClick={(e) => { e.stopPropagation(); setOpen((v) => !v); }}
          onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); e.stopPropagation(); setOpen((v) => !v); } }}
          title={t("workgroup.cfgBot")}
          aria-label={t("workgroup.cfgBot")}
          className="flex h-5 w-5 items-center justify-center rounded-md text-faint transition-colors hover:bg-raised hover:text-fg"
        >
          <Settings size={11} />
        </span>
        <span
          role="button"
          tabIndex={0}
          onClick={(e) => { e.preventDefault(); e.stopPropagation(); onRemove(); }}
          onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); e.stopPropagation(); onRemove(); } }}
          title={t("workgroup.removeBot")}
          aria-label={t("workgroup.removeBot")}
          className="flex h-5 w-5 items-center justify-center rounded-md text-faint transition-colors hover:bg-err-soft hover:text-err"
        >
          <Trash2 size={11} />
        </span>
      </span>
      {open ? (
        <AnchoredPopover anchorRef={rowRef} onClose={() => setOpen(false)} width={288} className="border-line/80">
          <div className="mb-1 truncate px-1 text-[11px] font-medium text-fg">{bot.name}</div>
          <div className="mb-2 flex flex-wrap items-center gap-1 px-1">
            <CapabilityBadges botId={bot.id} table={capabilities} />
          </div>
          <div className="flex items-center gap-2 px-1">
            <span className="shrink-0 text-[11px] text-faint">{t("workgroup.role")}</span>
            <div className="min-w-0 flex-1 overflow-x-auto"><RolePicker role={role} onChange={onRoleChange} /></div>
          </div>
          <div className="mt-1.5 flex items-center gap-2 px-1">
            <span className="shrink-0 text-[11px] text-faint">{t("workgroup.model")}</span>
            <select
              value={model ?? ""}
              onChange={(e) => onModelChange(e.target.value)}
              aria-label={t("workgroup.model")}
              className="min-w-0 flex-1 rounded-md border border-line bg-sunken px-1.5 py-1 text-[11px] text-fg outline-none focus:border-accent"
            >
              <option value="">{t("workgroup.modelFollow")}</option>
              {models.map((m) => (<option key={m.ref} value={m.ref}>{m.ref}</option>))}
            </select>
          </div>
        </AnchoredPopover>
      ) : null}
    </div>
  );
}

// 顶部内置 Bot 的一格：图标 + 名字，点一下加入建群大厅，也可以拖进大厅。
// hover/点击弹属性浮层，列出真实能力、绑定 agent 与模型选择。
// 顶部内置 Bot 的一格。点击图标打开「属性 + 模型」浮层并保持打开，直到点外面或按 Esc
// ——悬浮打开会随鼠标离开瞬间消失，里面的模型下拉根本点不到。浮层里可直接配置模型，
// 入群后改的是成员模型，没入群时存在本地草稿里随「添加」一起带进去。
function DockBot({
  bot,
  inGroup,
  model,
  capabilities,
  models,
  onAdd,
  onSetModel,
  open,
  onOpenChange,
}: {
  bot: BuiltinBot;
  inGroup: boolean;
  model?: string;
  capabilities: Record<string, AgentCapability> | null;
  models: { ref: string }[];
  onAdd: (model: string) => void;
  onSetModel: (model: string) => void;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const t = useStore((s) => s.t);
  const rowRef = useRef<HTMLDivElement>(null);
  const [draft, setDraft] = useState(model ?? "");
  const toggle = () => {
    // 每次打开都以当前真实模型为准，避免上一次的点选残留。
    if (!open) setDraft(model ?? "");
    onOpenChange(!open);
  };
  const value = inGroup ? model ?? "" : draft;
  return (
    <div
      ref={rowRef}
      draggable
      onDragStart={(e) => { e.dataTransfer.setData("text/copher-bot", bot.id); e.dataTransfer.effectAllowed = "copy"; }}
      className="relative flex w-[46px] shrink-0 flex-col items-center"
    >
      <button
        type="button"
        onClick={toggle}
        title={t("workgroup.cfgBot")}
        aria-label={bot.name}
        aria-haspopup="dialog"
        aria-expanded={open}
        className={cn(
          "flex h-10 w-10 items-center justify-center rounded-lg border transition-all",
          open
            ? "border-accent bg-raised ring-2 ring-accent/20"
            : "border-line bg-surface hover:-translate-y-0.5 hover:border-accent/50 hover:bg-raised",
          inGroup && !open && "bg-sunken opacity-80",
        )}
      >
        <BotBrandIcon id={bot.id} size={20} />
      </button>
      <span className="mt-1 w-full truncate text-center text-[9.5px] text-muted">{bot.name}</span>
      {open ? (
        <AnchoredPopover anchorRef={rowRef} onClose={() => onOpenChange(false)} width={276} className="border-line/80">
          <div className="mb-1 flex items-center gap-1 px-1">
            <span className="truncate text-[12px] font-medium text-fg">{bot.name}</span>
            <span className="ml-auto shrink-0 rounded border border-line px-1 text-[9px] leading-4 text-faint">
              {inGroup ? t("workgroup.added") : t("workgroup.available")}
            </span>
          </div>
          <div className="mb-2 flex flex-wrap items-center gap-1 px-1 text-[10px] text-faint">
            <span>{t("workgroup.botAgent")}: {agentFor(bot.id)}</span>
            <CapabilityBadges botId={bot.id} table={capabilities} />
          </div>
          <div className="flex items-center gap-2 px-1">
            <span className="shrink-0 text-[11px] text-faint">{t("workgroup.model")}</span>
            <select
              value={value}
              onChange={(e) => (inGroup ? onSetModel(e.target.value) : setDraft(e.target.value))}
              aria-label={t("workgroup.model")}
              className="min-w-0 flex-1 rounded-md border border-line bg-sunken px-1.5 py-1 text-[11px] text-fg outline-none focus:border-accent"
            >
              <option value="">{t("workgroup.modelFollow")}</option>
              {/* 已配置在成员上的模型即使不在当前列表里也要保留一项，否则显示会退回「跟随会话」 */}
              {model && !models.some((m) => m.ref === value) ? <option value={value}>{value}</option> : null}
              {models.map((m) => (<option key={m.ref} value={m.ref}>{m.ref}</option>))}
            </select>
          </div>
          <button
            type="button"
            onClick={() => {
              onAdd(value);
              onOpenChange(false);
            }}
            disabled={inGroup}
            className={cn(btnPrimary, "mt-2 w-full justify-center text-[11px]")}
          >
            {inGroup ? t("workgroup.added") : t("workgroup.addBot")}
          </button>
        </AnchoredPopover>
      ) : null}
    </div>
  );
}

// 群任务的终态判定：后端可能给 done，也可能给 completed；两边都当成完成。
// 失败同样必须单独识别，否则一堆非 done 状态会被一起判成「执行中」。
function isDoneStatus(status?: string): boolean {
  return status === "done" || status === "completed";
}

function isErrorStatus(status?: string): boolean {
  return status === "error" || status === "failed" || status === "cancelled";
}

function isRunningStatus(status?: string): boolean {
  if (!status) return false;
  return status !== "done" && status !== "completed" && status !== "error" && status !== "failed" && status !== "cancelled";
}

// 群任务那一条：和 A 区的普通历史任务同一套样式 —— 标题一行、时间一行，
// 状态点用同一组绿/红/黄，运行中整行转圈。点整行切到这条任务的会话。
function TaskRow({
  task,
  active,
  confirming,
  onAskDelete,
  onConfirmDelete,
  onCancelDelete,
  onOpen,
}: {
  task: GroupTask;
  active: boolean;
  confirming: boolean;
  onAskDelete: () => void;
  onConfirmDelete: () => void;
  onCancelDelete: () => void;
  onOpen: () => void;
}) {
  const t = useStore((s) => s.t);
  // 删除不可恢复（后端那条 ambient 任务也一并删掉），所以先在这行里问一句：
  // 点掉垃圾桶不再直接没，误点一眼就能看见自己在删什么。
  if (confirming) {
    return (
      <div className="rounded-panel border border-err/40 bg-err/5 px-2.5 py-2">
        <p className="truncate text-[12px] font-medium text-fg">{task.title || t("workgroup.taskTitle")}</p>
        <p className="mt-0.5 text-[11px] text-muted">{t("workgroup.taskDeleteAsk")}</p>
        <div className="mt-2 flex justify-end gap-1.5">
          <button
            type="button"
            onClick={onCancelDelete}
            className="rounded-md border border-line bg-surface px-2.5 py-1 text-[11px] text-muted transition-colors hover:text-fg"
          >
            {t("workgroup.taskDeleteNo")}
          </button>
          <button
            type="button"
            onClick={onConfirmDelete}
            className="rounded-md border border-err/50 bg-err/10 px-2.5 py-1 text-[11px] font-medium text-err transition-colors hover:bg-err/20"
          >
            {t("workgroup.taskDeleteYes")}
          </button>
        </div>
      </div>
    );
  }
  return (
    <div className="group/row relative">
      <div
        className={cn(
          "relative flex items-center gap-1 rounded-md px-2 py-1 transition-colors",
          active ? "bg-selected text-fg" : "text-muted hover:bg-raised/60 hover:text-fg",
        )}
      >
        {active ? <span aria-hidden className="absolute left-0 top-1/2 h-3.5 w-[2px] -translate-y-1/2 rounded-full bg-accent" /> : null}
        {isRunningStatus(task.status) ? (
          <Spin className="pointer-events-none absolute left-[7px] top-1/2 -translate-y-1/2 text-accent"><Loader size={11} /></Spin>
        ) : null}
        <button
          type="button"
          onClick={task.sessionID ? onOpen : undefined}
          title={task.sessionID ? t("workgroup.taskOpen") : t("workgroup.taskNoSession")}
          aria-label={task.title || t("workgroup.taskTitle")}
          className={cn("flex min-w-0 flex-1 flex-col gap-0.5 text-left text-[12.5px]", !task.sessionID && "cursor-default")}
        >
          <span className="flex w-full min-w-0 items-center gap-1.5">
            <span className="flex h-1.5 w-1.5 shrink-0 items-center justify-center">
              {isRunningStatus(task.status) ? null : (
                <span
                  className={cn(
                    "block h-1.5 w-1.5 rounded-full",
                    isDoneStatus(task.status) ? "bg-ok" : isErrorStatus(task.status) ? "bg-err" : "bg-warn/60",
                  )}
                />
              )}
            </span>
            <span className={cn("min-w-0 flex-1 truncate", (!isDoneStatus(task.status) || isRunningStatus(task.status)) && "text-fg")}>
              {task.title || t("workgroup.taskTitle")}
            </span>
          </span>
          <span className="flex w-full min-w-0 items-center gap-1.5 pl-3">
            <span className="min-w-0 truncate font-mono text-[10px] text-faint">{fmtWhen(task.updatedAt || task.createdAt)}</span>
            {isErrorStatus(task.status) ? <span className="shrink-0 text-[10px] text-err">{t("workgroup.statusError")}</span> : null}
          </span>
        </button>
        <button
          onClick={onAskDelete}
          title={t("workgroup.taskDelete")}
          aria-label={t("workgroup.taskDelete")}
          className="shrink-0 rounded p-0.5 text-faint opacity-0 transition-opacity hover:bg-raised hover:text-err focus-visible:opacity-100 group-hover/row:opacity-100"
        >
          <Trash2 size={12} />
        </button>
      </div>
      {task.stateNote ? <p className="px-2.5 pb-1 pl-7 text-[10.5px] leading-snug text-warn">{task.stateNote}</p> : null}
    </div>
  );
}

// 新建任务的内联表单：工作区、按成员分配角色。标题不在这里填 —— 群任务建好后
// 是一条普通会话，标题由后端从用户真正发出的那条指令里取，开场语与各 Bot 的报到
// 都不参与，所以表单不再需要标题输入框。
function TaskForm({
  members,
  bots,
  models,
  workdir,
  workspaces,
  onPickWorkspace,
  onSubmit,
  onCancel,
}: {
  members: Member[];
  bots: Record<string, BuiltinBot>;
  models: { ref: string }[];
  workdir: string;
  workspaces: string[];
  onPickWorkspace: () => Promise<{ dir?: string; error?: string } | null>;
  onSubmit: (task: GroupTask) => void;
  onCancel: () => void;
}) {
  const t = useStore((s) => s.t);
  const [picking, setPicking] = useState(false);
  // 工作区默认用服务/当前会话的目录：不选也有一条确定的执行目录，和改造前一致。
  const [dir, setDir] = useState(workdir);
  // 角色按成员入群时的推荐值预填（addBot 已经按能力矩阵给过 preferred）。
  // 空对象会让「不手动选角色」的成员在提交时被过滤掉，最后只剩一个没有分工的空任务。
  const [roles, setRoles] = useState<Record<string, Role>>(() => {
    const init: Record<string, Role> = {};
    for (const m of members) if (m.role) init[m.botId] = m.role;
    return init;
  });
  const [modelOverrides, setModelOverrides] = useState<Record<string, string>>({});

  const pickDir = async () => {
    setPicking(true);
    try {
      const res = await onPickWorkspace();
      if (res?.dir) setDir(res.dir);
    } finally {
      setPicking(false);
    }
  };

  const submit = () => {
    // 没有成员就没有分工，生成出来的 prompt 只有框架没有内容，后端会把它当成
    // 一个空任务立刻 wake 起来跑。这里直接拦住，不做静默提交。
    if (members.length === 0) return;
    const id = `t_${Date.now()}`;
    const chosen: Record<string, string> = {};
    for (const m of members) {
      const model = modelOverrides[m.botId] ?? m.model;
      if (model) chosen[m.botId] = model;
    }
    // 只提交至少有一个成员被分到角色的任务。
    if (Object.keys(roles).length === 0) return;
    // 标题留空：这条会话的标题会在用户发出第一条指令后由后端自动取，
    // 群任务列表再从会话 title 回填，所以这里不写死任何标题。
    onSubmit({ id, title: "", desc: "", workdir: dir.trim(), roles, models: chosen });
  };
  const noMembers = members.length === 0;
  const noRoles = !noMembers && members.every((m) => !roles[m.botId]);

  return (
    <div className="rounded-panel border border-accent/30 bg-accent-soft/30 p-3">
      <div className="mb-2 text-[11.5px] font-medium uppercase tracking-wider text-accent">{t("workgroup.taskAssign")}</div>
      {/* 工作区：选了之后这一组的 Bot 都只在这个目录里干活（写进委派 prompt 的最高
          优先级工作目录）。默认是本会话所在目录，不选就不用管。 */}
      <div className="mb-3 flex items-center gap-1.5">
        <span className="shrink-0 text-[11px] text-faint">{t("workgroup.workspace")}</span>
        <select
          value={workspaces.includes(dir) ? dir : ""}
          onChange={(e) => setDir(e.target.value || workdir)}
          aria-label={t("workgroup.workspace")}
          className="min-w-0 flex-1 rounded-md border border-line bg-sunken px-1.5 py-1 text-[11px] text-fg outline-none focus:border-accent"
        >
          {/* 当前目录可能不在快捷列表里（比如新建的外部目录），单独留一项并标出来。 */}
          <option value="">{dir || t("workgroup.workspaceNone")}</option>
          {workspaces.map((w) => (
            <option key={w} value={w}>
              {w}
            </option>
          ))}
        </select>
        <button
          type="button"
          onClick={() => void pickDir()}
          disabled={picking}
          title={t("workgroup.workspacePick")}
          aria-label={t("workgroup.workspacePick")}
          className={cn(btnOutline, "shrink-0", picking && "opacity-40")}
        >
          <FolderOpen size={12} />
        </button>
      </div>
      {members.length === 0 ? (
        <div className="mb-3 rounded-md border border-line bg-sunken px-2.5 py-2 text-[11.5px] text-faint">
          {t("workgroup.taskNoBots")}
        </div>
      ) : (
        <div className="mb-3 space-y-1.5">
          {members.map((m) => {
            const bot = bots[m.botId];
            if (!bot) return null;
            return (
              <div key={m.botId} className="rounded-md border border-line bg-sunken/40 px-2 py-1.5">
                <div className="flex min-w-0 items-center gap-2">
                  <span className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md border border-line bg-sunken text-muted">
                    <BotBrandIcon id={bot.id} size={12} />
                  </span>
                  <span className="min-w-0 flex-1 truncate text-[12px] text-fg">{bot.name}</span>
                </div>
                <div className="mt-1.5 flex items-center gap-2">
                  <span className="shrink-0 text-[11px] text-faint">{t("workgroup.role")}</span>
                  <div className="min-w-0 flex-1 overflow-x-auto">
                    <RolePicker
                      role={roles[m.botId] ?? null}
                      onChange={(r) => {
                        const next = { ...roles };
                        if (r) next[m.botId] = r;
                        else delete next[m.botId];
                        setRoles(next);
                      }}
                    />
                  </div>
                </div>
                {/* 模型单独一行：塞进角色行里会把角色选择挤成一条窄缝（窄面板下溢出）。 */}
                <div className="mt-1.5 flex items-center gap-2">
                  <span className="shrink-0 text-[11px] text-faint">模型</span>
                  <select
                    value={m.model ?? ""}
                    onChange={(e) => setModelOverrides((prev) => ({ ...prev, [m.botId]: e.target.value }))}
                    aria-label="模型"
                    className="min-w-0 flex-1 rounded-md border border-line bg-sunken px-1.5 py-1 text-[11px] text-fg outline-none focus:border-accent"
                  >
                    <option value="">跟随会话</option>
                    {models.map((m2) => (
                      <option key={m2.ref} value={m2.ref}>{m2.ref}</option>
                    ))}
                  </select>
                </div>
              </div>
            );
          })}
        </div>
      )}
      <div className="flex justify-end gap-1.5">
        <button onClick={onCancel} className={btnOutline}>
          {t("workgroup.taskCancel")}
        </button>
        <button
          onClick={submit}
          disabled={noMembers || noRoles}
          title={noMembers ? t("workgroup.taskNoBots") : noRoles ? t("workgroup.taskNoRoles") : undefined}
          className={cn(btnPrimary, (noMembers || noRoles) && "cursor-not-allowed opacity-40")}
        >
          <Plus size={12} />
          {t("workgroup.taskCreate")}
        </button>
      </div>
    </div>
  );
}

export function WorkgroupPanel({ zone = "c" }: { zone?: "a" | "c" }) {
  const t = useStore((s) => s.t);
  const workdir = useStore((s) => s.workdir);
  const workspaces = useStore((s) => s.workspaces);
  const currentID = useStore((s) => s.currentID);
  const openSession = useStore((s) => s.openSession);
  const addWorkspace = useStore((s) => s.addWorkspace);
  const pickWorkspaceDir = useStore((s) => s.pickWorkspaceDir);  const allModels = useStore((s) => s.models);
  const [state, setState] = useState<WorkgroupState>(() => loadState());
  const [formOpen, setFormOpen] = useState(false);
  // 「新建群任务」按钮：分配角色表单向上弹出时要以它为锚点。
  const taskBtnRef = useRef<HTMLButtonElement>(null);
  // 正在等二次确认的那条任务（TaskRow 里换成「确认删除」那一版）。只存一条：
  // 任务列表一行一个确认条，同时开两个没有意义。
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null);
  // 顶部 Bot 属性浮层：点击图标打开并固定，点外面或 Esc 关闭。只开一个。
  const [openBot, setOpenBot] = useState<string | null>(null);
  // 大厅拖拽高亮：dragover 时给一圈强调边框，明确「这里可以松手」。
  const [hallDragOver, setHallDragOver] = useState(false);
  const [desktop, setDesktop] = useState(false);
  // 桌面原生壳判定：壳里群列的标题已经上提到顶栏那颗槽位（TopBar 的
  // topbar-group-slot），列内不再画标题带，内容与右侧对话框从同一条水平线开始。
  const [native, setNative] = useState(false);
  // 后端 agent 的真实能力表。null 表示还没读到（或读失败），此时不画能力徽标——
  // 宁可不显示，也不要显示一份靠前端猜测的白名单。
  const [capabilities, setCapabilities] = useState<Record<string, AgentCapability> | null>(null);

  useEffect(() => setDesktop(typeof window !== "undefined" && !!window.navigator), []);
  useEffect(() => setNative(isDesktopNative()), []);

  // 能力徽标读后端实际启用的 agent 配置，而不是前端那张表：后端改了工具白名单，
  // 这里跟着变。读失败不阻止入群与建任务，只是少一个徽标。
  useEffect(() => {
    let alive = true;
    fetchAgentCapabilities()
      .then((table) => {
        if (alive) setCapabilities(table);
      })
      .catch(() => {
        if (alive) setCapabilities(null);
      });
    return () => {
      alive = false;
    };
  }, []);

  // 持久化：成员与任务都存 localStorage，重启与刷新都不丢。
  useEffect(() => {
    try {
      localStorage.setItem(STORE_KEY, JSON.stringify(state));
    } catch {
      /* 写入失败不阻断交互，下次再试 */
    }
  }, [state]);

  const bots = useMemo(() => {
    const map: Record<string, BuiltinBot> = {};
    for (const b of BUILTIN_BOTS) map[b.id] = b;
    return map;
  }, []);

  // 与 Composer 一致：按 ref 去重，去掉不可选项，按 ref 排序，避免下拉顺序乱跳。
  const models = useMemo(() => {
    const byRef = new Map<string, { ref: string }>();
    for (const m of allModels) if (m.ref && !m.hidden) byRef.set(m.ref, m);
    return [...byRef.values()].sort((a, b) => a.ref.localeCompare(b.ref));
  }, [allModels]);

  const memberSet = useMemo(() => new Set(state.members.map((m) => m.botId)), [state.members]);

  const addBot = useCallback((botId: string, modelOverride?: string) => {
    setState((s) => {
      if (s.members.some((m) => m.botId === botId)) return s;
      // 能力矩阵：入群时按该 Bot 擅长的角色预选，用户可再改。
      const role = BOT_CAPABILITIES[botId]?.preferred ?? null;
      // 从顶部图标的属性浮层添加时会带上用户先选好的模型；拖拽进来则用默认值。
      const model = modelOverride !== undefined ? modelOverride : BOT_CAPABILITIES[botId]?.defaultModel ?? "";
      return { ...s, members: [...s.members, { botId, role, model }] };
    });
  }, []);

  const removeBot = useCallback((botId: string) => {
    setState((s) => ({
      ...s,
      members: s.members.filter((m) => m.botId !== botId),
      tasks: s.tasks.map((tk) => {
        const next = { ...tk.roles };
        delete next[botId];
        return { ...tk, roles: next };
      }),
    }));
  }, []);

  const setRole = useCallback((botId: string, role: Role | null) => {
    setState((s) => ({
      ...s,
      members: s.members.map((m) => (m.botId === botId ? { ...m, role } : m)),
    }));
  }, []);

  const setModel = useCallback((botId: string, model: string) => {
    setState((s) => ({
      ...s,
      members: s.members.map((m) => (m.botId === botId ? { ...m, model } : m)),
    }));
  }, []);

  // 群任务的工作区选择：桌面壳走原生目录框并加进快捷列表；浏览器里没有原生框，
  // 退回手填绝对路径（与侧栏工作区入口同一套降级）。
  const pickWorkspace = useCallback(async (): Promise<{ dir?: string; error?: string } | null> => {
    const picked = await pickWorkspaceDir();
    if (picked) {
      addWorkspace(picked);
      return { dir: picked };
    }
    if (typeof window === "undefined") return null;
    const typed = window.prompt(t("workgroup.workspaceInput"), workdir || "");
    const path = (typed || "").trim();
    if (!path) return null;
    addWorkspace(path);
    return { dir: path };
  }, [pickWorkspaceDir, addWorkspace, t, workdir]);

  // 群任务提交到后端真实执行：把「成员 + 角色」翻译成分工 prompt，交给 wake 任务。
  // 先把本地卡片落进去（status=running），拿到后端 id 后轮询状态/结果回填。
  const addTask = useCallback(async (task: GroupTask) => {
    const members = state.members
      .filter((m) => task.roles[m.botId])
      .map((m) => ({
        botId: m.botId,
        name: bots[m.botId]?.name ?? m.botId,
        role: task.roles[m.botId],
        model: task.models?.[m.botId] ?? m.model,
      }));
    // 兜底：表单已经拦过一次，这里再拦一次，避免别的入口绕过校验提交空群任务。
    if (members.length === 0) return;
    setFormOpen(false);
    // 表单选的工作区优先；没选（或老存档）才退回会话所在的全局目录。
    const dir = task.workdir?.trim() || workdir;
    // 分工说明不进对话：分工说明存在本地存档，用户真正下令时由 Composer 拼进那条指令。
    // 建任务时对话框里只有「我 + 各 Bot 报到」，一个模型都不会被调用。
    const brief = buildDelegatePrompt(task.desc, members, dir);
    // 本地先插一条带 pending 任务的卡，会话建好后补 sessionID。
    const localID = `t_${Date.now()}`;
    const now = new Date().toISOString();
    const pending: GroupTask = { ...task, id: localID, createdAt: now, updatedAt: now, status: "running", progress: "正在建会话…" };
    setState((s) => ({ ...s, tasks: [...s.tasks, pending] }));
    try {
      // 只建一条普通会话，不提交 wake 任务：wake 任务一建好后端就会起 build 会话、
      // 拿它当首句话去调模型，于是用户进对话框先看到一段模型思考。这里建的是空会话，
      // 签到全在本地渲染，用户不下指令就一直安静待着。
      let created: { id: string; sessionID: string };
      let dirMissing = false;
      try {
        created = await submitGroupTask(dir);
      } catch (e: any) {
        // 目录可能已经从磁盘上删掉了（桌面壳还原上次的 -dir，用户又把那个目录挪走或删了）。
        // 此时仍带着 location 建会话，后端只回 "location must be an existing directory"，
        // 任务卡上便只剩「失败」两个字，用户不知道该去哪儿改。前端在浏览器里没法判断
        // 本地路径存不存在，就认后端这个答复：退回不带 location 再建一次，后端会给它分配
        // 一个临时目录（ScratchWorkspace），同时把原因写进任务卡，提示去表单重选工作区。
        if (!/existing directory/i.test(String(e?.message || ""))) throw e;
        created = await submitGroupTask(undefined);
        dirMissing = true;
      }
      const sessionID = created.sessionID;
      setState((s) => ({
        ...s,
        tasks: s.tasks.map((tk) =>
          tk.id === localID
            ? {
                ...tk,
                sessionID,
                status: "running",
                progress: "等待你的指令",
                // 目录失效时任务照样能建（落在临时目录里），但必须在行上一直说清为什么
                // 目录不对、去哪儿改：progress 只活到会话跑起来那一刻，用户看不完就没了。
                stateNote: dirMissing ? t("workgroup.dirMissing", { dir }) : undefined,
              }
            : tk,
        ),
      }));
      // 点「新建群任务」后直接进入这条会话；先记下成员，ChatPanel 才能在
      // 对话框里画出开场与各 Bot 的报到。
      if (sessionID) {
        saveGroupDialog({
          sessionID,
          taskID: "",
          title: task.title,
          members,
          // 分工说明随会话存档：对话里没有它，用户下令时再拼进去。
          brief,
          startedAt: Date.now(),
        });
        void openSession(sessionID);
      }
    } catch (e: any) {
      // 真没建成（后端拒了、网络断了）也不能只给一个「失败」徽标：把后端说法留在行上，
      // 用户至少知道是路径不对、模型不存在还是服务没起。
      setState((s) => ({
        ...s,
        tasks: s.tasks.map((tk) =>
          tk.id === localID
            ? { ...tk, status: "error", progress: t("workgroup.createFailed"), stateNote: t("workgroup.createFailedHint", { err: String(e?.message || e) }) }
            : tk,
        ),
      }));
    }
  }, [state.members, bots, workdir, openSession]);

  // 轮询会话状态，回填到本地任务卡。群任务现在是一条普通会话（不再建 wake 任务），
  // 所以看的是会话本身跑没跑完；有 taskID 的老任务仍按 ambient 状态回填。
  //
  // 轮询范围只看「这张卡还有没有意义再问一次」，不看它此刻是不是终态。按终态筛过一次的
  // 后果很具体：卡片跑完一轮被标成 done，effect 从此不再重跑，用户随后在对话框里让团队
  // 继续干活，会话在跑、列表上却一直写着「已完成」。所以只要这张卡还挂着会话或任务 id，
  // 就一直问下去——2.5 秒一次的几条状态查询，换状态永远不撒谎。
  const liveTasks = state.tasks.filter((tk) => tk.sessionID || tk.taskID);
  // effect 只该在「要问哪些卡」真的变了时重建：依赖数组直接用对象会每渲染一次就重启
  // 定时器（并且把 tick 的闭包困在旧快照里），这里用 id 串把它们钉成稳定值。
  const liveKey = liveTasks.map((tk) => `${tk.id}:${tk.sessionID ?? ""}:${tk.taskID ?? ""}`).join("|");
  useEffect(() => {
    if (!liveKey) return;
    let stopped = false;
    const tick = async () => {
      try {
        const [sessionPage, statuses] = await Promise.all([
          // 这个接口回的是分页对象 { sessions, next }，不是数组：按数组解会直接
          // TypeError，被下面的 catch 吞掉，卡片就永远停在旧状态。
          api<{ sessions?: { id: string; status?: string; title?: string; updatedAt?: string }[] }>("/api/sessions?limit=100").catch(
            () => ({ sessions: [] }),
          ),
          fetchGroupTaskStatuses().catch(() => [] as GroupTaskStatus[]),
        ]);
        const sessions = sessionPage?.sessions || [];
        if (stopped) return;
        const bySession = new Map(sessions.map((s) => [s.id, s]));
        // 列表只取第一页，卡片上的会话可能落在第 100 条之后——那并不等于它没了。
        // 所以列表里查不到的先单独确认一次，真有才补进表里；确认不到（404）才认定
        // 这条会话已经不存在，交给下面的分支收尾。
        const missing = liveTasks
          .filter((tk) => tk.sessionID && !bySession.has(tk.sessionID) && tk.status === "running")
          .map((tk) => tk.sessionID as string);
        for (const id of missing) {
          try {
            const one = await api<{ id: string; status?: string; title?: string }>(
              `/api/sessions/${encodeURIComponent(id)}`,
            );
            if (one?.id) bySession.set(one.id, one);
          } catch {
            /* 404：确实没了，保持不在表里 */
          }
        }
        if (stopped) return;
        const byID = new Map<string, GroupTaskStatus>(statuses.map((s) => [s.id, s]));
        setState((s) => {
          return {
            ...s,
            tasks: s.tasks.map((tk) => {
              const live = tk.sessionID ? bySession.get(tk.sessionID) : undefined;
              const st = tk.taskID ? byID.get(tk.taskID) : undefined;
              const patch: Partial<GroupTask> = {};
              // 会话在用户下令后会由后端取标题；群任务历史行和普通历史任务一样显示。
              const liveTitle = live?.title?.trim();
              if (live?.updatedAt && live.updatedAt !== tk.updatedAt) patch.updatedAt = live.updatedAt;
              if (liveTitle && liveTitle !== tk.title) patch.title = liveTitle;
              let status = tk.status;
              let progress = tk.progress;
              if (st) {
                const done = st.status === "done" || st.status === "completed";
                const failed = st.status === "error" || st.status === "failed";
                status = done ? "done" : failed ? "error" : "running";
                progress = st.progress ?? progress;
              } else if (live) {
                // 普通会话：idle 且用户还没下指令 = 还在等；跑起来才是 running。
                // 群任务没有后端任务 id，状态只能从会话推：一旦真的跑过又回到 idle，
                // 这一轮就算结束了，否则徽标会一直转下去。
                //
                // running 这一支不受旧 status 约束：会话在跑，卡片就必须在转。以前只把
                // 已经 running 的卡往 done 收，反过来从不复位，于是「跑完一轮又接着干」
                // 的卡片永远停在已完成。
                if (live.status === "error") status = "error";
                else if (live.status === "running" || live.status === "waiting") {
                  status = "running";
                  progress = "团队正在执行";
                } else if (live.status === "idle") {
                  // 见过它跑（或者卡片本来就标着 running）才收尾为 done；一次都没跑过的
                  // 新卡继续显示「等待你的指令」，别让刚建好就出现的卡先说「已完成」。
                  if (status === "running" || tk.everRan) status = "done";
                  progress = undefined;
                }
              } else if (status === "running") {
                // 走到这里说明两个后端来源都没给出可用的状态：会话查不到（已删除或
                // 从未建成），或老存档的 taskID 指向的 wake 任务已被清掉。原地不动会
                // 永远转圈——「执行中」会一直转到用户删掉它为止。没有任何运行中的证据，
                // 就按已结束收尾，而不是让卡片假装还在干活。
                status = "done";
                progress = undefined;
              }
              return {
                ...tk,
                ...patch,
                status,
                progress,
                sessionID: st?.sessionID || tk.sessionID,
                // 记住这张卡这一回真跑过：只有本跳看到会话在跑（或以前见过）才置位，
                // idle 时才敢把它判成已结束（见上面那一支）。
                everRan: tk.everRan || (live ? live.status === "running" || live.status === "waiting" : false),
                result: st?.result ?? tk.result,
                resultBrief: st?.resultBrief ?? tk.resultBrief,
              };
            }),
          };
        });
      } catch {
        /* 轮询失败下次再试，不打断界面 */
      }
    };
    void tick();
    const timer = setInterval(tick, 2500);
    return () => {
      stopped = true;
      clearInterval(timer);
    };
  }, [liveKey]);

  const deleteTask = useCallback(async (taskId: string) => {
    const task = state.tasks.find((tk) => tk.id === taskId);
    setState((s) => ({ ...s, tasks: s.tasks.filter((tk) => tk.id !== taskId) }));
    if (task?.taskID) {
      try {
        await deleteGroupTask(task.taskID);
      } catch {
        /* 本地已删；后端删除失败下次 reconcile 会处理 */
      }
    } else if (task?.sessionID) {
      // 群任务现在是一条普通会话：删群任务就是把那条会话一起删掉，
      // 否则它会在侧栏里留一条没人认领的空对话。
      try {
        await api(`/api/sessions/${encodeURIComponent(task.sessionID)}`, { method: "DELETE" });
      } catch {
        /* 删除失败不回滚本地，用户重开后会重新对账 */
      }
    }
  }, [state.tasks]);

  return (
    <section
      data-wallpaper-zone={zone}
      className={cn(
        "wallpapered flex h-full min-h-0 flex-col",
        zone === "a" ? "zone-a-glass bg-zone-a" : "bg-zone-b",
      )}
      aria-label={t("nav.workgroup")}
    >
      {/* 桌面原生壳里群列的标题上提到顶栏那颗槽位（TopBar 的 topbar-group-slot），
          这一列不再自己画一条 40px 的标题带 —— 用户要的「把 Bot工作群 移到顶部显示」，
          群列内容于是与右侧对话框从同一条水平线开始，两条分割线也就对齐了。
          浏览器与手机壳没有那颗槽位，仍在列内补一条。 */}
      {desktop && zone === "a" && !native ? (
        <header className="flex h-10 shrink-0 items-center gap-2 border-b border-line px-3">
          <Bot size={15} className="shrink-0 text-accent" />
          <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-fg">{t("nav.workgroup")}</span>
        </header>
      ) : null}
      {desktop ? null : (
        <header className="flex h-10 shrink-0 items-center gap-2 border-b border-line bg-zone-b px-3.5">
          <Bot size={15} className="shrink-0 text-accent" />
          <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-fg">{t("nav.workgroup")}</span>
        </header>
      )}

      {/* 新布局：最上方一排内置 Bot（拖进大厅或点选添加）；中间建群大厅；
          下方一半高度给群任务历史。原来的「群成员」区块已去掉，成员只在大厅里出现。 */}
      <div className="min-h-0 flex-1 px-3 py-2.5">
        <div className="mx-auto flex h-full min-h-0 w-full max-w-[860px] flex-col gap-2">
          {/* 顶部：内置 Bot 图标横排。点击图标弹出属性与模型配置浮层（点外面关闭）；
              图标可拖到中间建群大厅，或在浮层里点「添加 Bot」入群。 */}
          <section className="shrink-0">
            <div className="mb-1.5 flex items-center gap-2">
              <span className="text-[11.5px] font-medium uppercase tracking-wider text-faint">{t("workgroup.builtin")}</span>
            </div>
            <div className="flex items-start justify-between gap-0.5 overflow-x-auto rounded-panel border border-line bg-surface/50 px-1.5 py-2">
              {BUILTIN_BOTS.map((bot) => (
                <DockBot
                  key={bot.id}
                  bot={bot}
                  inGroup={memberSet.has(bot.id)}
                  model={state.members.find((m) => m.botId === bot.id)?.model}
                  capabilities={capabilities}
                  models={models}
                  onAdd={(model) => addBot(bot.id, model)}
                  onSetModel={(model) => setModel(bot.id, model)}
                  open={openBot === bot.id}
                  onOpenChange={(v) => setOpenBot(v ? bot.id : null)}
                />
              ))}
            </div>
          </section>

          {/* 中间：建群大厅。拖进来的 Bot 与点选添加的 Bot 都落在这里，
              可继续调角色/模型或移出；空的时候给一句提示。 */}
          <section
            className={cn(
              "flex min-h-0 flex-1 flex-col rounded-panel border border-dashed transition-colors",
              hallDragOver ? "border-accent bg-accent-soft/30" : "border-line bg-surface/40",
            )}
            onDragOver={(e) => { e.preventDefault(); setHallDragOver(true); }}
            onDragLeave={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node)) setHallDragOver(false); }}
            onDrop={(e) => {
              e.preventDefault();
              setHallDragOver(false);
              const id = e.dataTransfer.getData("text/copher-bot");
              if (id) addBot(id);
            }}
          >
            <div className="flex shrink-0 items-center justify-between gap-2 px-2.5 pb-1 pt-2">
              <span className="text-[11.5px] font-medium uppercase tracking-wider text-faint">
                {t("workgroup.hall")}
              </span>
              <span className="text-[11px] text-faint">{state.members.length}</span>
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto px-2.5 pb-2">
              {state.members.length === 0 ? (
                <div className="flex h-full min-h-[64px] flex-col items-center justify-center gap-1 text-center text-[11px] text-faint">
                  <Bot size={16} className="text-faint" />
                  <span>{t("workgroup.hallHint")}</span>
                </div>
              ) : (
                <div className="grid grid-cols-2 gap-1.5">
                  {state.members.map((m) => {
                    const bot = bots[m.botId];
                    if (!bot) return null;
                    return (
                      <HallCard
                        key={m.botId}
                        bot={bot}
                        role={m.role}
                        model={m.model}
                        models={models}
                        capabilities={capabilities}
                        onRoleChange={(r) => setRole(m.botId, r)}
                        onModelChange={(model) => setModel(m.botId, model)}
                        onRemove={() => removeBot(m.botId)}
                        onDropBot={(id) => addBot(id)}
                      />
                    );
                  })}
                </div>
              )}
            </div>
          </section>

          {/* 下方：群任务历史，占整个中部区域的一半高度，行样式与 A 区历史任务一致。 */}
          <section className="flex min-h-0 flex-1 flex-col">
            <div className="mb-1 flex shrink-0 items-center gap-2">
              <span className="text-[11.5px] font-medium uppercase tracking-wider text-faint">{t("workgroup.tasks")}</span>
              <span className="text-[11px] text-faint">{state.tasks.length}</span>
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto pr-0.5">
              {state.tasks.length === 0 ? (
                <div className="rounded-panel border border-dashed border-line bg-surface/50 p-4">
                  <EmptyState icon={<CheckCircle2 size={20} className="text-faint" />} text={t("workgroup.tasksEmpty")} compact />
                  <p className="text-center text-[11px] text-faint">{t("workgroup.tasksEmptyHint")}</p>
                </div>
              ) : (
                <div className="space-y-0.5">
                  {state.tasks.map((task) => (
                    <TaskRow
                      key={task.id}
                      task={task}
                      active={!!task.sessionID && task.sessionID === currentID}
                      confirming={confirmDelete === task.id}
                      onAskDelete={() => setConfirmDelete(task.id)}
                      onConfirmDelete={() => { setConfirmDelete(null); void deleteTask(task.id); }}
                      onCancelDelete={() => setConfirmDelete(null)}
                      onOpen={() => { if (task.sessionID) void openSession(task.sessionID); }}
                    />
                  ))}
                </div>
              )}
            </div>
            <div className="mt-2 shrink-0 pt-1">
              <button ref={taskBtnRef} onClick={() => setFormOpen((v) => !v)} className={cn(btnPrimary, "w-full justify-center")}>
                <Plus size={12} />
                {t("workgroup.newTask")}
              </button>
            </div>
          </section>
        </div>
      </div>

      {/* 分配角色表单不再向下展开（会顶出面板、被下方应用页遮住），改为以按钮为锚点
          向上弹出的浮层：portal 到 body，浮在整个应用之上，高度超限时内部滚动。 */}
      {formOpen ? (
        <AnchoredPopover
          anchorRef={taskBtnRef}
          placement="top"
          width={320}
          onClose={() => setFormOpen(false)}
          className="max-h-[min(72vh,560px)] overflow-y-auto"
        >
          <TaskForm
            members={state.members}
            bots={bots}
            models={models}
            workdir={workdir}
            workspaces={workspaces}
            onPickWorkspace={pickWorkspace}
            onSubmit={addTask}
            onCancel={() => setFormOpen(false)}
          />
        </AnchoredPopover>
      ) : null}
    </section>
  );
}
