"use client";

import { useMemo, useState } from "react";
import {
  Brain,
  Check,
  ChevronDown,
  ChevronRight,
  Cpu,
  Eye,
  Plus,
  Plug,
  RefreshCw,
  Search,
  ShieldAlert,
  Sparkles,
  Trash2,
  Wrench,
} from "lucide-react";
import { cn, btn, btnGhost, btnOutline, btnPrimary, EmptyState, Field, inputCls, panelCls, Pill, Spinner } from "../ui";
import { api } from "@/lib/api";
import { fmtCost, fmtTokens, prettyJSON, shortRef, truncate } from "@/lib/format";
import { useFetch } from "@/lib/useFetch";
import { useStore } from "@/store/useStore";
import type { McpServerInfo, ModelInfo, SkillInfo, ToolInfo } from "@/lib/types";

/* ---------- 共享骨架 ---------- */

function PanelLoading() {
  const t = useStore((s) => s.t);
  return (
    <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-faint">
      <Spinner />
      {t("panel.loading")}
    </div>
  );
}

function PanelError({ error, onReload }: { error: string; onReload: () => void }) {
  const t = useStore((s) => s.t);
  return (
    <div className="anim-fade flex items-center gap-2 rounded-lg border border-err/40 bg-err-soft px-2 py-1.5 text-[11.5px] text-err">
      <ShieldAlert size={12} className="shrink-0" />
      <span className="min-w-0 flex-1 truncate" title={error}>
        {error}
      </span>
      <button onClick={onReload} className={cn(btnPrimary, "h-6 shrink-0 px-1.5 text-[11px]")}>
        {t("panel.retry")}
      </button>
    </div>
  );
}

function FilterBox({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <div className="relative">
      <Search size={11} className="pointer-events-none absolute left-2 top-1/2 -translate-y-1/2 text-faint" />
      <input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        className={cn(inputCls, "h-7 pl-6 text-[12px]")}
      />
    </div>
  );
}

function Chev({ open }: { open: boolean }) {
  return open ? (
    <ChevronDown size={12} className="shrink-0 text-faint" />
  ) : (
    <ChevronRight size={12} className="shrink-0 text-faint" />
  );
}

/* ---------- 模型 ---------- */

interface ModelGroup {
  provider: string;
  list: ModelInfo[];
}

function providerOf(m: ModelInfo): string {
  const i = m.ref.indexOf("/");
  if (i > 0) return m.ref.slice(0, i);
  return m.provider || "other";
}

export function ModelsPanel() {
  const t = useStore((s) => s.t);
  const current = useStore((s) => s.current);
  const currentID = useStore((s) => s.currentID);
  const drafting = useStore((s) => s.drafting);
  const draft = useStore((s) => s.draft);
  const patchDraft = useStore((s) => s.patchDraft);
  const configModel = useStore((s) => s.configModel);
  const patchSession = useStore((s) => s.patchSession);
  const toast = useStore((s) => s.toast);
  const refreshModels = useStore((s) => s.refreshModels);

  // 会话没单独选模型时它跟随服务默认，所以"在用"的是解析出来的那一个，不是 current.model 字面值。
  // 草稿期认的是 draft 选中的那个：输入框那颗芯片显示的就是它，两处得说同一件事。
  const activeRef = current?.model || (drafting ? draft.model : "") || configModel || "";
  // 选一颗模型要有地方落：真会话走 PATCH，草稿写本地 draft。两条都没有时这里没有可
  // 选的会话，按钮就不该出现。草稿期是点「新建会话」之后最常见的状态 —— 输入框因为
  // 没配模型把发送拦下来、直接把这里打开，那一刻 currentID 还是 null，只认 currentID
  // 就等于把人送到了唯一能解决问题的页面上却不给那个按钮。
  const selectable = !!currentID || drafting;

  const { data, error, loading, reload } = useFetch<{ models: ModelInfo[] }>("/api/models");
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [form, setForm] = useState({ provider: "", baseURL: "", apiKey: "", model: "" });
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState("");
  const [armed, setArmed] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);

  const groups = useMemo<ModelGroup[]>(() => {
    const q = query.trim().toLowerCase();
    const list = (data?.models || []).filter(
      (m) => !q || m.ref.toLowerCase().includes(q) || (m.name || "").toLowerCase().includes(q),
    );
    const map = new Map<string, ModelInfo[]>();
    for (const m of list) {
      const key = providerOf(m);
      const cur = map.get(key);
      if (cur) cur.push(m);
      else map.set(key, [m]);
    }
    return [...map.entries()].sort((a, b) => a[0].localeCompare(b[0])).map(([provider, list2]) => ({ provider, list: list2 }));
  }, [data, query]);

  function setDefault(ref: string) {
    // 草稿期没有会话可 PATCH，改的是 draft 的模型，落库那一刻跟着 POST 一起带上去
    if (currentID) void patchSession(currentID, { model: ref });
    else if (drafting) patchDraft({ model: ref });
    else return;
    toast(`${t("composer.model")} · ${shortRef(ref)}`, "success");
  }

  function setField(key: keyof typeof form, value: string) {
    setForm((f) => ({ ...f, [key]: value }));
  }

  // 增删都回服务端此刻的 catalog；写盘成功但没热更新时答案带 reloadError，那是"重启后生效"而不是失败。
  async function submit() {
    const provider = form.provider.trim().toLowerCase();
    const baseURL = form.baseURL.trim();
    const model = form.model.trim();
    if (!provider || !baseURL || !model) {
      setFormError(t("common.error"));
      return;
    }
    setFormError("");
    setSaving(true);
    try {
      const res = await api<{ reloadError?: string }>("/api/models", {
        method: "POST",
        body: { provider, baseURL, apiKey: form.apiKey.trim(), model },
      });
      setAdding(false);
      setForm({ provider: "", baseURL: "", apiKey: "", model: "" });
      toast(res?.reloadError || t("models.added"), res?.reloadError ? "error" : "success");
      reload();
      void refreshModels();
    } catch (e) {
      setFormError(String((e as Error)?.message || e));
    } finally {
      setSaving(false);
    }
  }

  async function remove(ref: string) {
    setArmed(null);
    setDeleting(ref);
    try {
      const res = await api<{ reloadError?: string; warning?: string }>(`/api/models?ref=${encodeURIComponent(ref)}`, { method: "DELETE" });
      // 删除成功但 .jsonc 里还有同一份时，答案带 warning：那是"下次加载会回来"，不是失败。
      toast(res?.warning || res?.reloadError || t("models.deleted"),
        res?.reloadError ? "error" : res?.warning ? "info" : "success");
      reload();
      void refreshModels();
    } catch (e) {
      // 409 的原文说明这条模型其实来自哪个文件，换成自己的话就把诊断丢掉了。
      toast(String((e as Error)?.message || e), "error");
    } finally {
      setDeleting(null);
    }
  }

  if (loading && !data) return <PanelLoading />;

  return (
    <div className="space-y-2">
      {error ? <PanelError error={error} onReload={() => reload()} /> : null}
      <div className="flex items-center gap-1.5">
        <div className="min-w-0 flex-1">
          <FilterBox value={query} onChange={setQuery} placeholder={t("panel.filter")} />
        </div>
        <button
          onClick={() => {
            setAdding(!adding);
            setFormError("");
          }}
          className={cn(
            btn,
            "h-7 shrink-0 px-2 text-[11.5px]",
            adding
              ? "border-accent/60 bg-accent-soft text-accent"
              : "border-line bg-surface text-accent hover:border-line-strong hover:bg-raised",
          )}
        >
          <Plus size={12} />
          {t("models.new")}
        </button>
      </div>

      {adding ? (
        <div className={cn(panelCls, "anim-rise space-y-2 px-2 py-2")}>
          <div className="grid grid-cols-2 gap-2">
            <Field label={t("models.provider")}>
              <input
                value={form.provider}
                onChange={(e) => setField("provider", e.target.value)}
                placeholder="deepseek"
                className={cn(inputCls, "font-mono")}
              />
            </Field>
            <Field label={t("models.modelID")}>
              <input
                value={form.model}
                onChange={(e) => setField("model", e.target.value)}
                placeholder="deepseek-chat"
                className={cn(inputCls, "font-mono")}
              />
            </Field>
          </div>
          <Field label={t("models.baseURL")}>
            <input
              value={form.baseURL}
              onChange={(e) => setField("baseURL", e.target.value)}
              placeholder="https://api.deepseek.com/v1"
              className={cn(inputCls, "font-mono")}
            />
          </Field>
          <Field label={t("models.apiKey")} hint={t("models.optional")}>
            <input
              type="password"
              value={form.apiKey}
              onChange={(e) => setField("apiKey", e.target.value)}
              autoComplete="off"
              className={cn(inputCls, "font-mono")}
            />
          </Field>

          <p className="text-[10.5px] leading-relaxed text-faint">{t("models.globalHint")}</p>

          {formError ? (
            <div className="anim-fade flex items-start gap-1.5 rounded-lg border border-err/40 bg-err-soft px-2 py-1 text-[11px] text-err">
              <ShieldAlert size={11} className="mt-0.5 shrink-0" />
              <span className="min-w-0 flex-1 break-words" title={formError}>
                {formError}
              </span>
            </div>
          ) : null}

          <div className="flex justify-end gap-1.5">
            <button
              onClick={() => {
                setAdding(false);
                setFormError("");
              }}
              className={cn(btnGhost, "h-7")}
            >
              {t("common.cancel")}
            </button>
            <button onClick={() => void submit()} disabled={saving} className={cn(btnOutline, "h-7 border-accent/50")}>
              {saving ? <Spinner size={11} /> : <Plus size={12} />}
              {t("models.add")}
            </button>
          </div>
        </div>
      ) : null}

      {!error && !loading && groups.length === 0 ? (
        <EmptyState icon={<Cpu size={18} />} text={t("panel.empty")} />
      ) : null}

      {groups.map((g) => (
        <div key={g.provider} className="space-y-1">
          <div className="flex items-center gap-1.5 px-0.5 pt-1 text-[10px] font-medium uppercase tracking-wider text-faint">
            <span className="min-w-0 truncate">{g.provider}</span>
            <span className="ml-auto shrink-0 font-mono">{g.list.length}</span>
          </div>
          {g.list.map((m) => {
            const isOpen = open === m.ref;
            const inUse = !!activeRef && m.ref === activeRef;
            return (
              <div
                key={m.ref}
                onClick={() => setOpen(isOpen ? null : m.ref)}
                className={cn(
                  "anim-fade cursor-pointer rounded-lg border px-2 py-1.5 transition-colors",
                  inUse
                    ? "border-ok/45 bg-ok/10"
                    : isOpen
                      ? "border-line-strong bg-raised"
                      : "border-line bg-surface hover:border-line-strong",
                )}
              >
                <div className="flex items-center gap-1.5">
                  <Chev open={isOpen} />
                  <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-fg" title={m.ref}>
                    {shortRef(m.ref)}
                  </span>
                  {m.reasoning ? (
                    <Pill tone="accent">
                      <Brain size={9} />
                      {t("models.reasoning")}
                    </Pill>
                  ) : null}
                  {m.vision ? (
                    <Pill tone="muted">
                      <Eye size={9} />
                      {t("models.vision")}
                    </Pill>
                  ) : null}
                </div>

                <div className="mt-1 flex items-center gap-2 pl-4 font-mono text-[10.5px] text-faint">
                  <span title={t("models.context")}>↑{fmtTokens(m.context)}</span>
                  <span title={t("models.maxOutput")}>↓{fmtTokens(m.output)}</span>
                  {m.free ? (
                    <Pill tone="ok">{t("models.free")}</Pill>
                  ) : (
                    <span title={`${t("models.inCost")} / ${t("models.outCost")}`}>
                      {fmtCost(m.inputCost)}/{fmtCost(m.outputCost)}
                    </span>
                  )}
                  <span className="ml-auto flex shrink-0 items-center gap-0.5">
                    {selectable ? (
                      inUse ? (
                        <span
                          title={t("models.inUseHint")}
                          className={cn(btn, "h-5 border-ok/45 bg-surface px-1.5 text-[10px] text-ok")}
                        >
                          <Check size={10} />
                          {t("models.inUse")}
                        </span>
                      ) : (
                        <button
                          onClick={(e) => {
                            e.stopPropagation();
                            setDefault(m.ref);
                          }}
                          className={cn(
                            btn,
                            "h-5 border-line bg-surface px-1.5 text-[10px] text-accent transition-colors hover:border-line-strong hover:bg-raised",
                          )}
                        >
                          {t("models.setDefault")}
                        </button>
                      )
                    ) : null}
                    <button
                      onClick={(e) => {
                        e.stopPropagation();
                        setArmed(armed === m.ref ? null : m.ref);
                      }}
                      title={t("models.deleteHint")}
                      disabled={deleting === m.ref}
                      className={cn(
                        "rounded p-1 transition-colors hover:bg-err-soft hover:text-err disabled:opacity-40",
                        armed === m.ref ? "text-err" : "text-faint",
                      )}
                    >
                      {deleting === m.ref ? <Spinner size={11} /> : <Trash2 size={12} />}
                    </button>
                  </span>
                </div>

                {armed === m.ref ? (
                  <div
                    className="anim-rise mt-1.5 flex items-center justify-end gap-1.5 border-t border-line pt-1.5"
                    onClick={(e) => e.stopPropagation()}
                  >
                    <button onClick={() => void remove(m.ref)} className={cn(btn, "h-6 bg-err px-2 text-[11.5px] text-accent-fg hover:opacity-90")}>
                      <Trash2 size={10} />
                      {t("common.delete")}
                    </button>
                    <button onClick={() => setArmed(null)} className={cn(btnGhost, "h-6 px-2 text-[11.5px]")}>
                      {t("common.cancel")}
                    </button>
                  </div>
                ) : null}

                {isOpen ? (
                  <dl className="mt-1.5 grid grid-cols-[auto_1fr] gap-x-2 gap-y-0.5 border-t border-line pt-1.5 text-[10.5px]">
                    <dt className="text-faint">{t("models.ref")}</dt>
                    <dd className="min-w-0 break-all font-mono text-muted">{m.ref}</dd>
                    <dt className="text-faint">{t("models.context")}</dt>
                    <dd className="font-mono text-muted">{m.context}</dd>
                    <dt className="text-faint">{t("models.maxOutput")}</dt>
                    <dd className="font-mono text-muted">{m.output ?? "—"}</dd>
                    <dt className="text-faint">{t("models.inCost")}</dt>
                    <dd className="font-mono text-muted">{m.free ? t("models.free") : fmtCost(m.inputCost)}</dd>
                    <dt className="text-faint">{t("models.outCost")}</dt>
                    <dd className="font-mono text-muted">{m.free ? t("models.free") : fmtCost(m.outputCost)}</dd>
                  </dl>
                ) : null}
              </div>
            );
          })}
        </div>
      ))}
    </div>
  );
}

/* ---------- Skills ---------- */

interface SkillEntry extends SkillInfo {
  path?: string;
  dir?: string;
  builtin?: boolean;
  metadata?: Record<string, string>;
}

export function SkillsPanel() {
  const t = useStore((s) => s.t);
  const { data, error, loading, reload } = useFetch<{ skills: SkillEntry[] }>("/api/skills");
  const [query, setQuery] = useState("");

  const list = useMemo(() => {
    const q = query.trim().toLowerCase();
    // 筛 id 是因为 @ 用的是 id：一个人照着面板上那串字符打字，筛出来的就该是它
    return (data?.skills || []).filter(
      (s) =>
        !q ||
        (s.id || "").toLowerCase().includes(q) ||
        s.name.toLowerCase().includes(q) ||
        (s.description || "").toLowerCase().includes(q),
    );
  }, [data, query]);

  if (loading && !data) return <PanelLoading />;

  return (
    <div className="space-y-2">
      {error ? <PanelError error={error} onReload={() => reload()} /> : null}
      <div className="flex items-center gap-1.5">
        <div className="min-w-0 flex-1">
          <FilterBox value={query} onChange={setQuery} placeholder={t("panel.filter")} />
        </div>
        {/* 服务端在收到这个请求时才去读盘，所以刚装好的技能点一下就在这里出现，不用重启。 */}
        <button onClick={() => void reload()} className={cn(btnGhost, "h-7 shrink-0 px-2 text-[11.5px]")}>
          <RefreshCw size={12} className={loading ? "animate-spin" : undefined} />
          {t("files.refresh")}
        </button>
      </div>

      <p className="text-[11px] leading-snug text-faint">{t("composer.mentionHint")}</p>

      {!error && !loading && list.length === 0 ? (
        <EmptyState icon={<Sparkles size={18} />} text={t("panel.empty")} />
      ) : null}

      <div className="space-y-1">
        {list.map((s) => {
          const id = s.id || s.name;
          return (
            <div key={`${id}-${s.name}`} className="anim-fade rounded-lg border border-line bg-surface px-2 py-1.5 transition-colors hover:border-line-strong">
              <div className="flex items-start gap-1.5">
                <Sparkles size={12} className="mt-0.5 shrink-0 text-accent" />
                <span className="min-w-0 flex-1 truncate text-[12.5px] font-medium text-fg">{s.name}</span>
                {/* @ 后面打的是这一串：由路径决定、大小写敏感，和显示名可以不一样 */}
                <Pill tone="accent" className="mt-[-1px] shrink-0">{`@${id}`}</Pill>
                {s.builtin ? <Pill className="mt-[-1px] shrink-0">{t("panel.skills.builtin")}</Pill> : null}
              </div>
              {s.description ? <p className="mt-0.5 pl-4 text-[11.5px] leading-snug text-muted">{s.description}</p> : null}
              {s.path ? (
                <p className="mt-0.5 truncate pl-4 font-mono text-[10px] text-faint" title={s.path}>
                  {s.path}
                </p>
              ) : null}
            </div>
          );
        })}
      </div>
    </div>
  );
}

/* ---------- 工具 ---------- */

const SCHEMA_MAX = 4000;

export function ToolsPanel() {
  const t = useStore((s) => s.t);
  const { data, error, loading, reload } = useFetch<{ tools: ToolInfo[] }>("/api/tools");
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState<string | null>(null);

  const list = useMemo(() => {
    const q = query.trim().toLowerCase();
    return (data?.tools || []).filter((x) => !q || x.name.toLowerCase().includes(q) || (x.description || "").toLowerCase().includes(q));
  }, [data, query]);

  if (loading && !data) return <PanelLoading />;

  return (
    <div className="space-y-2">
      {error ? <PanelError error={error} onReload={() => reload()} /> : null}
      <FilterBox value={query} onChange={setQuery} placeholder={t("panel.filter")} />

      {!error && !loading && list.length === 0 ? (
        <EmptyState icon={<Wrench size={18} />} text={t("panel.empty")} />
      ) : null}

      <div className="space-y-1">
        {list.map((x) => {
          const isOpen = open === x.name;
          return (
            <div
              key={x.name}
              onClick={() => setOpen(isOpen ? null : x.name)}
              className={cn(
                "anim-fade cursor-pointer rounded-lg border px-2 py-1.5 transition-colors",
                isOpen ? "border-line-strong bg-raised" : "border-line bg-surface hover:border-line-strong",
              )}
            >
              <div className="flex items-center gap-1.5">
                <Chev open={isOpen} />
                <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-fg" title={x.name}>
                  {x.name}
                </span>
                {x.mutating ? (
                  <Pill tone="warn">{t("tools.mutating")}</Pill>
                ) : null}
              </div>
              {x.description ? (
                <p className="mt-0.5 truncate pl-4 text-[11px] text-muted" title={x.description}>
                  {x.description}
                </p>
              ) : null}
              {isOpen ? (
                <pre className="anim-fade mt-1.5 max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-md border border-line bg-sunken p-2 font-mono text-[10.5px] leading-relaxed text-muted">
                  {truncate(prettyJSON(x.schema), SCHEMA_MAX)}
                </pre>
              ) : null}
            </div>
          );
        })}
      </div>
    </div>
  );
}

/* ---------- MCP ---------- */

interface McpEntry extends McpServerInfo {
  type?: string;
  tools?: number;
}

export function McpPanel() {
  const t = useStore((s) => s.t);
  const { data, error, loading, reload } = useFetch<{ servers: McpEntry[] }>("/api/mcp");
  const servers = data?.servers || [];

  if (loading && !data) return <PanelLoading />;

  return (
    <div className="space-y-2">
      {error ? <PanelError error={error} onReload={() => reload()} /> : null}

      <div className="flex items-center gap-2 px-0.5 text-[10px] font-medium uppercase tracking-wider text-faint">
        <span className="flex-1">{t("mcp.name")}</span>
        <span className="w-24 text-center">{t("mcp.status")}</span>
        <span className="w-14 text-right">{t("mcp.tools")}</span>
      </div>

      {!error && !loading && servers.length === 0 ? (
        <EmptyState icon={<Plug size={18} />} text={t("panel.empty")} />
      ) : null}

      <div className="space-y-1">
        {servers.map((s, i) => {
          const name = typeof s.name === "string" ? s.name : "";
          const type = typeof s.type === "string" ? s.type : "";
          const count = typeof s.tools === "number" ? s.tools : 0;
          return (
            <div key={`${name}-${i}`} className="anim-fade flex items-center gap-2 rounded-lg border border-line bg-surface px-2 py-1.5">
              <Plug size={12} className="shrink-0 text-accent" />
              <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-fg" title={name}>
                {name}
              </span>
              <span className="w-24 text-center">
                {type ? <Pill tone="muted">{type}</Pill> : <span className="text-[11px] text-faint">—</span>}
              </span>
              <span className="w-14 text-right font-mono text-[11px] text-muted">{count}</span>
            </div>
          );
        })}
      </div>

      <div className="rounded-lg border border-line bg-sunken px-2 py-1.5 font-mono text-[10.5px] leading-relaxed text-faint">
        {t("mcp.hint")}
      </div>
    </div>
  );
}
