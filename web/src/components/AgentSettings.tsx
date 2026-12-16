"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { RefreshCw, Save } from "lucide-react";
import { api } from "@/lib/api";
import type { Key } from "@/lib/i18n";
import { useFetch } from "@/lib/useFetch";
import { btn, btnGhost, cn, inputCls, panelCls, Pill } from "./ui";
import { useStore } from "@/store/useStore";

// The settings page edits agent parameters through the same global JSON config the
// CLI writes. Empty controls mean "fall back to the built-in agent", which is what
// the server's full-snapshot PATCH understands.

interface RawAgent {
  name?: string;
  description?: string;
  mode?: string;
  model?: string;
  prompt?: string;
  tools?: string[];
  disableTools?: string[];
  temperature?: number | null;
  steps?: number;
  maxToolCalls?: number;
  reasoningEffort?: string;
  subagentDepth?: number;
  verification?: boolean | null;
  review?: boolean | null;
  progressGuard?: boolean | null;
  runtime?: string;
  // Set when this agent comes from an agents/*.md file: the panel shows the
  // path and refuses the form, because the file wins every config reload.
  file?: string;
}

interface AgentsResponse {
  agents?: Record<string, RawAgent> | RawAgent[];
  default?: string;
}

interface AgentRow {
  name: string;
  agent: RawAgent;
}

type Gate = "inherit" | "on" | "off";

interface Form {
  name: string;
  description: string;
  mode: string;
  model: string;
  prompt: string;
  tools: string;
  disableTools: string;
  temperature: string;
  steps: string;
  maxToolCalls: string;
  reasoningEffort: string;
  subagentDepth: string;
  verification: Gate;
  review: Gate;
  progressGuard: Gate;
  runtime: string;
}

const EFFORT_VALUES = ["", "off", "minimal", "low", "medium", "high"] as const;

function toRows(raw: AgentsResponse["agents"]): AgentRow[] {
  const entries: [string, RawAgent][] = Array.isArray(raw)
    ? raw.map((a) => [String(a.name || ""), a])
    : Object.entries(raw || {});
  return entries
    .filter(([name, a]) => name !== "" && a.mode !== "internal")
    .map(([name, agent]) => ({ name, agent }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

function gateOf(value: boolean | null | undefined): Gate {
  if (value === true) return "on";
  if (value === false) return "off";
  return "inherit";
}

function formOf(row: AgentRow): Form {
  const a = row.agent;
  return {
    name: row.name,
    description: a.description ?? "",
    mode: a.mode === "subagent" ? "subagent" : "primary",
    model: a.model ?? "",
    prompt: a.prompt ?? "",
    tools: (a.tools ?? []).join(", "),
    disableTools: (a.disableTools ?? []).join(", "),
    temperature: typeof a.temperature === "number" ? String(a.temperature) : "",
    steps: a.steps ? String(a.steps) : "",
    maxToolCalls: a.maxToolCalls ? String(a.maxToolCalls) : "",
    reasoningEffort: a.reasoningEffort ?? "",
    subagentDepth: typeof a.subagentDepth === "number" ? String(a.subagentDepth) : "",
    verification: gateOf(a.verification),
    review: gateOf(a.review),
    progressGuard: gateOf(a.progressGuard),
    runtime: a.runtime ?? "",
  };
}

function splitList(raw: string): string[] {
  return raw
    .split(/[,，\n]/)
    .map((v) => v.trim())
    .filter(Boolean);
}

function numberOrNull(raw: string, min: number): number | null | undefined {
  const value = raw.trim();
  if (value === "") return null;
  const n = Number(value);
  if (!Number.isFinite(n) || n < min) return undefined;
  return n;
}

export function AgentSettings({ toast }: { toast: (msg: string, tone?: "success" | "error" | "info") => void }) {
  const t = useStore((s) => s.t);
  const models = useStore((s) => s.models);
  const { data, loading, reload } = useFetch<AgentsResponse>("/api/agents");
  const rows = useMemo(() => toRows(data?.agents), [data]);
  const [selected, setSelected] = useState("");
  const [form, setForm] = useState<Form | null>(null);
  const [base, setBase] = useState<Form | null>(null);
  const [saving, setSaving] = useState(false);
  const [path, setPath] = useState("");
  // Unsaved edits, keyed by agent name. Switching agents stashes the form being
  // left instead of dropping it, so several agents can be edited in one sitting
  // and saved one by one; the dot in the dropdown marks agents holding a draft.
  const [drafts, setDrafts] = useState<Record<string, Form>>({});
  const draftsRef = useRef(drafts);
  draftsRef.current = drafts;

  useEffect(() => {
    if (rows.length === 0) {
      setSelected("");
      setForm(null);
      setBase(null);
      return;
    }
    if (!rows.some((r) => r.name === selected)) setSelected(rows[0].name);
  }, [rows, selected]);

  useEffect(() => {
    const row = rows.find((r) => r.name === selected);
    const fresh = row ? formOf(row) : null;
    // A draft left by an earlier visit wins over the server copy: it holds the
    // edits the user made before switching away.
    setForm(draftsRef.current[selected] ?? fresh);
    setBase(fresh ? { ...fresh } : null);
  }, [rows, selected]);

  // A draft whose edits were all reverted — by hand or by a save — is not a
  // draft any more; drop it so the dropdown dot goes away.
  useEffect(() => {
    if (!form || !base || JSON.stringify(form) !== JSON.stringify(base)) return;
    setDrafts((d) => {
      if (!(form.name in d)) return d;
      const next = { ...d };
      delete next[form.name];
      return next;
    });
  }, [form, base]);

  const pickable = useMemo(() => models.filter((m) => m.ref && !m.hidden), [models]);
  // A file-defined agent cannot be edited here: its md re-reads at every load
  // and would quietly undo whatever the panel saved. Show the path instead.
  const selectedFile = rows.find((r) => r.name === selected)?.agent.file || "";
  const dirty = !!(form && base && JSON.stringify(form) !== JSON.stringify(base));
  const patch = (v: Partial<Form>) => setForm((f) => (f ? { ...f, ...v } : f));

  // Switching agents keeps the edits of the one being left as its draft, so the
  // user can move between agents and save them one at a time.
  const selectAgent = (name: string) => {
    if (name === selected) return;
    if (form && base && JSON.stringify(form) !== JSON.stringify(base)) {
      setDrafts((d) => ({ ...d, [selected]: form }));
    }
    setSelected(name);
  };

  const save = async () => {
    if (!form || !base) return;
    // Send only what changed. The server treats a missing key as "leave it alone"
    // and a null as "clear it", so saving an untouched built-in prompt does not
    // freeze it into the user's config file.
    const body: Record<string, unknown> = { name: form.name };
    const stringField = (field: keyof Form, key: string) => {
      if (form[field] !== base[field]) body[key] = String(form[field]).trim() || null;
    };
    const numberField = (field: keyof Form, key: string, min: number, max?: number): boolean => {
      if (form[field] === base[field]) return true;
      const n = numberOrNull(String(form[field]), min);
      if (n === undefined || (max !== undefined && n !== null && n > max)) return false;
      body[key] = n;
      return true;
    };

    stringField("description", "description");
    stringField("model", "model");
    stringField("prompt", "prompt");
    stringField("runtime", "runtime");
    stringField("reasoningEffort", "reasoningEffort");
    if (form.mode !== base.mode) body.mode = form.mode;
    if (form.tools !== base.tools) body.tools = splitList(form.tools);
    if (form.disableTools !== base.disableTools) body.disableTools = splitList(form.disableTools);
    if (form.verification !== base.verification) {
      body.verification = form.verification === "inherit" ? null : form.verification === "on";
    }
    if (form.review !== base.review) {
      body.review = form.review === "inherit" ? null : form.review === "on";
    }
    if (form.progressGuard !== base.progressGuard) {
      body.progressGuard = form.progressGuard === "inherit" ? null : form.progressGuard === "on";
    }
    if (
      !numberField("temperature", "temperature", 0, 2) ||
      !numberField("steps", "steps", 0) ||
      !numberField("maxToolCalls", "maxToolCalls", 0) ||
      !numberField("subagentDepth", "subagentDepth", -1)
    ) {
      toast(t("settings.agentSaveFailed"), "error");
      return;
    }
    if (Object.keys(body).length === 1) {
      toast(t("settings.agentSaved"), "success");
      return;
    }

    setSaving(true);
    try {
      const res = await api<{ path?: string; reloadError?: string }>("/api/agents", {
        method: "PATCH",
        body,
      });
      setPath(res.path || "");
      setDrafts((d) => {
        if (!(form.name in d)) return d;
        const next = { ...d };
        delete next[form.name];
        return next;
      });
      toast(res.reloadError || t("settings.agentSaved"), res.reloadError ? "error" : "success");
      await reload();
    } catch (e) {
      toast(`${t("settings.agentSaveFailed")}: ${e instanceof Error ? e.message : String(e)}`, "error");
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="space-y-1.5">
      <div className="flex items-center gap-1.5">
        <span className="flex-1 text-[11px] font-medium uppercase tracking-wider text-faint">
          {t("settings.agentConfig")}
        </span>
        <button onClick={() => void reload()} className={cn(btnGhost, "px-1.5")} title={t("settings.agentReload")}>
          <RefreshCw size={12} className={loading ? "anim-spin" : undefined} />
        </button>
      </div>
      <p className="text-[11px] leading-relaxed text-faint">{t("settings.agentConfigHint")}</p>

      <div className={cn(panelCls, "space-y-2.5 p-2.5")}>
        {loading && rows.length === 0 ? (
          <div className="py-3 text-center text-[11.5px] text-faint">{t("settings.agentLoading")}</div>
        ) : rows.length === 0 ? (
          <div className="py-3 text-center text-[11.5px] text-faint">{t("settings.agentNoAgents")}</div>
        ) : (
          <>
            <Labeled label={t("settings.agentSelect")}>
              <select
                value={selected}
                onChange={(e) => selectAgent(e.target.value)}
                className={cn(inputCls, "font-mono")}
              >
                {rows.map((r) => (
                  <option key={r.name} value={r.name}>
                    {r.name}
                    {drafts[r.name] ? " •" : ""}
                  </option>
                ))}
              </select>
            </Labeled>

            {selectedFile ? (
              <div className="rounded-lg border border-line bg-sunken px-2.5 py-2 text-[11.5px] leading-relaxed text-muted">
                {t("settings.agentFileDefined")}
                <div className="mt-1 break-all font-mono text-[10.5px] text-faint">{selectedFile}</div>
              </div>
            ) : form ? (
              <>
                <div className="grid grid-cols-2 gap-2">
                  <Labeled label={t("settings.agentMode")}>
                    <select
                      value={form.mode}
                      onChange={(e) => patch({ mode: e.target.value })}
                      className={inputCls}
                    >
                      <option value="primary">{t("settings.agentModePrimary")}</option>
                      <option value="subagent">{t("settings.agentModeSubagent")}</option>
                    </select>
                  </Labeled>
                  <Labeled label={t("settings.agentModel")}>
                    <select
                      value={form.model}
                      onChange={(e) => patch({ model: e.target.value })}
                      className={inputCls}
                    >
                      <option value="">{t("settings.agentModelDefault")}</option>
                      {pickable.map((m) => (
                        <option key={m.ref} value={m.ref}>
                          {m.name || m.ref}
                        </option>
                      ))}
                    </select>
                  </Labeled>
                </div>

                <Labeled label={t("settings.agentDescription")} hint={t("settings.agentDescriptionHint")}>
                  <input
                    value={form.description}
                    onChange={(e) => patch({ description: e.target.value })}
                    className={inputCls}
                    spellCheck={false}
                  />
                </Labeled>

                <div className="grid grid-cols-3 gap-2">
                  <Labeled label={t("settings.agentTemperature")} hint={t("settings.agentTemperatureHint")}>
                    <input
                      value={form.temperature}
                      onChange={(e) => patch({ temperature: e.target.value })}
                      inputMode="decimal"
                      placeholder="—"
                      className={cn(inputCls, "font-mono")}
                    />
                  </Labeled>
                  <Labeled label={t("settings.agentSteps")} hint={t("settings.agentStepsHint")}>
                    <input
                      value={form.steps}
                      onChange={(e) => patch({ steps: e.target.value })}
                      inputMode="numeric"
                      placeholder="0"
                      className={cn(inputCls, "font-mono")}
                    />
                  </Labeled>
                  <Labeled label={t("settings.agentMaxToolCalls")} hint={t("settings.agentMaxToolCallsHint")}>
                    <input
                      value={form.maxToolCalls}
                      onChange={(e) => patch({ maxToolCalls: e.target.value })}
                      inputMode="numeric"
                      placeholder="0"
                      className={cn(inputCls, "font-mono")}
                    />
                  </Labeled>
                </div>

                <div className="grid grid-cols-2 gap-2">
                  <Labeled label={t("settings.agentReasoning")}>
                    <select
                      value={form.reasoningEffort}
                      onChange={(e) => patch({ reasoningEffort: e.target.value })}
                      className={inputCls}
                    >
                      {EFFORT_VALUES.map((v) => (
                        <option key={v || "default"} value={v}>
                          {t(`models.effort.${v || "default"}` as Key)}
                        </option>
                      ))}
                    </select>
                  </Labeled>
                  <Labeled label={t("settings.agentSubagentDepth")} hint={t("settings.agentSubagentDepthHint")}>
                    <input
                      value={form.subagentDepth}
                      onChange={(e) => patch({ subagentDepth: e.target.value })}
                      inputMode="numeric"
                      placeholder="—"
                      className={cn(inputCls, "font-mono")}
                    />
                  </Labeled>
                </div>

                <div className="grid grid-cols-2 gap-2">
                  <Labeled label={t("settings.agentVerification")}>
                    <select
                      value={form.verification}
                      onChange={(e) => patch({ verification: e.target.value as Gate })}
                      className={inputCls}
                    >
                      <option value="inherit">{t("settings.agentGateInherit")}</option>
                      <option value="on">{t("settings.on")}</option>
                      <option value="off">{t("settings.off")}</option>
                    </select>
                  </Labeled>
                  <Labeled label={t("settings.agentReview")}>
                    <select
                      value={form.review}
                      onChange={(e) => patch({ review: e.target.value as Gate })}
                      className={inputCls}
                    >
                      <option value="inherit">{t("settings.agentGateInherit")}</option>
                      <option value="on">{t("settings.on")}</option>
                      <option value="off">{t("settings.off")}</option>
                    </select>
                  </Labeled>
                </div>

                <Labeled label={t("settings.agentProgressGuard")} hint={t("settings.agentProgressGuardHint")}>
                  <select
                    value={form.progressGuard}
                    onChange={(e) => patch({ progressGuard: e.target.value as Gate })}
                    className={inputCls}
                  >
                    <option value="inherit">{t("settings.agentGateInherit")}</option>
                    <option value="on">{t("settings.on")}</option>
                    <option value="off">{t("settings.off")}</option>
                  </select>
                </Labeled>

                <Labeled label={t("settings.agentRuntime")} hint={t("settings.agentRuntimeHint")}>
                  <input
                    value={form.runtime}
                    onChange={(e) => patch({ runtime: e.target.value })}
                    placeholder="—"
                    className={cn(inputCls, "font-mono")}
                    spellCheck={false}
                  />
                </Labeled>

                <div className="grid grid-cols-2 gap-2">
                  <Labeled label={t("settings.agentTools")} hint={t("settings.agentToolsHint")}>
                    <input
                      value={form.tools}
                      onChange={(e) => patch({ tools: e.target.value })}
                      placeholder="read, grep, shell…"
                      className={cn(inputCls, "font-mono")}
                      spellCheck={false}
                    />
                  </Labeled>
                  <Labeled label={t("settings.agentDisableTools")} hint={t("settings.agentDisableToolsHint")}>
                    <input
                      value={form.disableTools}
                      onChange={(e) => patch({ disableTools: e.target.value })}
                      placeholder="subagent, browser…"
                      className={cn(inputCls, "font-mono")}
                      spellCheck={false}
                    />
                  </Labeled>
                </div>

                <Labeled label={t("settings.agentPrompt")} hint={t("settings.agentPromptHint")}>
                  <textarea
                    value={form.prompt}
                    onChange={(e) => patch({ prompt: e.target.value })}
                    rows={6}
                    spellCheck={false}
                    className="w-full resize-y rounded-lg border border-line bg-sunken px-2.5 py-2 font-mono text-[11.5px] leading-relaxed text-fg outline-none transition-colors placeholder:text-faint focus:border-accent"
                  />
                </Labeled>

                <div className="flex items-center gap-2">
                  {path ? (
                    <span className="min-w-0 flex-1 truncate font-mono text-[10.5px] text-faint" title={path}>
                      {t("settings.agentFile")} {path}
                    </span>
                  ) : null}
                  {dirty ? (
                    <Pill tone="err" className="shrink-0">
                      {t("settings.agentUnsaved")}
                    </Pill>
                  ) : null}
                  <button
                    onClick={() => void save()}
                    disabled={saving}
                    className={cn(btn, "ml-auto border border-line bg-accent-soft text-accent hover:bg-accent hover:text-accent-fg")}
                  >
                    <Save size={12} />
                    {saving ? t("settings.agentSaving") : t("settings.agentSave")}
                  </button>
                </div>
              </>
            ) : null}
          </>
        )}
      </div>
    </div>
  );
}

function Labeled({
  label,
  hint,
  children,
}: {
  label: string;
  hint?: string;
  children: React.ReactNode;
}) {
  return (
    <label className="block space-y-1">
      <span className="block text-[10.5px] uppercase tracking-wider text-faint">{label}</span>
      {children}
      {hint ? <span className="block text-[10px] leading-relaxed text-faint">{hint}</span> : null}
    </label>
  );
}
