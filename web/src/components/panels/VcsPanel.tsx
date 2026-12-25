"use client";

import { useEffect, useState } from "react";
import { ArrowLeft, ArrowUpToLine, Camera, CircleAlert, GitBranch, GitCommitHorizontal, Redo2, RefreshCw, Trash2, Undo2, X } from "lucide-react";
import { btn, btnGhost, btnPrimary, cn, EmptyState, inputCls, Pill, Spinner } from "../ui";
import { ConfirmPopover } from "../ConfirmPopover";
import { ApiError, api } from "@/lib/api";
import { useStore } from "@/store/useStore";

type Tab = "status" | "diff" | "log";

interface VcsStatusInfo {
  branch: string;
  upstream?: string;
  clean: boolean;
  raw: string;
}
interface VcsDiff {
  diff: string;
}
interface VcsCommit {
  hash: string;
  short: string;
  author: string;
  when: string;
  subject: string;
  pushed: boolean;
}
interface RevertResult {
  turn: number;
  label: string;
  files: string[];
}
interface PushResult {
  committed: boolean;
  hash?: string;
  branch: string;
  upstream: string;
  output?: string;
}
interface VcsError {
  message: string;
  status: number;
}

// 服务端在 409 里区分「不是 git 仓库」和「快照被关掉」，useFetch 只留字符串，
// 所以这里自己收一次，把 status 带出来 —— 409 不该渲染成红色硬错误。
function useVcsFetch<T>(path: string | null) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<VcsError | null>(null);
  const [loading, setLoading] = useState(!!path);
  const [nonce, setNonce] = useState(0);

  useEffect(() => {
    if (!path) {
      setLoading(false);
      return;
    }
    let alive = true;
    setLoading(true);
    api<T>(path)
      .then((d) => {
        if (!alive) return;
        setData(d);
        setError(null);
      })
      .catch((e: unknown) => {
        if (!alive) return;
        setError({ message: String((e as Error)?.message || e), status: e instanceof ApiError ? e.status : 0 });
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [path, nonce]);

  return { data, error, loading, reload: () => setNonce((n) => n + 1) };
}

const MAX_DIFF_CHARS = 200_000;

export function VcsPanel() {
  const t = useStore((s) => s.t);
  const toast = useStore((s) => s.toast);
  const currentID = useStore((s) => s.currentID);

  // The Git page follows the conversation being viewed: the server resolves
  // ?session to that session's working directory, so status/diff/log/push all
  // act on the repo the person is actually in rather than the daemon's startup
  // directory. Without a current session the old, unscoped behaviour remains.
  const sess = (path: string) => {
    if (!currentID) return path;
    const sep = path.includes("?") ? "&" : "?";
    return `${path}${sep}session=${encodeURIComponent(currentID)}`;
  };

  const [tab, setTab] = useState<Tab>("status");
  const [diffPath, setDiffPath] = useState<string | null>(null);
  const [staged, setStaged] = useState(false);
  const [snapOpen, setSnapOpen] = useState(false);
  const [snapLabel, setSnapLabel] = useState("manual");
  const [pushOpen, setPushOpen] = useState(false);
  const [pushMessage, setPushMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [forceAsk, setForceAsk] = useState<{ kind: "undo" | "redo"; message: string } | null>(null);
  const [confirmHash, setConfirmHash] = useState<string | null>(null);
  const [confirmEl, setConfirmEl] = useState<HTMLElement | null>(null);

  const status = useVcsFetch<VcsStatusInfo>(sess("/api/vcs/status"));
  const diff = useVcsFetch<VcsDiff>(
    tab === "diff" ? sess(`/api/vcs/diff?path=${encodeURIComponent(diffPath || "")}&staged=${staged ? "true" : "false"}`) : null,
  );
  const log = useVcsFetch<{ commits: VcsCommit[] }>(tab === "log" ? sess("/api/vcs/log?n=30") : null);

  const notGit = status.error?.status === 409 || diff.error?.status === 409 || log.error?.status === 409;

  const reload = () => {
    if (tab === "status") status.reload();
    else if (tab === "diff") diff.reload();
    else log.reload();
  };

  const load = tab === "status" ? status : tab === "diff" ? diff : log;

  async function removeCommit(hash: string) {
    setBusy(true);
    setConfirmHash(null);
    try {
      await api(sess("/api/vcs/log"), { method: "DELETE", body: { hash } });
      log.reload();
      toast(t("vcs.deletedLog"));
    } catch (e) {
      toast(String((e as Error)?.message || e), "error");
    } finally {
      setBusy(false);
    }
  }

  async function snapshot() {
    setBusy(true);
    try {
      const res = await api<{ hash: string; clean: boolean }>(sess("/api/vcs/snapshot"), {
        method: "POST",
        body: { label: snapLabel.trim() || "manual" },
      });
      if (!res.hash) toast(t("vcs.clean"), "success");
      else toast(t("vcs.snapshotDone", { hash: res.hash.slice(0, 8) }), "success");
      setSnapOpen(false);
      setSnapLabel("manual");
      status.reload();
    } catch (e: unknown) {
      toast(String((e as Error)?.message || e), "error");
    } finally {
      setBusy(false);
    }
  }

  async function push() {
    setBusy(true);
    try {
      const res = await api<PushResult>(sess("/api/vcs/push"), {
        method: "POST",
        body: { message: pushMessage.trim() },
      });
      toast(
        res.committed
          ? t("vcs.pushDone", { branch: res.branch, hash: (res.hash || "").slice(0, 7) })
          : t("vcs.pushClean", { branch: res.branch }),
        "success",
      );
      setPushOpen(false);
      setPushMessage("");
      status.reload();
    } catch (e: unknown) {
      toast(String((e as Error)?.message || e), "error");
    } finally {
      setBusy(false);
    }
  }

  // Retry a push for commits that are already on disk. Deliberately does not
  // stage or commit: the log tab's push buttons exist for the case where a push
  // failed after the commit succeeded, and must not swallow unrelated edits.
  async function pushOnly() {
    setBusy(true);
    try {
      const res = await api<PushResult>(sess("/api/vcs/push-only"), { method: "POST" });
      toast(t("vcs.pushClean", { branch: res.branch }), "success");
      log.reload();
      status.reload();
    } catch (e: unknown) {
      toast(String((e as Error)?.message || e), "error");
    } finally {
      setBusy(false);
    }
  }

  async function revert(kind: "undo" | "redo", force: boolean) {
    if (!currentID) return;
    setBusy(true);
    try {
      const res = await api<RevertResult>(`/api/sessions/${currentID}/${kind}`, {
        method: "POST",
        body: force ? { force: true } : {},
      });
      setForceAsk(null);
      toast(`${res.label || "—"} · ${res.files?.length ?? 0}`, "success");
      status.reload();
    } catch (e: unknown) {
      if (e instanceof ApiError && e.status === 409) setForceAsk({ kind, message: e.message });
      else toast(String((e as Error)?.message || e), "error");
    } finally {
      setBusy(false);
    }
  }

  const tabs: { value: Tab; label: string }[] = [
    { value: "status", label: t("vcs.status") },
    { value: "diff", label: t("vcs.diff") },
    { value: "log", label: t("vcs.log") },
  ];

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2.5">
      <div className="flex shrink-0 items-center gap-1.5">
        <div className="inline-flex rounded-lg border border-line bg-sunken p-0.5">
          {tabs.map((o) => (
            <button
              key={o.value}
              onClick={() => setTab(o.value)}
              className={cn(
                "rounded-[7px] px-2.5 py-1 text-[12px] transition-colors",
                o.value === tab ? "bg-raised text-fg shadow-raise" : "text-faint hover:text-muted",
              )}
            >
              {o.label}
            </button>
          ))}
        </div>
        <button onClick={reload} className={cn(btnGhost, "ml-auto px-1.5")} title={t("files.refresh")}>
          <RefreshCw size={12} className={load.loading ? "anim-spin" : undefined} />
        </button>
      </div>

      {notGit ? (
        <div className="flex items-start gap-2 rounded-[10px] border border-line bg-sunken px-2.5 py-2 text-[12px] leading-relaxed text-muted">
          <GitBranch size={13} className="mt-0.5 shrink-0 text-faint" />
          <span>{t("vcs.notGit")}</span>
        </div>
      ) : (
        <div className="anim-fade min-h-0 flex-1">
          {tab === "status" ? (
            <StatusTab
              data={status.data}
              error={status.error}
              loading={status.loading}
              onRetry={status.reload}
              onPick={(p, st) => {
                setDiffPath(p);
                setStaged(st);
                setTab("diff");
              }}
            />
          ) : tab === "diff" ? (
            <DiffTab
              data={diff.data}
              error={diff.error}
              loading={diff.loading}
              onRetry={diff.reload}
              path={diffPath}
              staged={staged}
              setStaged={setStaged}
              clearPath={() => setDiffPath(null)}
              onBack={() => {
                setDiffPath(null);
                setTab("status");
              }}
            />
          ) : (
            <LogTab
              data={log.data}
              error={log.error}
              loading={log.loading}
              onRetry={log.reload}
              onPush={() => void pushOnly()}
              onDelete={(hash, el) => {
                setConfirmHash(hash);
                setConfirmEl(el);
              }}
              onCancelDelete={() => setConfirmHash(null)}
              onConfirmDelete={(hash) => void removeCommit(hash)}
              confirmHash={confirmHash}
              confirmEl={confirmEl}
              busy={busy}
            />
          )}
        </div>
      )}

      <div className="mt-auto shrink-0 space-y-1.5 border-t border-line pt-2">
        {forceAsk ? (
          <div className="anim-rise space-y-1.5 rounded-[10px] border border-warn/40 bg-raised px-2.5 py-2">
            <div className="flex items-start gap-1.5 text-[11.5px] leading-relaxed text-warn">
              <CircleAlert size={12} className="mt-0.5 shrink-0" />
              <span className="min-w-0 break-words">
                {t("vcs.forceHint", { action: t(forceAsk.kind === "undo" ? "vcs.undo" : "vcs.redo") })}
                <span className="mt-0.5 block font-mono text-[10.5px] text-faint">{forceAsk.message}</span>
              </span>
            </div>
            <div className="flex justify-end gap-1.5">
              <button onClick={() => setForceAsk(null)} className={cn(btn, "border border-line text-muted")}>
                <X size={11} />
                {t("common.cancel")}
              </button>
              <button
                disabled={busy}
                onClick={() => void revert(forceAsk.kind, true)}
                className={cn(btn, "bg-warn text-accent-fg hover:opacity-90")}
              >
                {forceAsk.kind === "undo" ? <Undo2 size={11} /> : <Redo2 size={11} />}
                {t("vcs.force")}
              </button>
            </div>
          </div>
        ) : null}

        <div className="flex flex-wrap items-center gap-1.5">
          <button
            disabled={!currentID || busy}
            onClick={() => void revert("undo", false)}
            className={cn(btn, "border border-line bg-surface text-muted hover:text-fg")}
            title={currentID ? t("vcs.undo") : t("session.empty")}
          >
            <Undo2 size={12} />
            {t("vcs.undo")}
          </button>
          <button
            disabled={!currentID || busy}
            onClick={() => void revert("redo", false)}
            className={cn(btn, "border border-line bg-surface text-muted hover:text-fg")}
            title={currentID ? t("vcs.redo") : t("session.empty")}
          >
            <Redo2 size={12} />
            {t("vcs.redo")}
          </button>
          {!notGit ? (
            <button
              disabled={busy}
              onClick={() => setSnapOpen((v) => !v)}
              className={cn(btn, "ml-auto border border-line bg-surface text-muted hover:text-fg")}
              title={t("vcs.snapshot")}
            >
              <Camera size={12} />
              {t("vcs.snapshot")}
            </button>
          ) : null}
          {!notGit ? (
            <button
              disabled={busy}
              onClick={() => setPushOpen((v) => !v)}
              className={cn(btnPrimary, "h-7")}
              title={t("vcs.push")}
            >
              <ArrowUpToLine size={12} />
              {t("vcs.push")}
            </button>
          ) : null}
        </div>

        {pushOpen && !notGit ? (
          <form
            className="anim-rise space-y-1.5 rounded-[10px] border border-line bg-raised px-2.5 py-2"
            onSubmit={(e) => {
              e.preventDefault();
              if (!busy) void push();
            }}
          >
            <div className="text-[11.5px] leading-relaxed text-muted">{t("vcs.pushHint")}</div>
            <div className="flex items-center gap-1.5">
              <input
                autoFocus
                value={pushMessage}
                onChange={(e) => setPushMessage(e.target.value)}
                placeholder={t("vcs.pushMessage")}
                className={cn(inputCls, "h-7 flex-1 text-[12px]")}
              />
              <button type="submit" disabled={busy} className={cn(btnPrimary, "h-7")}>
                {busy ? <Spinner size={10} /> : <ArrowUpToLine size={11} />}
                {t("vcs.push")}
              </button>
              <button
                type="button"
                onClick={() => {
                  setPushOpen(false);
                  setPushMessage("");
                }}
                className={cn(btnGhost, "h-7 px-1.5")}
                title={t("common.cancel")}
              >
                <X size={12} />
              </button>
            </div>
          </form>
        ) : null}

        {snapOpen && !notGit ? (
          <div className="anim-rise flex items-center gap-1.5">
            <input
              autoFocus
              value={snapLabel}
              onChange={(e) => setSnapLabel(e.target.value)}
              placeholder={t("vcs.snapshotLabel")}
              className={cn(inputCls, "h-7 flex-1 text-[12px]")}
            />
            <button onClick={() => void snapshot()} disabled={busy} className={cn(btnPrimary, "h-7")}>
              {busy ? <Spinner size={10} /> : <Camera size={11} />}
              {t("vcs.snapshot")}
            </button>
            <button
              onClick={() => setSnapOpen(false)}
              className={cn(btnGhost, "h-7 px-1.5")}
              title={t("common.cancel")}
            >
              <X size={12} />
            </button>
          </div>
        ) : null}
      </div>
    </div>
  );
}

interface Row {
  key: string;
  letter: string;
  path: string;
  staged: boolean;
  tone: string;
}

const TONE: Record<string, string> = {
  A: "text-ok",
  M: "text-warn",
  D: "text-err",
  R: "text-accent",
  C: "text-accent",
  U: "text-err",
  "?": "text-muted",
  "!": "text-faint",
};

// git status --porcelain=v1 -b：首行是 ## 分支，其余每行前两列是 XY 状态码
function parseRows(raw: string): Row[] {
  const out: Row[] = [];
  for (const line of raw.split("\n")) {
    if (!line.trim() || line.startsWith("## ")) continue;
    const x = line.slice(0, 1);
    const y = line.slice(1, 2);
    let p = line.slice(3).trim();
    const arrow = p.indexOf(" -> ");
    if (arrow >= 0) p = p.slice(arrow + 4);
    if (p.startsWith('"') && p.endsWith('"')) p = p.slice(1, -1);
    const stagedMark = x !== " " && x !== "?";
    const letter = stagedMark ? x : y !== " " ? y : "?";
    out.push({
      key: `${line}|${p}`,
      letter,
      path: p,
      staged: stagedMark,
      tone: TONE[letter] || "text-muted",
    });
  }
  return out;
}

function StatusTab({
  data,
  error,
  loading,
  onRetry,
  onPick,
}: {
  data: VcsStatusInfo | null;
  error: VcsError | null;
  loading: boolean;
  onRetry: () => void;
  onPick: (path: string, staged: boolean) => void;
}) {
  const t = useStore((s) => s.t);
  if (loading && !data) return <LoadingRow />;
  if (error) return <ErrorRow message={error.message} onRetry={onRetry} />;
  const rows = parseRows(data?.raw || "");

  return (
    <div className="flex h-full min-h-0 flex-col gap-2">
      <div className="flex shrink-0 flex-wrap items-center gap-2 rounded-[10px] border border-line bg-sunken px-2.5 py-1.5">
        <GitBranch size={12} className="shrink-0 text-accent" />
        <span className="min-w-0 truncate font-mono text-[12px] text-fg" title={data?.branch}>
          {data?.branch || "—"}
        </span>
        {data?.upstream ? (
          <span className="min-w-0 truncate font-mono text-[11px] text-faint" title={data.upstream}>
            {data.upstream}
          </span>
        ) : null}
        {data?.clean ? (
          <Pill tone="ok" className="ml-auto">
            {t("vcs.clean")}
          </Pill>
        ) : null}
      </div>

      {rows.length === 0 ? (
        <EmptyState text={t("vcs.noChanges")} />
      ) : (
        <ul className="min-h-0 flex-1 space-y-px overflow-y-auto">
          {rows.map((r) => (
            <li key={r.key}>
              <button
                onClick={() => onPick(r.path, r.staged)}
                className="flex w-full items-center gap-2 rounded-[8px] px-2 py-1 text-left text-[12px] text-muted transition-colors hover:bg-raised hover:text-fg"
              >
                <span className={cn("w-4 shrink-0 text-center font-mono text-[11.5px] font-semibold", r.tone)}>
                  {r.letter}
                </span>
                <span className="min-w-0 flex-1 truncate font-mono text-[11.5px]" title={r.path}>
                  {r.path}
                </span>
                {r.staged ? <Pill tone="accent">{t("vcs.staged")}</Pill> : null}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function DiffTab({
  data,
  error,
  loading,
  onRetry,
  path,
  staged,
  setStaged,
  clearPath,
  onBack,
}: {
  data: VcsDiff | null;
  error: VcsError | null;
  loading: boolean;
  onRetry: () => void;
  path: string | null;
  staged: boolean;
  setStaged: (v: boolean) => void;
  clearPath: () => void;
  onBack: () => void;
}) {
  const t = useStore((s) => s.t);
  const raw = data?.diff ?? "";
  const capped = raw.length > MAX_DIFF_CHARS;
  const body = capped ? raw.slice(0, MAX_DIFF_CHARS) : raw;
  const lines = body.split("\n");

  return (
    <div className="flex h-full min-h-0 flex-col gap-2">
      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
        <button
          onClick={onBack}
          className={cn(btnGhost, "shrink-0 border border-line bg-surface px-1.5 py-0.5 text-[11.5px]")}
          title={t("vcs.back")}
        >
          <ArrowLeft size={12} />
          {t("vcs.back")}
        </button>
        <div className="inline-flex rounded-lg border border-line bg-sunken p-0.5">
          <button
            onClick={() => setStaged(false)}
            className={cn(
              "rounded-[7px] px-2 py-0.5 text-[11.5px] transition-colors",
              !staged ? "bg-raised text-fg shadow-raise" : "text-faint hover:text-muted",
            )}
          >
            {t("vcs.status")}
          </button>
          <button
            onClick={() => setStaged(true)}
            className={cn(
              "rounded-[7px] px-2 py-0.5 text-[11.5px] transition-colors",
              staged ? "bg-raised text-fg shadow-raise" : "text-faint hover:text-muted",
            )}
          >
            {t("vcs.staged")}
          </button>
        </div>
        {path ? (
          <span className="flex min-w-0 items-center gap-1 rounded-md border border-line bg-surface px-1.5 py-0.5">
            <span className="min-w-0 truncate font-mono text-[10.5px] text-muted" title={path}>
              {path}
            </span>
            <button onClick={clearPath} className="shrink-0 text-faint hover:text-fg" title={t("common.close")}>
              <X size={10} />
            </button>
          </span>
        ) : null}
      </div>

      {loading && !data ? (
        <LoadingRow />
      ) : error ? (
        <ErrorRow message={error.message} onRetry={onRetry} />
      ) : !body.trim() ? (
        <EmptyState text={t("vcs.noChanges")} />
      ) : (
        <>
          <div className="min-h-0 flex-1 overflow-auto rounded-[10px] border border-line bg-sunken">
            <pre className="!m-0 overflow-visible border-0 bg-transparent !p-0 font-mono text-[11.5px] leading-[1.5]">
              {lines.map((ln, i) => (
                <div key={i} className={cn("whitespace-pre px-2", diffLineCls(ln))}>
                  {ln === "" ? "\u00a0" : ln}
                </div>
              ))}
            </pre>
          </div>
          {capped ? (
            <div className="text-[11px] text-warn">{t("files.truncated", { n: lines.length })}</div>
          ) : null}
        </>
      )}
    </div>
  );
}

function diffLineCls(ln: string): string {
  if (ln.startsWith("++")) return "bg-ok/10 text-ok";
  if (ln.startsWith("--")) return "bg-err-soft text-err";
  if (ln.startsWith("+")) return "bg-ok/10 text-ok";
  if (ln.startsWith("-")) return "bg-err-soft text-err";
  if (ln.startsWith("@@")) return "bg-raised text-accent";
  if (ln.startsWith("diff ") || ln.startsWith("index ") || ln.startsWith("similarity") || ln.startsWith("new file") || ln.startsWith("deleted file"))
    return "text-faint";
  return "text-muted";
}

function LogTab({
  data,
  error,
  loading,
  onRetry,
  onPush,
  onDelete,
  onCancelDelete,
  onConfirmDelete,
  confirmHash,
  confirmEl,
  busy,
}: {
  data: { commits: VcsCommit[] } | null;
  error: VcsError | null;
  loading: boolean;
  onRetry: () => void;
  onPush: () => void;
  onDelete: (hash: string, el: HTMLElement) => void;
  onCancelDelete: () => void;
  onConfirmDelete: (hash: string) => void;
  confirmHash: string | null;
  confirmEl: HTMLElement | null;
  busy: boolean;
}) {
  const t = useStore((s) => s.t);
  if (loading && !data) return <LoadingRow />;
  if (error) return <ErrorRow message={error.message} onRetry={onRetry} />;
  const commits = data?.commits ?? [];
  if (!commits.length) return <EmptyState text={t("panel.empty")} />;
  return (
    <ul className="h-full space-y-1 overflow-y-auto">
      {commits.map((c) => (
        <li key={c.hash || c.short} className="group relative rounded-[8px] border border-line bg-sunken px-2 py-1.5">
          <div className="flex items-start gap-2">
            <GitCommitHorizontal size={11} className="mt-[3px] shrink-0 text-faint" />
            <div className="min-w-0 flex-1">
              <div className="truncate text-[12px] text-fg" title={c.subject}>
                {c.subject}
              </div>
              <div className="mt-0.5 flex items-center gap-1.5 font-mono text-[10.5px] text-faint">
                <span className="text-accent">{c.short}</span>
                <span className="truncate">{c.author}</span>
                <span className="shrink-0">·</span>
                <span className="shrink-0">{c.when}</span>
              </div>
            </div>
            {c.pushed ? (
              <span className="shrink-0 px-1.5 py-0.5 text-[11px] text-faint" title={t("vcs.alreadyPushed")}>
                ✓ {t("vcs.pushed")}
              </span>
            ) : (
              <button
                onClick={onPush}
                disabled={busy}
                title={t("vcs.pushHistory")}
                className={cn(btnGhost, "shrink-0 px-1.5 py-0.5 text-[11px] text-muted hover:text-accent")}
              >
                <ArrowUpToLine size={11} />
                {t("vcs.push")}
              </button>
            )}
            <button
              type="button"
              disabled={busy}
              onClick={(ev) => onDelete(c.hash, ev.currentTarget)}
              title={t("vcs.deleteLog")}
              aria-label={t("vcs.deleteLog")}
              className={cn(btnGhost, "shrink-0 px-1 py-0.5 text-faint opacity-0 transition-opacity group-hover:opacity-100 focus:opacity-100 hover:text-err")}
            >
              <Trash2 size={11} />
            </button>
          </div>
          {confirmHash === c.hash ? (
            <ConfirmPopover
              anchorEl={confirmEl}
              message={<p className="mb-2 text-[11.5px] leading-snug text-muted">{t("vcs.confirmDeleteLog")}</p>}
              onCancel={onCancelDelete}
              onConfirm={() => onConfirmDelete(c.hash)}
              cancelLabel={t("common.cancel")}
              deleteLabel={t("common.delete")}
              width={224}
            />
          ) : null}
        </li>
      ))}
    </ul>
  );
}

function LoadingRow() {
  const t = useStore((s) => s.t);
  return (
    <div className="flex items-center justify-center gap-2 py-8 text-[12px] text-faint">
      <Spinner />
      {t("panel.loading")}
    </div>
  );
}

function ErrorRow({ message, onRetry }: { message: string; onRetry: () => void }) {
  const t = useStore((s) => s.t);
  return (
    <div className="flex items-center gap-2 rounded-[10px] border border-err/40 bg-err-soft px-2.5 py-1.5 text-[11.5px] text-err">
      <span className="min-w-0 flex-1 truncate" title={message}>
        {t("common.error")} · {message}
      </span>
      <button onClick={() => onRetry()} className={cn(btnGhost, "shrink-0 px-1.5 text-err")}>
        <RefreshCw size={11} />
        {t("panel.retry")}
      </button>
    </div>
  );
}
