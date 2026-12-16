"use client";

// 【服务器】这一列：这台进程能够到哪几台机器、拿什么去连、它们现在开着几个 shell，
// 以及一次改写之前留下的那份拷贝能不能放回去。
//
// 这里没有一句是从远端读来的：清单不联系任何服务器（否则这一列会挂在正好停机的那台上），
// 「它到底答不答应」是下面那颗「连通性检查」按钮的答复。屏幕上也永远看不见 passphrase，
// 只看得见"哪套安排在用"。

import { useEffect, useState } from "react";
import {
  ChevronDown,
  ChevronRight,
  Cloud,
  History,
  KeyRound,
  Pencil,
  Plus,
  RefreshCw,
  Server,
  ShieldAlert,
  Terminal,
  Trash2,
  X,
} from "lucide-react";
import { cn, btn, btnGhost, btnPrimary, EmptyState, Field, inputCls, panelCls, Pill, Spinner } from "../ui";
import { TerminalHostBadge, useHostInfo } from "../TerminalHostBadge";
import { fmtTime, relTime, truncate } from "@/lib/format";
import { useFetch } from "@/lib/useFetch";
import { useStore } from "@/store/useStore";
import {
  checkRemoteHost,
  createRemoteHost,
  deleteRemoteHost,
  restoreRemoteSnapshot,
  updateRemoteHost,
  type HostProbe,
  type RemoteHostForm,
  type RemoteHostInfo,
  type RemoteSnapshot,
} from "@/lib/remote";

const messageOf = (e: unknown) => String((e as Error)?.message || e);
const shortHash = (h: string) => (h.length > 12 ? h.slice(0, 12) : h);

export function RemotePanel() {
  const t = useStore((s) => s.t);
  const remote = useStore((s) => s.remote);
  const ensureRemote = useStore((s) => s.ensureRemote);
  const refreshRemote = useStore((s) => s.refreshRemote);
  const openAuditHost = useStore((s) => s.openAuditHost);
  const setPanel = useStore((s) => s.setPanel);
  const toast = useStore((s) => s.toast);

  const [busy, setBusy] = useState(false);
  const [probes, setProbes] = useState<Record<string, { busy: boolean; probe?: HostProbe; error?: string }>>({});
  const [snapHost, setSnapHost] = useState("");
  const [armed, setArmed] = useState<string | null>(null);
  const [restoring, setRestoring] = useState("");
  const [openFloor, setOpenFloor] = useState(false);
  // 编辑态是"哪一个"，不是"哪些字段"：一台一台改，改完落盘，没有中间草稿。
  // new 与某台主机共用同一张表单，差别只在别名还能不能打。
  const [editing, setEditing] = useState<RemoteHostInfo | "new" | null>(null);
  const [armedHost, setArmedHost] = useState<string | null>(null);

  const { data: snapData, reload: reloadSnaps } = useFetch<{ snapshots: RemoteSnapshot[] }>(
    `/api/remote/snapshots${snapHost ? `?host=${encodeURIComponent(snapHost)}` : ""}`,
    [snapHost],
  );
  const snaps = snapData?.snapshots || [];

  useEffect(() => {
    void ensureRemote();
  }, [ensureRemote]);

  const reload = async () => {
    setBusy(true);
    await refreshRemote();
    setBusy(false);
  };

  const check = async (alias: string) => {
    setProbes((cur) => ({ ...cur, [alias]: { busy: true } }));
    try {
      const res = await checkRemoteHost(alias);
      setProbes((cur) => ({ ...cur, [alias]: { busy: false, probe: res.probe } }));
    } catch (e) {
      setProbes((cur) => ({ ...cur, [alias]: { busy: false, error: messageOf(e) } }));
    }
  };

  // 删一台机器就是改那份配置文件，所以点了才算：第一下把行变成确认，第二下才动手 ——
  // 和还原快照同一种按住才放的按钮。删不掉的那台会带着服务端的原话进 toast，
  // 那句会说该去编辑哪个文件（手写的 .jsonc 里的注释，程序不替人扔）。
  const removeHost = async (alias: string) => {
    setArmedHost(null);
    try {
      const res = await deleteRemoteHost(alias);
      toast(t("remote.deleted", { alias, path: res.path }), "success");
      if (editing !== "new" && editing?.alias === alias) setEditing(null);
      await refreshRemote();
    } catch (e) {
      toast(messageOf(e), "error");
    }
  };

  // 还原是那台机器被写回去，所以一定问一次：第一次点击只是把按钮变成确认，第二次才动手。
  // 被拒时服务端会说什么批准能放行它，那句跟着错误一起留在这一行里。
  const restore = async (snap: RemoteSnapshot) => {
    if (armed !== snap.hash) {
      setArmed(snap.hash);
      return;
    }
    setArmed(null);
    setRestoring(snap.hash);
    try {
      const res = await restoreRemoteSnapshot(snap.hash);
      toast(t("remote.restored", { host: res.host, hash: shortHash(res.restored) }), "success");
      await reloadSnaps();
      await refreshRemote();
    } catch (e) {
      toast(`${t("common.error")} · ${messageOf(e)}${t("remote.restoreNeeds", { host: snap.host, action: "remote_restore" })}`, "error");
    } finally {
      setRestoring("");
    }
  };

  const agent = remote?.agent;
  const settings = remote?.remote;
  const hosts = remote?.hosts || [];

  if (!remote) {
    if (busy) {
      return (
        <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-faint">
          <Spinner />
          {t("panel.loading")}
        </div>
      );
    }
    return (
      <div className="space-y-2">
        <EmptyState icon={<Server size={18} />} text={t("remote.notLoaded")} />
        <button onClick={reload} className={cn(btnPrimary, "h-7 w-full text-[12px]")}>
          {t("panel.retry")}
        </button>
      </div>
    );
  }

  return (
    // 和【定时任务】同一套骨架：清单这一格自己滚，头部与表单固定在看得见的地方。
    <div className="flex h-full min-h-0 flex-col gap-2.5">
      <div className="flex flex-wrap items-center gap-1.5">
        <Cloud size={13} className="shrink-0 text-accent" />
        <span className="min-w-[5rem] flex-1 truncate text-[11.5px] text-muted">
          {t("remote.hostCount", { n: hosts.length })}
        </span>
        <button
          onClick={() => {
            setArmedHost(null);
            setEditing("new");
          }}
          className={cn(btnPrimary, "h-6 shrink-0 px-1.5 text-[11px]")}
        >
          <Plus size={11} />
          {t("remote.add")}
        </button>
        <button
          onClick={reload}
          title={t("panel.retry")}
          className="rounded p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        >
          <RefreshCw size={12} className={cn(busy && "anim-spin")} />
        </button>
      </div>

      {/* ssh agent：这些机器能拿什么身份去连，是整台机器一件事，不是每台一件事 */}
      <div className="shrink-0 rounded-[10px] border border-line bg-surface/60 px-2.5 py-1.5 text-[11px] text-muted">
        <div className="flex items-center gap-1.5">
          <KeyRound size={11} className="shrink-0 text-faint" />
          <span className="min-w-0 flex-1 truncate" title={agent?.socket || ""}>
            {agent?.socket ? t("remote.agentWithSocket", { n: agent.keys }) : t("remote.noAgent")}
          </span>
        </div>
        {agent?.note ? <div className="mt-1 break-words text-faint">{agent.note}</div> : null}
      </div>

      {editing ? (
        <HostForm
          initial={editing === "new" ? undefined : editing}
          onCancel={() => setEditing(null)}
          onDone={() => {
            setEditing(null);
            void refreshRemote();
          }}
        />
      ) : null}

      {!hosts.length && !editing ? (
        <div className="shrink-0">
          <EmptyState icon={<Server size={18} />} text={t("remote.noneConfigured")} />
        </div>
      ) : hosts.length ? (
        <div className="min-h-0 flex-1 space-y-1.5 overflow-y-auto pr-0.5">
          {hosts.map((h) => (
            <HostRow
              key={h.alias}
              alias={h.alias}
              probe={probes[h.alias]}
              onCheck={() => check(h.alias)}
              onAudit={() => openAuditHost(h.alias)}
              onSnapshots={() => setSnapHost(h.alias)}
              onOpenTerminals={() => setPanel("terminal")}
              onEdit={() => {
                setArmedHost(null);
                setEditing(h);
              }}
              armedDelete={armedHost === h.alias}
              onArmDelete={() => setArmedHost(armedHost === h.alias ? null : h.alias)}
              onDelete={() => void removeHost(h.alias)}
            />
          ))}
        </div>
      ) : null}

      {/* 策略底线：哪一类远程动作默认要问一句。这份清单存在的意义是说"默认是问"，
          而不是让用户以为弹窗是偶发的。 */}
      {remote.policy ? (
        <div className="shrink-0 rounded-[10px] border border-line bg-surface/60">
          <button
            onClick={() => setOpenFloor((v) => !v)}
            className="flex w-full items-center gap-1.5 px-2.5 py-1.5 text-left text-[11.5px] text-muted"
          >
            {openFloor ? <ChevronDown size={11} className="shrink-0" /> : <ChevronRight size={11} className="shrink-0" />}
            <ShieldAlert size={11} className="shrink-0 text-faint" />
            <span className="min-w-0 flex-1">{t("remote.floor")}</span>
          </button>
          {openFloor ? (
            <div className="space-y-0.5 border-t border-line px-2.5 py-1.5">
              {Object.entries(remote.policy).map(([action, effect]) => (
                <div key={action} className="flex items-center gap-1.5 font-mono text-[11px]">
                  <span className="min-w-0 flex-1 truncate text-faint">{action}</span>
                  <Pill tone={effect === "deny" ? "err" : effect === "ask" ? "warn" : "ok"}>{effect}</Pill>
                </div>
              ))}
            </div>
          ) : null}
        </div>
      ) : null}

      {settings ? (
        <div className="grid shrink-0 grid-cols-2 gap-x-2 gap-y-1 rounded-[10px] border border-line bg-surface/60 px-2.5 py-1.5 text-[10.5px]">
          <Setting label={t("remote.sessionMode")} value={settings.sessionMode} />
          <Setting label={t("remote.snapshot")} value={settings.snapshot} />
          <Setting label={t("remote.sshBin")} value={settings.sshBin || "ssh"} />
          <Setting label={t("remote.connectTimeout")} value={settings.connectTimeout || "—"} />
          <Setting label={t("remote.auditLog")} value={settings.hostAuditLog ? settings.auditLogPath || t("common.yes") : t("common.no")} />
          <Setting label={t("remote.allowUnlisted")} value={settings.allowUnlisted ? t("common.yes") : t("common.no")} />
        </div>
      ) : null}

      {/* 快照：一次改写之前留在本机的那份拷贝。还原它是这一列唯一会动那台机器的按钮。 */}
      <div className="shrink-0 space-y-1">
        <div className="flex items-center gap-1.5">
          <History size={12} className="shrink-0 text-faint" />
          <span className="min-w-0 flex-1 truncate text-[11.5px] text-muted">
            {snapHost ? t("remote.snapshotsOf", { host: snapHost }) : t("remote.snapshotsAll")}
          </span>
          {snapHost ? (
            <button onClick={() => setSnapHost("")} className={cn(btnGhost, "px-1 text-[10.5px]")}>
              {t("remote.snapshotsAll")}
            </button>
          ) : null}
        </div>
        {!snaps.length ? (
          <div className="px-1 py-2 text-[11.5px] text-faint">{t("remote.noSnapshots")}</div>
        ) : (
          snaps.map((s) => (
            <SnapshotRow
              key={`${s.hash}-${s.createdAt}`}
              snap={s}
              armed={armed === s.hash}
              restoring={restoring === s.hash}
              onRestore={() => restore(s)}
              onCancelArm={() => setArmed(null)}
            />
          ))
        )}
      </div>
    </div>
  );
}

function Setting({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <div className="truncate text-faint">{label}</div>
      <div className="truncate font-mono text-muted" title={value}>
        {value}
      </div>
    </div>
  );
}

// 一台机器的表单。它写的永远只是本程序拥有的那份全局 JSON 配置；字段留空的意思是
// "这台机器上这条没声明"，只有 passphrase 例外 —— 屏幕读不回它，所以编辑时空着的
// 那句是"保留现有"，要清掉得明确勾出来。别名不参与编辑：权限规则和审计行都认这个名字，
// 改名在这套约定里是"删一台、建一台"两个看得见的动作，不是一次无痕的替换。
function HostForm({
  initial,
  onCancel,
  onDone,
}: {
  initial?: RemoteHostInfo;
  onCancel: () => void;
  onDone: () => void;
}) {
  const t = useStore((s) => s.t);
  const toast = useStore((s) => s.toast);
  const editing = !!initial;
  // credential 说的是安排不是密钥："identity+passphrase" 里那个加号就是"有密码存着"，
  // 这一句是屏幕上能知道的上限。
  const hasPassphrase = !!initial?.credential.includes("passphrase");
  const [form, setForm] = useState(() =>
    initial
      ? {
          alias: initial.alias,
          address: initial.address || "",
          user: initial.user || "",
          port: initial.port ? String(initial.port) : "",
          env: initial.env || "",
          description: initial.description || "",
          key: initial.key || "",
          sessionMode: initial.sessionMode || "auto",
          passphrase: "",
          clearPassphrase: false,
        }
      : {
          alias: "",
          address: "",
          user: "",
          port: "",
          env: "",
          description: "",
          key: "",
          sessionMode: "auto",
          passphrase: "",
          clearPassphrase: false,
        },
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const set = (k: string, v: string | boolean) => setForm((f) => ({ ...f, [k]: v }));

  const save = async () => {
    const alias = form.alias.trim();
    if (!alias) {
      setError(t("remote.aliasRequired"));
      return;
    }
    const body: RemoteHostForm = {
      alias,
      address: form.address.trim(),
      user: form.user.trim(),
      port: Number.parseInt(form.port, 10) || 0,
      env: form.env.trim(),
      description: form.description.trim(),
      key: form.key.trim(),
      sessionMode: form.sessionMode,
      passphrase: form.passphrase,
      clearPassphrase: form.clearPassphrase,
    };
    setBusy(true);
    setError("");
    try {
      const res = editing
        ? await updateRemoteHost(initial.alias, body)
        : await createRemoteHost(body);
      toast(t("remote.saved", { path: res.path }), "success");
      onDone();
    } catch (e) {
      // 留在表单里而不是飘走：409 说"别名撞了"、404 说"这台已经不在了"，
      // 那都是要照着改下一笔的信息。
      setError(messageOf(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className={cn(panelCls, "anim-fade shrink-0 space-y-2 px-2 py-2")}>
      <div className="flex items-center gap-1.5">
        <Server size={12} className="text-accent" />
        <span className="text-[11.5px] font-medium text-fg">
          {editing ? t("remote.editHost", { alias: initial.alias }) : t("remote.newHost")}
        </span>
        <button onClick={onCancel} className={cn(btnGhost, "ml-auto h-6 px-1.5 text-[11px]")}>
          {t("common.cancel")}
        </button>
      </div>

      <div className="grid grid-cols-2 gap-2">
        <Field label={t("remote.alias")}>
          <input
            value={form.alias}
            onChange={(e) => set("alias", e.target.value)}
            disabled={editing}
            placeholder="prod-web"
            title={editing ? t("remote.aliasLocked") : undefined}
            className={cn(inputCls, "font-mono text-[12px] disabled:opacity-50")}
          />
        </Field>
        <Field label={t("remote.address")}>
          <input
            value={form.address}
            onChange={(e) => set("address", e.target.value)}
            placeholder="10.0.0.8"
            title={t("remote.addressHint")}
            className={cn(inputCls, "font-mono text-[12px]")}
          />
        </Field>
        <Field label={t("remote.user")}>
          <input
            value={form.user}
            onChange={(e) => set("user", e.target.value)}
            placeholder="deploy"
            className={cn(inputCls, "font-mono text-[12px]")}
          />
        </Field>
        <Field label={t("remote.port")}>
          <input
            value={form.port}
            onChange={(e) => set("port", e.target.value)}
            placeholder="22"
            inputMode="numeric"
            className={cn(inputCls, "font-mono text-[12px]")}
          />
        </Field>
        <Field label={t("remote.env")}>
          <input
            value={form.env}
            onChange={(e) => set("env", e.target.value)}
            placeholder="prod"
            title={t("remote.envHint")}
            className={cn(inputCls, "text-[12px]")}
          />
        </Field>
        <Field label={t("remote.sessionMode")}>
          <select
            value={form.sessionMode}
            onChange={(e) => set("sessionMode", e.target.value)}
            className={cn(inputCls, "text-[12px]")}
          >
            <option value="auto">auto</option>
            <option value="tmux">tmux</option>
            <option value="raw">raw</option>
          </select>
        </Field>
      </div>

      <Field label={t("remote.desc")}>
        <input
          value={form.description}
          onChange={(e) => set("description", e.target.value)}
          placeholder={t("remote.descPlaceholder")}
          className={cn(inputCls, "text-[12px]")}
        />
      </Field>

      <div className="grid grid-cols-2 gap-2">
        <Field label={t("remote.key")}>
          <input
            value={form.key}
            onChange={(e) => set("key", e.target.value)}
            placeholder="~/.ssh/id_ed25519"
            title={t("remote.keyHint")}
            className={cn(inputCls, "font-mono text-[12px]")}
          />
        </Field>
        <Field label={t("remote.passphrase")}>
          <input
            type="password"
            value={form.passphrase}
            onChange={(e) => set("passphrase", e.target.value)}
            placeholder={editing && hasPassphrase ? t("remote.keepPassphrase") : ""}
            autoComplete="off"
            className={cn(inputCls, "font-mono text-[12px]")}
          />
        </Field>
      </div>

      {editing && hasPassphrase ? (
        <label className="flex cursor-pointer items-center gap-1.5 text-[11px] text-muted">
          <input
            type="checkbox"
            checked={form.clearPassphrase}
            onChange={(e) => set("clearPassphrase", e.target.checked)}
          />
          {t("remote.clearPassphrase")}
        </label>
      ) : null}

      {error ? (
        <div className="break-words rounded-lg border border-err/40 bg-err-soft px-2 py-1 text-[11px] text-err">{error}</div>
      ) : null}

      <div className="flex items-center gap-1.5">
        <span className="min-w-0 flex-1 text-[10.5px] leading-snug text-faint">{t("remote.saveNote")}</span>
        <button onClick={save} disabled={busy} className={cn(btnPrimary, "h-7 shrink-0 px-2 text-[12px] disabled:opacity-50")}>
          {busy ? <Spinner size={11} /> : null}
          {t("common.save")}
        </button>
      </div>
    </div>
  );
}

function HostRow({
  alias,
  probe,
  onCheck,
  onAudit,
  onSnapshots,
  onOpenTerminals,
  onEdit,
  armedDelete,
  onArmDelete,
  onDelete,
}: {
  alias: string;
  probe?: { busy: boolean; probe?: HostProbe; error?: string };
  onCheck: () => void;
  onAudit: () => void;
  onSnapshots: () => void;
  onOpenTerminals: () => void;
  onEdit: () => void;
  armedDelete: boolean;
  onArmDelete: () => void;
  onDelete: () => void;
}) {
  const t = useStore((s) => s.t);
  const info = useHostInfo(alias);
  const [open, setOpen] = useState(false);
  const p = probe?.probe;

  return (
    <div className="overflow-hidden rounded-[10px] border border-line bg-surface/60">
      <div className="flex items-center">
        <button
          onClick={() => setOpen((v) => !v)}
          className="flex min-w-0 flex-1 items-center gap-2 px-2.5 py-1.5 text-left transition-colors hover:bg-raised/70"
        >
          {open ? <ChevronDown size={11} className="shrink-0 text-faint" /> : <ChevronRight size={11} className="shrink-0 text-faint" />}
          {/* 主机清单上没有"这一台的状态"：它没有进程，只有这台机器上开着几个 shell，
              那一句话在下面的计数里说 */}
          <TerminalHostBadge host={alias} keepalive={info?.sessionMode === "tmux"} />
          <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-faint" title={info?.credentialNote || ""}>
            {info?.address ? `${info.user ? info.user + "@" : ""}${info.address}${info.port ? ":" + info.port : ""}` : alias}
          </span>
        </button>
        {/* 铅笔开表单、垃圾桶要两下：写配置的人手比跑命令松，删错了没有 undo ——
            它删的是别人也能依赖的那份声明。 */}
        <span className="flex shrink-0 items-center gap-0.5 pr-1.5">
          <button
            onClick={onEdit}
            title={t("remote.editHint")}
            className="rounded p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
          >
            <Pencil size={11} />
          </button>
          {armedDelete ? (
            <>
              <button onClick={onDelete} className={cn(btn, "h-6 bg-err px-1.5 text-[11px] text-accent-fg hover:opacity-90")}>
                <Trash2 size={10} />
                {t("common.delete")}
              </button>
              <button onClick={onArmDelete} title={t("common.cancel")} className="rounded p-1 text-faint transition-colors hover:bg-raised hover:text-fg">
                <X size={11} />
              </button>
            </>
          ) : (
            <button
              onClick={onArmDelete}
              title={t("remote.deleteHint")}
              className="rounded p-1 text-faint transition-colors hover:bg-err-soft hover:text-err"
            >
              <Trash2 size={11} />
            </button>
          )}
        </span>
      </div>

      {open ? (
        <div className="space-y-1.5 border-t border-line px-2.5 py-2">
          {info?.description ? <div className="break-words text-[11px] text-muted">{info.description}</div> : null}
          <div className="flex flex-wrap items-center gap-1.5">
            {info?.liveTerminals ? (
              <button onClick={onOpenTerminals} className="shrink-0" title={t("remote.liveHint")}>
                <Pill tone="accent">
                  <Terminal size={10} />
                  {t("remote.live", { n: info.liveTerminals })}
                </Pill>
              </button>
            ) : null}
            {info?.snapshotCount ? (
              <button onClick={onSnapshots} className="shrink-0" title={t("remote.snapshotCountHint")}>
                <Pill tone="muted">
                  <History size={10} />
                  {t("remote.snapshotCount", { n: info.snapshotCount })}
                </Pill>
              </button>
            ) : null}
            <Pill tone="muted">{t("remote.sessionModeShort", { mode: info?.sessionMode || "?" })}</Pill>
            <button onClick={onAudit} className={cn(btnGhost, "px-1.5 py-0.5 text-[11px]")}>
              <ShieldAlert size={11} />
              {t("remote.audit")}
            </button>
          </div>

          {/* 凭证说的是安排，不是密钥：这一行能解释一次拒绝为什么会发生 */}
          {info?.credential ? (
            <div className="break-words font-mono text-[10.5px] text-faint">
              {info.credential}
              {info.credentialNote ? ` · ${info.credentialNote}` : ""}
            </div>
          ) : null}

          <button
            onClick={onCheck}
            disabled={probe?.busy}
            className={cn(btnGhost, "h-6 shrink-0 border border-line px-2 text-[11px] disabled:opacity-40")}
          >
            {probe?.busy ? <Spinner size={10} /> : <Cloud size={11} />}
            {t("remote.check")}
          </button>

          {probe?.error ? (
            <div className="break-words rounded-lg border border-err/40 bg-err-soft px-2 py-1 font-mono text-[10.5px] text-err">
              {probe.error}
            </div>
          ) : null}

          {p ? (
            <div
              className={cn(
                "space-y-1 rounded-lg border px-2 py-1.5 text-[10.5px]",
                p.reached ? "border-ok/40 bg-raised" : "border-warn/40 bg-raised",
              )}
            >
              <div className="flex items-center gap-1.5">
                <span className={cn("min-w-0 flex-1 truncate font-mono", p.reached ? "text-ok" : "text-warn")}>
                  {p.reached ? t("remote.reached") : t("remote.unreached")}
                  {p.exitCode ? ` · exit ${p.exitCode}` : ""}
                </span>
                <Pill tone={p.tmux ? "ok" : "muted"}>{p.tmux ? "tmux" : t("remote.noTmux")}</Pill>
              </div>
              {p.output ? (
                <pre className="!m-0 max-h-[8rem] overflow-auto whitespace-pre-wrap break-words font-mono text-muted">
                  {truncate(p.output, 2000)}
                </pre>
              ) : null}
              {/* note 说的是"这台机器能拿来连的东西"，error 是 ssh 自己的那句话（已经洗过） */}
              {p.note ? <div className="break-words text-faint">{p.note}</div> : null}
              {p.error ? <div className="break-words text-err">{p.error}</div> : null}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function SnapshotRow({
  snap,
  armed,
  restoring,
  onRestore,
  onCancelArm,
}: {
  snap: RemoteSnapshot;
  armed: boolean;
  restoring: boolean;
  onRestore: () => void;
  onCancelArm: () => void;
}) {
  const t = useStore((s) => s.t);
  return (
    <div className="rounded-[10px] border border-line bg-surface/60 px-2.5 py-1.5">
      <div className="flex items-center gap-1.5">
        <span className="shrink-0 font-mono text-[11px] text-accent" title={snap.hash}>
          {shortHash(snap.hash)}
        </span>
        <TerminalHostBadge host={snap.host} />
        <span className="ml-auto shrink-0 font-mono text-[10px] text-faint" title={fmtTime(snap.createdAt)}>
          {relTime(snap.createdAt)}
        </span>
      </div>
      <div className="mt-1 break-words font-mono text-[10.5px] text-muted" title={snap.command}>
        {truncate(snap.command, 120)}
      </div>
      <div className="mt-1 flex items-center gap-1.5">
        <Pill tone={snap.restoreable ? "ok" : "muted"}>
          {snap.restoreable ? t("remote.restoreable") : t("remote.notRestoreable")}
        </Pill>
        {snap.exitCode !== undefined ? <span className="font-mono text-[10px] text-faint">exit {snap.exitCode}</span> : null}
        {snap.note ? <span className="min-w-0 truncate text-[10px] text-faint" title={snap.note}>{snap.note}</span> : null}
        <span className="min-w-0 flex-1" />
        {snap.restoreable ? (
          armed ? (
            <span className="flex shrink-0 items-center gap-1">
              <button onClick={onRestore} className={cn(btnPrimary, "h-6 px-1.5 text-[11px]")}>
                {restoring ? <Spinner size={10} /> : <RefreshCw size={11} />}
                {t("remote.confirmRestore", { host: snap.host, hash: shortHash(snap.hash) })}
              </button>
              <button onClick={onCancelArm} className={cn(btnGhost, "px-1")} title={t("common.cancel")}>
                <X size={11} />
              </button>
            </span>
          ) : (
            <button
              onClick={onRestore}
              disabled={restoring}
              className={cn(btnGhost, "h-6 border border-line px-1.5 text-[11px] disabled:opacity-40")}
              title={t("remote.restoreHint")}
            >
              {restoring ? <Spinner size={10} /> : <RefreshCw size={11} />}
              {t("remote.restore")}
            </button>
          )
        ) : null}
      </div>
    </div>
  );
}
