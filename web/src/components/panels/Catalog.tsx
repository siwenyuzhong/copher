"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import {
  Brain,
  Check,
  ChevronDown,
  ChevronRight,
  Cpu,
  Eye,
  Pencil,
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
import { isDesktopNative } from "@/lib/desktop";
import { gatewayDefaults, type GatewayDefaults } from "@/components/freetokens/api";
import { maskSecret } from "@/components/freetokens/ui";
import { fmtCost, fmtTokens, prettyJSON, shortRef, truncate } from "@/lib/format";
import { loadModelIcons, resolveModelIcon, saveModelIcons } from "@/lib/model-icons";
import { ModelIconBadge, ModelIconPicker } from "../ModelIconPicker";
import { useFetch } from "@/lib/useFetch";
import { useStore } from "@/store/useStore";
import type { Key } from "@/lib/i18n";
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

// 与 config.NormalizeReasoningEffort 同一把梯子：空=跟随模型默认，"off" 关思考，
// 其余分档让支持范围的模型给更短/更长的思考预算。不支持分级的模型会把它们当成开。
const EFFORT_VALUES = ["", "off", "minimal", "low", "medium", "high"] as const;

function effortLabel(t: (k: Key) => string, v?: string): string {
  return t(`models.effort.${v || "default"}` as Key);
}

function EffortSelect({
  value,
  onChange,
  disabled,
}: {
  value: string;
  onChange: (v: string) => void;
  disabled?: boolean;
}) {
  const t = useStore((s) => s.t);
  return (
    <select
      value={value}
      onChange={(e) => onChange(e.target.value)}
      disabled={disabled}
      className={cn(inputCls, "font-mono")}
    >
      {EFFORT_VALUES.map((v) => (
        <option key={v || "default"} value={v}>
          {effortLabel(t, v)}
        </option>
      ))}
    </select>
  );
}

// VisionToggle 是能不能看图的勾选。它写进配置的是「视觉」这一位：不勾的模型，
// 请求里的图片会被换成一行说明，不会再送去画图接口。
function VisionToggle({
  value,
  onChange,
  disabled,
}: {
  value: boolean;
  onChange: (v: boolean) => void;
  disabled?: boolean;
}) {
  const t = useStore((s) => s.t);
  return (
    // 提示文案很长，放在勾选框同一行会把「视觉」两字挤成两行，所以它自己占一行。
    <label className="flex cursor-pointer flex-col gap-1 text-[11px] text-muted">
      <span className="flex items-center gap-1.5">
        <input
          type="checkbox"
          checked={value}
          disabled={disabled}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span className="whitespace-nowrap">{t("models.vision")}</span>
      </span>
      <span className="pl-[19px] text-[10.5px] leading-relaxed text-faint">{t("models.visionHint")}</span>
    </label>
  );
}

// Provider / Model ID 的候选下拉。原生 <datalist> 在桌面 WebView 里弹的是系统菜单，
// 和面板配色对不上；这里画一个自己的列表，输入框仍可自由输入。
type ComboOption = { value: string; label?: string; hint?: string };

function ComboInput({
  value,
  onChange,
  options,
  placeholder,
  className,
  type = "text",
}: {
  value: string;
  onChange: (v: string) => void;
  options: ComboOption[];
  placeholder?: string;
  className?: string;
  type?: "text" | "password";
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState<string | null>(null);
  const [active, setActive] = useState(-1);
  const wrapRef = useRef<HTMLDivElement>(null);
  const q = (query ?? "").trim().toLowerCase();
  const shown = q
    ? options.filter(
        (o) =>
          o.value.toLowerCase().includes(q) ||
          (o.label ?? "").toLowerCase().includes(q) ||
          (o.hint ?? "").toLowerCase().includes(q),
      )
    : options;

  // 点击框外收起。不用 blur：下拉自己的滚动条一按下去焦点就离开输入框，
  // 拖滚动条会变成“还没滚就关掉”。
  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", onDown, true);
    return () => document.removeEventListener("pointerdown", onDown, true);
  }, [open]);

  function pick(v: string) {
    onChange(v);
    setOpen(false);
    setQuery(null);
    setActive(-1);
  }

  return (
    <div ref={wrapRef} className="relative">
      <input
        type={type}
        value={value}
        onChange={(e) => {
          onChange(e.target.value);
          setQuery(e.target.value);
          setOpen(true);
          setActive(-1);
        }}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" || e.key === "ArrowUp") {
            e.preventDefault();
            if (!open) {
              setQuery(null);
              setOpen(true);
              return;
            }
            if (!shown.length) return;
            setActive((i) => {
              const next = e.key === "ArrowDown" ? i + 1 : i - 1;
              if (next < 0) return shown.length - 1;
              return next >= shown.length ? 0 : next;
            });
          }
          if (e.key === "Enter" && open && active >= 0 && shown[active]) {
            e.preventDefault();
            pick(shown[active].value);
          }
          if (e.key === "Escape") {
            setOpen(false);
            setQuery(null);
          }
          if (e.key === "Tab") setOpen(false);
        }}
        placeholder={placeholder}
        spellCheck={false}
        autoComplete="off"
        className={cn(inputCls, className, options.length > 0 && "pr-7")}
      />
      {options.length > 0 ? (
        <button
          type="button"
          tabIndex={-1}
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => {
            setQuery(null);
            setActive(-1);
            setOpen((v) => !v);
          }}
          className="absolute right-0 top-0 flex h-8 w-7 items-center justify-center text-faint transition-colors hover:text-fg"
        >
          <ChevronDown size={12} className={cn("transition-transform", open && "rotate-180")} />
        </button>
      ) : null}
      {open && shown.length > 0 ? (
        <div className="anim-rise absolute inset-x-0 top-full z-30 mt-1 max-h-44 overflow-y-auto rounded-lg border border-line bg-surface p-1 shadow-pop">
          {shown.map((o, i) => (
            <button
              key={`${o.value}/${o.hint ?? ""}`}
              type="button"
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => pick(o.value)}
              onMouseEnter={() => setActive(i)}
              title={[o.value, o.hint].filter(Boolean).join(" · ")}
              className={cn(
                "flex w-full items-center gap-1.5 rounded-md px-2 py-1 text-left font-mono text-[11.5px]",
                i === active
                  ? "bg-raised text-fg"
                  : o.value === value
                    ? "text-accent"
                    : "text-muted hover:bg-raised hover:text-fg",
              )}
            >
              <span className="min-w-0 flex-1 truncate">{o.label ?? o.value}</span>
              {o.hint ? (
                <span className="max-w-[45%] shrink-0 truncate text-[10.5px] font-normal text-faint">{o.hint}</span>
              ) : null}
              {o.value === value ? <Check size={11} className="shrink-0" /> : null}
            </button>
          ))}
        </div>
      ) : null}
    </div>
  );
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
  // 每条模型的图标配置存在本地浏览器，按 ref 索引；不污染服务端的 models.json。
  const [iconMap, setIconMap] = useState<Record<string, string>>(() => loadModelIcons());
  function setIcon(ref: string, value: string) {
    setIconMap((prev) => {
      const next = { ...prev };
      if (value) next[ref] = value;
      else delete next[ref];
      saveModelIcons(next);
      return next;
    });
  }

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
  const [form, setForm] = useState({ provider: "", baseURL: "", apiKey: "", proxy: "", model: "", effort: "", vision: false, context: "" });
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState("");
  const [armed, setArmed] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [editingRef, setEditingRef] = useState<string | null>(null);
  const [editForm, setEditForm] = useState({ provider: "", baseURL: "", apiKey: "", proxy: "", model: "", effort: "", vision: false, context: "" });
  const [editSaving, setEditSaving] = useState(false);
  const [editLoading, setEditLoading] = useState(false);
  const [editError, setEditError] = useState("");
  // 详情是异步回填的：连续点两行的编辑时，先发出的请求后回来不能盖掉后一行的表单。
  const editSeq = useRef(0);
  // M 面板的 FreeTokens 网关配好 provider 后，新建模型的默认落点就是它：
  // provider=copher、Base URL=网关 listen + /v1、Model ID 给网关可路由模型做候选。
  // 只在打开表单时探一次，网关没起或没配置时保持原来的空表单。
  const [gateway, setGateway] = useState<GatewayDefaults | null>(null);
  const gatewayReq = useRef<Promise<GatewayDefaults | null> | null>(null);
  const isCopher = form.provider.trim().toLowerCase() === "copher";
  const gatewayKeys = useMemo(() => gateway?.keys ?? [], [gateway]);
  const keyOptions = useMemo(
    () =>
      gatewayKeys.map((k) => ({
        value: k.secret,
        label: k.name || maskSecret(k.secret),
        hint: k.name ? maskSecret(k.secret) : undefined,
      })),
    [gatewayKeys],
  );
  const isGatewayKey = (key: string) => gatewayKeys.some((k) => k.secret === key);
  const editIsCopher = editForm.provider.trim().toLowerCase() === "copher";

  function ensureGateway() {
    gatewayReq.current ??= isDesktopNative() ? gatewayDefaults() : Promise.resolve(null);
    void gatewayReq.current.then(setGateway);
    return gatewayReq.current;
  }

  function toggleAdd() {
    const next = !adding;
    setAdding(next);
    setFormError("");
    if (!next) return;
    void ensureGateway().then((g) => {
      if (!g) return;
      setForm((f) => {
        const p = f.provider.trim().toLowerCase();
        if (p && p !== "copher") return f;
        return {
          ...f,
          provider: f.provider || "copher",
          baseURL: f.baseURL || g.base,
          // 网关里已有可用密钥时直接带出第一条，省掉从 M 面板复制粘贴
          apiKey: f.apiKey || g.keys[0]?.secret || "",
        };
      });
    });
  }

  function setProvider(value: string) {
    setForm((f) => {
      const copher = value.trim().toLowerCase() === "copher";
      let baseURL = f.baseURL;
      if (copher && !baseURL && gateway) baseURL = gateway.base;
      // 默认填进来的网关地址在换成别的 provider 时不能留下，否则会把请求发错地方。
      if (!copher && gateway && baseURL === gateway.base) baseURL = "";
      let apiKey = f.apiKey;
      if (copher && !apiKey) apiKey = gatewayKeys[0]?.secret || "";
      // 同上，自动带出的网关密钥换掉 provider 后要清掉，否则会拿它去请求别的模型商。
      if (!copher && isGatewayKey(apiKey)) apiKey = "";
      return { ...f, provider: value, baseURL, apiKey };
    });
  }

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
  const providerOptions = useMemo(
    () => [...new Set((data?.models || []).map(providerOf))].sort((a, b) => a.localeCompare(b)),
    [data],
  );
  const providerChoices = useMemo(
    () => (gateway ? [...new Set(["copher", ...providerOptions])].sort((a, b) => a.localeCompare(b)) : providerOptions),
    [gateway, providerOptions],
  );
  const existingProvider = providerOptions.includes(form.provider.trim().toLowerCase());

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
    if (!provider || !model) {
      setFormError(t("common.error"));
      return;
    }
    if (!baseURL && !existingProvider) {
      setFormError(t("models.baseURLRequired"));
      return;
    }
    setFormError("");
    setSaving(true);
    try {
      const res = await api<{ reloadError?: string }>("/api/models", {
        method: "POST",
        body: {
          provider,
          baseURL,
          apiKey: form.apiKey.trim(),
          // 留空就不发：现有 provider 上的 proxy 是「保持原样」，而不是被清掉。
          proxy: form.proxy.trim() || undefined,
          model,
          reasoningEffort: form.effort,
          vision: form.vision,
          // 留空就不发：没写过的模型保持自动识别，填了数字（含 0=清空回自动）才覆盖。
          context: form.context.trim() ? Number(form.context.trim()) : undefined,
        },
      });
      setAdding(false);
      setForm({ provider: "", baseURL: "", apiKey: "", proxy: "", model: "", effort: "", vision: false, context: "" });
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

  // 编辑模型：provider、baseURL、apiKey、model id 全部回填且可改。改 provider 等于把
  // 模型移到另一个 provider 条目下，后端负责搬迁。
  async function submitEdit(ref: string) {
    // ref 只在第一个斜杠处拆分：model id 本身可以含斜杠（如 XingChenAGI/Xing4.0-29B）。
    const slash = ref.indexOf("/");
    const pid = ref.slice(0, slash);
    const oldModelID = ref.slice(slash + 1);
    const newProvider = editForm.provider.trim().toLowerCase();
    const newModelID = editForm.model.trim();
    if (!newProvider || !newModelID) {
      setEditError(t("common.error"));
      return;
    }
    setEditError("");
    setEditSaving(true);
    try {
      const res = await api<{ reloadError?: string }>("/api/models", {
        method: "PATCH",
        body: {
          provider: pid,
          newProvider,
          oldModel: oldModelID,
          model: newModelID,
          baseURL: editForm.baseURL.trim(),
          apiKey: editForm.apiKey.trim(),
          // 编辑里总是发：表单回填的就是文件里的值，清空即「回到环境变量」。
          // 新增表单相反，留空表示不动这个 provider 已有的代理。
          proxy: editForm.proxy.trim(),
          reasoningEffort: editForm.effort,
          // 总是发，表单回填的就是详细接口给出的有效值：这样把一个印在模型表里的
          // 多模态模型取消勾选才会真的写进配置，而不是被表又一次盖回来。
          vision: editForm.vision,
          // 编辑里总是发：表单回填的就是文件里的值，留空=不写（保持自动识别），
          // 填 0=清掉手写的覆盖。
          context: editForm.context.trim() ? Number(editForm.context.trim()) : undefined,
        },
      });
      setEditingRef(null);
      setEditForm({ provider: "", baseURL: "", apiKey: "", proxy: "", model: "", effort: "", vision: false, context: "" });
      toast(res?.reloadError || t("models.edited"), res?.reloadError ? "error" : "success");
      reload();
      void refreshModels();
    } catch (e) {
      setEditError(String((e as Error)?.message || e));
    } finally {
      setEditSaving(false);
    }
  }

  async function startEdit(m: ModelInfo) {
    const slash = m.ref.indexOf("/");
    const seq = ++editSeq.current;
    // 编辑表单和新增表单共用同一份网关候选（provider / 可路由模型 / 密钥）
    void ensureGateway();
    setEditingRef(m.ref);
    setEditForm({ provider: m.ref.slice(0, slash), baseURL: "", apiKey: "", proxy: "", model: m.ref.slice(slash + 1), effort: "", vision: !!m.vision, context: "" });
    setEditError("");
    setEditLoading(true);
    try {
      const d = await api<{ provider: string; baseURL: string; apiKey: string; proxy?: string; reasoningEffort?: string; vision?: boolean; context?: number | null }>(
        `/api/models/detail?ref=${encodeURIComponent(m.ref)}`,
      );
      if (seq !== editSeq.current) return;
      setEditForm((f) => ({
        ...f,
        provider: d.provider || f.provider,
        baseURL: d.baseURL || "",
        proxy: d.proxy || "",
        apiKey: d.apiKey || "",
        effort: d.reasoningEffort || "",
        vision: !!(d.vision ?? m.vision),
        context: d.context != null ? String(d.context) : "",
      }));
    } catch (e) {
      if (seq !== editSeq.current) return;
      // 409 的原文说明这条模型其实来自哪个文件，换成自己的话就把诊断丢掉了。
      setEditError(String((e as Error)?.message || e));
    } finally {
      if (seq === editSeq.current) setEditLoading(false);
    }
  }

  // 编辑里换 provider 的联动与新增表单同一套：带出/清掉网关默认地址和密钥，
  // 否则会把网关密钥发去别的模型商，或把请求发错地方。
  function setEditProvider(value: string) {
    setEditForm((f) => {
      const copher = value.trim().toLowerCase() === "copher";
      let baseURL = f.baseURL;
      if (copher && !baseURL && gateway) baseURL = gateway.base;
      if (!copher && gateway && baseURL === gateway.base) baseURL = "";
      let apiKey = f.apiKey;
      if (copher && !apiKey) apiKey = gatewayKeys[0]?.secret || "";
      if (!copher && isGatewayKey(apiKey)) apiKey = "";
      return { ...f, provider: value, baseURL, apiKey };
    });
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
          onClick={toggleAdd}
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
          <Field label={t("models.icon")} hint={t("models.iconHint")}>
            <ModelIconPicker
              value={iconMap[`${form.provider.trim().toLowerCase()}/${form.model.trim()}`] || ""}
              refKey={`${form.provider.trim().toLowerCase()}/${form.model.trim()}`}
              onChange={(v) => setIcon(`${form.provider.trim().toLowerCase()}/${form.model.trim()}`, v)}
            />
          </Field>
          <div className="grid grid-cols-2 gap-2">
            <Field label={t("models.provider")}>
              <ComboInput
                value={form.provider}
                onChange={setProvider}
                options={providerChoices.map((p) => ({ value: p }))}
                placeholder="deepseek"
                className="font-mono"
              />
            </Field>
            <Field label={t("models.modelID")}>
              <ComboInput
                value={form.model}
                onChange={(v) => setField("model", v)}
                options={(isCopher ? gateway?.models ?? [] : []).map((m) => ({ value: m.model, hint: m.provider }))}
                placeholder="deepseek-chat"
                className="font-mono"
              />
            </Field>
          </div>
          <Field label={t("models.baseURL")} hint={existingProvider ? t("models.optional") : undefined}>
            <input
              value={form.baseURL}
              onChange={(e) => setField("baseURL", e.target.value)}
              placeholder={existingProvider ? t("models.optional") : "https://api.deepseek.com/v1"}
              className={cn(inputCls, "font-mono")}
            />
          </Field>
          <Field label={t("models.proxy")} hint={t("models.proxyHint")}>
            <input
              value={form.proxy}
              onChange={(e) => setField("proxy", e.target.value)}
              placeholder={existingProvider ? t("models.optional") : "http://127.0.0.1:7897"}
              className={cn(inputCls, "font-mono")}
            />
          </Field>
          <Field
            label={t("models.apiKey")}
            hint={
              isCopher
                ? keyOptions.length > 0
                  ? t("models.gatewayKeyHint")
                  : t("models.copherKeyHint")
                : t("models.optional")
            }
          >
            {isCopher && keyOptions.length > 0 ? (
              <ComboInput
                type="password"
                value={form.apiKey}
                onChange={(v) => setField("apiKey", v)}
                options={keyOptions}
                placeholder={t("models.copherKeyHint")}
                className="font-mono"
              />
            ) : (
              <input
                type="password"
                value={form.apiKey}
                onChange={(e) => setField("apiKey", e.target.value)}
                autoComplete="off"
                className={cn(inputCls, "font-mono")}
              />
            )}
          </Field>
          <Field label={t("models.effort")} hint={t("models.effortHint")}>
            <EffortSelect value={form.effort} onChange={(v) => setField("effort", v)} />
          </Field>
          <VisionToggle value={form.vision} onChange={(v) => setForm((f) => ({ ...f, vision: v }))} />
          <Field label={t("models.context")} hint={t("models.contextHint")}>
            <input
              value={form.context}
              onChange={(e) => setField("context", e.target.value)}
              placeholder={t("models.contextAuto")}
              className={cn(inputCls, "font-mono")}
            />
          </Field>

          {!isCopher ? (
            <p className="text-[10.5px] leading-relaxed text-faint">
              {existingProvider ? t("models.existingProviderHint") : t("models.globalHint")}
            </p>
          ) : null}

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
                  <ModelIconBadge src={resolveModelIcon(m.ref, iconMap)?.src} alt={resolveModelIcon(m.ref, iconMap)?.label} size={16} />
                  <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-fg" title={m.ref}>
                    {shortRef(m.ref)}
                  </span>
                  {m.reasoning || m.reasoningEffort ? (
                    <Pill tone="accent">
                      <Brain size={9} />
                      {m.reasoningEffort ? `${t("models.reasoning")} · ${effortLabel(t, m.reasoningEffort)}` : t("models.reasoning")}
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
                          className={cn(btn, "mygo-model-action h-5 border-ok/45 bg-surface px-1.5 text-[10px] text-ok")}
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
                            "mygo-model-action h-5 border-line bg-surface px-1.5 text-[10px] text-accent transition-colors hover:border-line-strong hover:bg-raised",
                          )}
                        >
                          {t("models.setDefault")}
                        </button>
                      )
                    ) : null}
                    <button
                      onClick={(e) => {
                        e.stopPropagation();
                        void startEdit(m);
                      }}
                      title={t("models.edit")}
                      className="rounded p-1 transition-colors hover:bg-raised hover:text-accent"
                    >
                      <Pencil size={12} />
                    </button>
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

                {editingRef === m.ref ? (
                  <div className="anim-rise space-y-2 border-t border-line pt-2" onClick={(e) => e.stopPropagation()}>
                    <Field label={t("models.icon")} hint={t("models.iconHint")}>
                      <ModelIconPicker
                        value={iconMap[m.ref] || ""}
                        refKey={m.ref}
                        onChange={(v) => setIcon(m.ref, v)}
                      />
                    </Field>
                    <div className="grid grid-cols-2 gap-2">
                      <Field label={t("models.provider")}>
                        <ComboInput
                          value={editForm.provider}
                          onChange={setEditProvider}
                          options={providerChoices.map((p) => ({ value: p }))}
                          className="font-mono"
                        />
                      </Field>
                      <Field label={t("models.modelID")}>
                        <ComboInput
                          value={editForm.model}
                          onChange={(v) => setEditForm((f) => ({ ...f, model: v }))}
                          options={(editIsCopher ? gateway?.models ?? [] : []).map((m) => ({ value: m.model, hint: m.provider }))}
                          className="font-mono"
                        />
                      </Field>
                    </div>
                    <div className="grid grid-cols-1 gap-2">
                      <Field label={t("models.baseURL")} hint={editLoading ? t("panel.loading") : t("models.optional")}>
                        <input
                          value={editForm.baseURL}
                          onChange={(e) => setEditForm((f) => ({ ...f, baseURL: e.target.value }))}
                          placeholder={t("models.optional")}
                          disabled={editLoading}
                          className={cn(inputCls, "font-mono")}
                        />
                      </Field>
                      <Field
                        label={t("models.apiKey")}
                        hint={
                          editLoading
                            ? t("panel.loading")
                            : editIsCopher && keyOptions.length > 0
                              ? t("models.gatewayKeyHint")
                              : t("models.optional")
                        }
                      >
                        {editIsCopher && keyOptions.length > 0 ? (
                          <ComboInput
                            type="password"
                            value={editForm.apiKey}
                            onChange={(v) => setEditForm((f) => ({ ...f, apiKey: v }))}
                            options={keyOptions}
                            placeholder={t("models.optional")}
                            className="font-mono"
                          />
                        ) : (
                          <input
                            type="password"
                            value={editForm.apiKey}
                            onChange={(e) => setEditForm((f) => ({ ...f, apiKey: e.target.value }))}
                            autoComplete="off"
                            placeholder={t("models.optional")}
                            disabled={editLoading}
                            className={cn(inputCls, "font-mono")}
                          />
                        )}
                      </Field>
                      <Field label={t("models.proxy")} hint={editLoading ? t("panel.loading") : t("models.proxyHint")}>
                        <input
                          value={editForm.proxy}
                          onChange={(e) => setEditForm((f) => ({ ...f, proxy: e.target.value }))}
                          placeholder={t("models.optional")}
                          disabled={editLoading}
                          className={cn(inputCls, "font-mono")}
                        />
                      </Field>
                      <Field label={t("models.effort")} hint={t("models.effortHint")}>
                        <EffortSelect
                          value={editForm.effort}
                          onChange={(v) => setEditForm((f) => ({ ...f, effort: v }))}
                          disabled={editLoading}
                        />
                      </Field>
                      <VisionToggle
                        value={editForm.vision}
                        onChange={(v) => setEditForm((f) => ({ ...f, vision: v }))}
                        disabled={editLoading}
                      />
                      <Field label={t("models.context")} hint={editLoading ? t("panel.loading") : t("models.contextHint")}>
                        <input
                          value={editForm.context}
                          onChange={(e) => setEditForm((f) => ({ ...f, context: e.target.value }))}
                          placeholder={t("models.contextAuto")}
                          disabled={editLoading}
                          className={cn(inputCls, "font-mono")}
                        />
                      </Field>
                    </div>
                    {editError ? (
                      <div className="flex items-start gap-1.5 rounded-lg border border-err/40 bg-err-soft px-2 py-1 text-[11px] text-err">
                        <ShieldAlert size={11} className="mt-0.5 shrink-0" />
                        <span className="min-w-0 flex-1 break-words" title={editError}>
                          {editError}
                        </span>
                      </div>
                    ) : null}
                    <div className="flex justify-end gap-1.5">
                      <button
                        onClick={() => {
                          setEditingRef(null);
                          setEditError("");
                        }}
                        className={cn(btnGhost, "h-7")}
                      >
                        {t("common.cancel")}
                      </button>
                      <button onClick={() => void submitEdit(m.ref)} disabled={editSaving || editLoading} className={cn(btnOutline, "h-7 border-accent/50")}>
                        {editSaving ? <Spinner size={11} /> : <Pencil size={12} />}
                        {t("models.save")}
                      </button>
                    </div>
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
                    <dt className="text-faint">{t("models.effort")}</dt>
                    <dd className="font-mono text-muted">
                      {m.reasoning || m.reasoningEffort ? effortLabel(t, m.reasoningEffort) : "—"}
                    </dd>
                    <dt className="text-faint">{t("models.vision")}</dt>
                    <dd className={cn("font-mono", m.vision ? "text-muted" : "text-faint")}>
                      {m.vision ? t("models.visionYes") : "—"}
                    </dd>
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
      <div className="px-0.5 text-[10.5px] leading-relaxed text-faint">{t("mcp.externalHint")}</div>
    </div>
  );
}
