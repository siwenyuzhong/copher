"use client";

import { useCallback, useEffect, useState } from "react";
import { ChevronDown, ChevronRight, Pencil, Play, Plus, ShieldAlert, Timer, Trash2 } from "lucide-react";
import {
  cn,
  btn,
  btnGhost,
  btnOutline,
  btnPrimary,
  EmptyState,
  Field,
  inputCls,
  panelCls,
  Pill,
  Spinner,
} from "../ui";
import { api } from "@/lib/api";
import { fmtExact, fmtTime, shortRef, truncate, baseName } from "@/lib/format";
import { fetchAllTenants, showsAllTenants, useStore } from "@/store/useStore";
import type { JobInfo } from "@/lib/types";

const MODES = ["default", "acceptEdits", "plan", "bypassPermissions", "fullAccess"] as const;
const MODE_KEYS = {
  default: "mode.default",
  acceptEdits: "mode.acceptEdits",
  plan: "mode.plan",
  bypassPermissions: "mode.bypassPermissions",
  fullAccess: "mode.fullAccess",
} as const;

const CATCH_UP = ["", "collapse", "last", "all", "none"] as const;

// 服务端要等整轮跑完才回答"立即运行"，所以飞行中得自己拉一次会话列表，否则新会话
// 只能在响应回来后、甚至手动刷新时才出现。节奏跟后台回合的轮询一致。
const runPollEvery = 4000;

interface FormState {
  cron: string;
  prompt: string;
  sessionID: string;
  agent: string;
  mode: string;
  model: string;
  catchUp: string;
  maxMissed: string;
}

const EMPTY_FORM: FormState = {
  cron: "",
  prompt: "",
  sessionID: "",
  agent: "",
  mode: "",
  model: "",
  catchUp: "",
  maxMissed: "",
};

const selectCls =
  "h-8 w-full rounded-lg border border-line bg-sunken px-2 text-[12px] outline-none transition-colors focus:border-accent";

export function JobsPanel() {
  const t = useStore((s) => s.t);
  const sessions = useStore((s) => s.sessions);
  const agents = useStore((s) => s.agents);
  const models = useStore((s) => s.models);
  const refreshSessions = useStore((s) => s.refreshSessions);
  const openSession = useStore((s) => s.openSession);
  const toast = useStore((s) => s.toast);
  // 判断某一行的任务是不是"当前这个工作区的"，用的就是配置报回来的 project id。
  const project = useStore((s) => s.project);
  // 新建的任务落在哪儿：服务端按自己的 -dir 定 project 与 workdir，界面要提前说。
  const workdir = useStore((s) => s.workdir);
  // 对话里的 job 工具改了调度表只能朝那条会话的流喊一声，store 收下这个版本号。
  // 开着的那一列靠它重取，否则任务建好了页面上还是没有。
  const jobsRev = useStore((s) => s.jobsRev);

  // 一个库装着所有工作区的排期，所以这一列默认跨工作区取全量，别让"桌面版看不到"
  // 变成"桌面版以为没有"。一把作用域受限的 key 会 403，useStore 里那次降级之后
  // 后面的请求只能拿到本项目，标题也跟着改成"仅当前工作区"。
  const [jobs, setJobs] = useState<JobInfo[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [booted, setBooted] = useState(false);
  const [all, setAll] = useState(true);

  const reload = useCallback(async () => {
    setLoading(true);
    try {
      const res = await fetchAllTenants<{ jobs: JobInfo[] }>("/api/jobs");
      setJobs(res.jobs || []);
      setError(null);
    } catch (e) {
      setError(String((e as Error)?.message || e));
    } finally {
      setLoading(false);
      setBooted(true);
      setAll(showsAllTenants());
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload, jobsRev]);

  const [form, setForm] = useState<FormState>(EMPTY_FORM);
  const [editing, setEditing] = useState<JobInfo | null>(null);
  const [formError, setFormError] = useState("");
  const [saving, setSaving] = useState(false);
  const [running, setRunning] = useState<string | null>(null);
  const [armed, setArmed] = useState<string | null>(null);
  const [open, setOpen] = useState<string | null>(null);

  function set<K extends keyof FormState>(key: K, value: FormState[K]) {
    setForm((prev) => ({ ...prev, [key]: value }));
  }

  function resetForm() {
    setForm(EMPTY_FORM);
    setEditing(null);
    setFormError("");
  }

  function loadJob(j: JobInfo) {
    setEditing(j);
    setFormError("");
    setForm({
      cron: j.cron || "",
      prompt: j.prompt || "",
      sessionID: j.sessionID || "",
      agent: j.agent || "",
      mode: j.mode || "",
      model: j.model || "",
      catchUp: j.catchUp || "",
      maxMissed: typeof j.maxMissed === "number" ? String(j.maxMissed) : "",
    });
  }

  async function submit() {
    const cron = form.cron.trim();
    const prompt = form.prompt.trim();
    if (!cron || !prompt) {
      setFormError(t("common.error"));
      return;
    }
    setFormError("");
    setSaving(true);
    const body: Record<string, unknown> = { cron, prompt };
    if (form.sessionID) body.sessionID = form.sessionID;
    if (form.agent) body.agent = form.agent;
    if (form.mode) body.mode = form.mode;
    if (form.model) body.model = form.model;
    if (form.catchUp) body.catchUp = form.catchUp;
    if (form.maxMissed !== "") {
      const n = Number(form.maxMissed);
      if (!Number.isNaN(n)) body.maxMissed = n;
    }
    try {
      if (editing) {
        // PATCH 只认这五个字段；目标会话 / agent / mode / 模型建作业时定下就不可改，
        // 多发几个键服务端会静默丢掉，界面不能假装它们生效了。
        const patch: Record<string, unknown> = { cron, prompt };
        if (form.catchUp) patch.catchUp = form.catchUp;
        if (form.maxMissed !== "") {
          const n = Number(form.maxMissed);
          if (!Number.isNaN(n)) patch.maxMissed = n;
        }
        await api<JobInfo>(`/api/jobs/${editing.id}`, { method: "PATCH", body: patch });
      } else {
        await api<JobInfo>("/api/jobs", { method: "POST", body });
      }
      toast(t(editing ? "jobs.save" : "jobs.add"), "success");
      resetForm();
      reload();
    } catch (e) {
      setFormError(String((e as Error)?.message || e));
    } finally {
      setSaving(false);
    }
  }

  async function toggleEnabled(j: JobInfo) {
    try {
      await api<JobInfo>(`/api/jobs/${j.id}`, { method: "PATCH", body: { enabled: !j.enabled } });
      reload();
    } catch (e) {
      toast(String((e as Error)?.message || e), "error");
    }
  }

  async function runNow(j: JobInfo) {
    setRunning(j.id);
    // 一次运行可能在飞行中才新建会话，而那条会话的流没人订阅：只能靠拉列表让它进侧栏，
    // 否则用户点完"立即运行"要手动刷新才看得见。
    const poll = setInterval(() => void refreshSessions(), runPollEvery);
    try {
      const res = await api<{ job?: JobInfo; result?: string; error?: string }>(`/api/jobs/${j.id}/run`, {
        method: "POST",
      });
      const text = truncate(res.result || res.error || t("jobs.result"), 120);
      toast(text, res.error ? "error" : "success");
    } catch (e) {
      toast(String((e as Error)?.message || e), "error");
    } finally {
      clearInterval(poll);
      setRunning(null);
      await refreshSessions();
      reload();
    }
  }

  async function remove(j: JobInfo) {
    setArmed(null);
    try {
      await api(`/api/jobs/${j.id}`, { method: "DELETE" });
      if (editing?.id === j.id) resetForm();
      toast(t("jobs.delete"), "success");
      reload();
    } catch (e) {
      toast(String((e as Error)?.message || e), "error");
    }
  }

  if (loading && !booted) {
    return (
      <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-faint">
        <Spinner />
        {t("panel.loading")}
      </div>
    );
  }

  return (
    // The panel gets a fixed height from its host; the list takes what is left and
    // scrolls inside itself. Without this the list grows unbounded and the "新建任务"
    // form is pushed below the visible area — you cannot reach a button that is off-screen.
    <div className="flex h-full min-h-0 flex-col gap-2.5">
      {error ? (
        <div className="anim-fade flex items-center gap-2 rounded-lg border border-err/40 bg-err-soft px-2 py-1.5 text-[11.5px] text-err">
          <ShieldAlert size={12} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate" title={error}>
            {error}
          </span>
          <button onClick={() => reload()} className={cn(btnPrimary, "h-6 shrink-0 px-1.5 text-[11px]")}>
            {t("panel.retry")}
          </button>
        </div>
      ) : null}

      {jobs.length === 0 && !error ? (
        <EmptyState icon={<Timer size={18} />} text={t(all ? "jobs.empty" : "jobs.emptyCurrent")} />
      ) : null}

      {/* 一把只能看见本项目的 key 会让跨工作区那次请求 403，然后所有请求都退回
          本项目。列表这时是真的空，只是"空"的意思变了，得说明白。 */}
      {!all && jobs.length > 0 ? <div className="px-0.5 text-[10.5px] text-faint">{t("jobs.scopeCurrent")}</div> : null}

      <div className={cn("space-y-1.5", jobs.length > 0 && "min-h-0 flex-1 overflow-y-auto pr-0.5")}>
        {jobs.map((j) => {
          const isOpen = open === j.id;
          const bad = (j.lastResult || "").toLowerCase().startsWith("error");
          const bound = j.sessionID || "";
          // 跨工作区列表里，"别处的任务"要一眼看出来：它跑的是别的目录，而这一列的
          // 开关和"立即运行"都会真的作用到它身上。
          const foreign = all && !!project && !!j.projectID && j.projectID !== project;
          return (
            <div key={j.id} className={cn(panelCls, "anim-fade px-2 py-1.5")}>
              <div className="flex items-center gap-1.5">
                <button
                  onClick={() => void toggleEnabled(j)}
                  title={t("jobs.enabled")}
                  role="switch"
                  aria-checked={j.enabled}
                  className={cn(
                    "relative h-4 w-7 shrink-0 rounded-full border transition-colors",
                    j.enabled ? "border-accent/60 bg-accent-soft" : "border-line bg-sunken",
                  )}
                >
                  <span
                    className={cn(
                      "absolute top-0.5 h-2.5 w-2.5 rounded-full transition-all",
                      j.enabled ? "left-3.5 bg-accent" : "left-0.5 bg-line-strong",
                    )}
                  />
                </button>
                <span className="shrink-0 rounded-md border border-line bg-sunken px-1.5 py-0.5 font-mono text-[10.5px] text-muted">
                  {j.cron}
                </span>
                {j.enabled ? null : <Pill tone="muted">{t("jobs.enabled")}</Pill>}
                <span className="ml-auto flex shrink-0 items-center gap-0.5">
                  <button
                    onClick={() => void runNow(j)}
                    disabled={running === j.id}
                    title={t("jobs.run")}
                    className="rounded p-1 text-faint transition-colors hover:bg-raised hover:text-accent disabled:opacity-40"
                  >
                    {running === j.id ? <Spinner size={11} /> : <Play size={12} />}
                  </button>
                  <button
                    onClick={() => loadJob(j)}
                    title={t("common.edit")}
                    className="rounded p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
                  >
                    <Pencil size={12} />
                  </button>
                  <button
                    onClick={() => setArmed(armed === j.id ? null : j.id)}
                    title={t("jobs.delete")}
                    className={cn(
                      "rounded p-1 transition-colors hover:bg-err-soft hover:text-err",
                      armed === j.id ? "text-err" : "text-faint",
                    )}
                  >
                    <Trash2 size={12} />
                  </button>
                </span>
              </div>

              <div
                onClick={() => setOpen(isOpen ? null : j.id)}
                className="mt-1 flex cursor-pointer items-start gap-1.5 pl-0.5"
              >
                {isOpen ? (
                  <ChevronDown size={11} className="mt-0.5 shrink-0 text-faint" />
                ) : (
                  <ChevronRight size={11} className="mt-0.5 shrink-0 text-faint" />
                )}
                <span className={cn("min-w-0 flex-1 text-[11.5px] leading-snug text-fg", isOpen ? "whitespace-pre-wrap break-words" : "truncate")}>
                  {isOpen ? j.prompt : truncate(j.prompt, 90)}
                </span>
              </div>

              <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 pl-4 font-mono text-[10px] text-faint">
                <span title={`${t("jobs.next")} ${fmtExact(j.nextRun)}`}>
                  {t("jobs.next")} {fmtTime(j.nextRun) || "—"}
                </span>
                <span title={`${t("jobs.last")} ${fmtExact(j.lastRun)}`}>
                  {t("jobs.last")} {fmtTime(j.lastRun) || "—"}
                </span>
                {/* 列表是跨工作区的，所以"这条在哪个目录干活"必须写在行上：两个
                    同名 cron 只有靠这个才分得开，而任务行本身没有别的地方说目录。 */}
                {foreign ? (
                  <span className="text-warn" title={`${t("jobs.workspace")} ${j.workdir || j.projectID || ""}`}>
                    @{j.workdir ? baseName(j.workdir) : (j.projectID || "").replace(/^prj_/, "").slice(0, 8)}
                  </span>
                ) : null}
                {j.model ? <span title={j.model}>{shortRef(j.model)}</span> : null}
                {bound ? (
                  // 任务自己那串的会话：点它进 transcript。执行结果不留在这一栏，要看就
                  // 从这儿回会话里看。
                  <button
                    onClick={() => void openSession(bound)}
                    title={bound}
                    className="cursor-pointer hover:text-accent"
                  >
                    session {truncate(bound, 12)}
                  </button>
                ) : null}
              </div>

              {/* 上次说了什么不进这一栏：一段回答塞进面板只是把会话历史抄成一坨墙，
                  而它本来就能从那行的 session 点回会话里看。只有跑坏了要留一行字。 */}
              {bad ? (
                <div title={j.lastResult} className="mt-1 truncate pl-4 text-[10.5px] leading-snug text-err">
                  {truncate(j.lastResult || "", 90)}
                </div>
              ) : null}

              {armed === j.id ? (
                <div className="anim-rise mt-1.5 flex items-center justify-end gap-1.5 border-t border-line pt-1.5">
                  <button onClick={() => void remove(j)} className={cn(btn, "h-6 bg-err px-2 text-[11.5px] text-accent-fg hover:opacity-90")}>
                    <Trash2 size={10} />
                    {t("common.delete")}
                  </button>
                  <button onClick={() => setArmed(null)} className={cn(btnGhost, "h-6 px-2 text-[11.5px]")}>
                    {t("common.cancel")}
                  </button>
                </div>
              ) : null}
            </div>
          );
        })}
      </div>

      <div className={cn(panelCls, "shrink-0 space-y-2 px-2 py-2")}>
        <div className="flex items-center gap-1.5">
          <Timer size={12} className="text-accent" />
          <span className="text-[11.5px] font-medium text-fg">{editing ? t("common.edit") : t("jobs.new")}</span>
          {/* 列表是跨工作区的，新建却不是：任务落在当前工作区，下次触发就在那个目录里干活。
              不把这一行写出来，"为什么我在这儿建的任务在别的窗口看不到"就要再问一遍。 */}
          {!editing && workdir ? (
            <span className="min-w-0 truncate font-mono text-[10px] text-faint" title={`${t("jobs.workspace")} ${workdir}`}>
              @{baseName(workdir)}
            </span>
          ) : null}
          {editing ? (
            <button onClick={resetForm} className={cn(btnGhost, "ml-auto h-6 px-1.5 text-[11px]")}>
              {t("common.cancel")}
            </button>
          ) : null}
        </div>

        <Field label={t("jobs.cron")}>
          <input
            value={form.cron}
            onChange={(e) => set("cron", e.target.value)}
            placeholder="*/5 * * * *"
            className={cn(inputCls, "font-mono text-[12px]")}
          />
        </Field>

        <Field label={t("jobs.prompt")}>
          <textarea
            rows={4}
            value={form.prompt}
            onChange={(e) => set("prompt", e.target.value)}
            className="w-full resize-y rounded-lg border border-line bg-sunken px-2 py-1.5 text-[12px] leading-relaxed outline-none transition-colors focus:border-accent"
          />
        </Field>

        <Field label={t("jobs.session")}>
          <select
            value={form.sessionID}
            onChange={(e) => set("sessionID", e.target.value)}
            disabled={!!editing}
            className={cn(selectCls, editing && "cursor-not-allowed opacity-50")}
          >
            <option value="">—</option>
            {sessions.map((s) => (
              <option key={s.id} value={s.id}>
                {s.title || t("session.untitled")} · {truncate(s.id, 10)}
              </option>
            ))}
          </select>
        </Field>

        <div className="grid grid-cols-2 gap-2">
          {agents.length ? (
            <Field label={t("composer.agent")}>
              <select
                value={form.agent}
                onChange={(e) => set("agent", e.target.value)}
                disabled={!!editing}
                className={cn(selectCls, editing && "cursor-not-allowed opacity-50")}
              >
                <option value="">—</option>
                {agents.map((a) => (
                  <option key={a.name} value={a.name}>
                    {a.name}
                  </option>
                ))}
              </select>
            </Field>
          ) : null}

          <Field label={t("composer.mode")}>
            <select
              value={form.mode}
              onChange={(e) => set("mode", e.target.value)}
              disabled={!!editing}
              className={cn(selectCls, form.mode === "fullAccess" && "text-err", editing && "cursor-not-allowed opacity-50")}
            >
              <option value="" className="text-fg">—</option>
              {MODES.map((m) => (
                <option key={m} value={m} className={m === "fullAccess" ? "text-err" : "text-fg"}>
                  {t(MODE_KEYS[m])}
                </option>
              ))}
            </select>
          </Field>

          <Field label={t("composer.model")}>
            <select
              value={form.model}
              onChange={(e) => set("model", e.target.value)}
              disabled={!!editing}
              className={cn(selectCls, editing && "cursor-not-allowed opacity-50")}
            >
              <option value="">{t("mode.default")}</option>
              {models.map((m) => (
                <option key={m.ref} value={m.ref}>
                  {m.ref}
                </option>
              ))}
            </select>
          </Field>

          <Field label={t("jobs.catchUp")}>
            <select value={form.catchUp} onChange={(e) => set("catchUp", e.target.value)} className={selectCls}>
              <option value="">{t("mode.default")}</option>
              {CATCH_UP.filter((c) => c !== "").map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
          </Field>

          <Field label={t("jobs.maxMissed")}>
            <input
              type="number"
              min={0}
              value={form.maxMissed}
              onChange={(e) => set("maxMissed", e.target.value)}
              className={cn(inputCls, "font-mono")}
            />
          </Field>
        </div>

        {editing ? (
          <p className="text-[10.5px] leading-relaxed text-faint">{t("jobs.fixedAtCreate")}</p>
        ) : null}

        {formError ? (
          <div className="anim-fade flex items-center gap-1.5 rounded-lg border border-err/40 bg-err-soft px-2 py-1 text-[11px] text-err">
            <ShieldAlert size={11} className="shrink-0" />
            <span className="min-w-0 flex-1 truncate" title={formError}>
              {formError}
            </span>
          </div>
        ) : null}

        <div className="flex justify-end gap-1.5">
          {editing ? (
            <button onClick={resetForm} className={cn(btnGhost, "h-7")}>
              {t("common.cancel")}
            </button>
          ) : null}
          <button onClick={() => void submit()} disabled={saving} className={cn(btnOutline, "h-7 border-accent/50")}>
            {saving ? <Spinner size={11} /> : <Plus size={12} />}
            {editing ? t("jobs.save") : t("jobs.add")}
          </button>
        </div>
      </div>
    </div>
  );
}
