"use client";

import { useEffect, useState } from "react";
import { ArrowUp, Check, Copy, Download, File, FileText, Folder, FolderOpen, Image as ImageIcon, Link2, Maximize2, Minimize2, Music, RefreshCw, Search, Video, X } from "lucide-react";
import { btnGhost, cn, EmptyState, inputCls, Spinner } from "../ui";
import { ErrorRow, FileRender } from "../FileRender";
import { FullscreenOverlay, useFullscreenPreview } from "../FullscreenPreview";
import { useFetch } from "@/lib/useFetch";
import { rawURL, sidParam } from "@/lib/media";
import { kindOf, usesRawBytes } from "@/lib/filekind";
import { fmtBytes, langOfPath, relTime } from "@/lib/format";
import { useStore } from "@/store/useStore";
import { isDesktopNative } from "@/lib/desktop";
import { revealPath } from "@/lib/fs";
import type { FsEntry, FsFile } from "@/lib/types";

// 单次最多取这么多行：抽屉宽度有限，再多也只是让浏览器排版卡顿
const PREVIEW_LINES = 1200;

/**
 * 项目文件浏览：懒加载的目录列表（不是递归树），点目录进入、点文件在下方预览。
 * 浏览位置只在本次挂载内保留 —— 面板重开时回到项目根，符合"临时看一眼"的定位。
 */
export function FilesPanel() {
  const t = useStore((s) => s.t);
  const lang = useStore((s) => s.lang);
  // 服务端的项目外读取边界按当前会话的记录判定，浏览与预览都要带上它
  const sid = useStore((s) => s.currentID) || "";
  // 任务的项目目录：当前会话的工作目录，草稿阶段退回服务端工作区。在某个分类下
  // 新建的任务，location 就是那个分类的目录 —— 这一列跟着它打开，而不是跟着 sidecar
  // 启动时的那个工作区。
  // 草稿（刚「添加工作区」带起来、还没发出第一条消息）时 current 是 null，目录只记在
  // draft.location 上。漏掉这一项就会退到服务端的 serve 目录，面板开在错的根上，
  // 甚至报一个与这条任务毫无关系的「no such file」。
  const location = useStore((s) => s.current?.location || s.draft.location || "");
  const workdir = useStore((s) => s.workdir);
  // 桌面 C 列才铺满、才在半列里预览；手机端设置页是普通滚动区，样式退回原来的紧凑版。
  // 放在 state 里，与服务端预渲染的“还没判定”那一帧保持一致（同 PanelHost）。
  const [desktop, setDesktop] = useState(false);
  useEffect(() => setDesktop(isDesktopNative()), []);
  const root = location || workdir || "";
  const [dir, setDir] = useState(root);
  const [filter, setFilter] = useState("");
  const [file, setFile] = useState<FsEntry | null>(null);

  // 换任务跟着换目录：浏览位置回到那个任务的项目根，而不是上一段的子目录。
  // root 是空串（还没拿到工作区）时不折腾，等它落地再摆正。
  useEffect(() => {
    setDir(root);
    setFile(null);
    setFilter("");
  }, [root]);

  // 草稿（刚「添加工作区」带起来、还没发出第一条消息）没有 sid，服务端就无从知道这个人
  // 正在看哪个目录，工作区外的目录一律判越界。所以草稿态把浏览根一并交出去。
  const draftRoot = sid ? "" : root;
  const list = useFetch<{ path: string; entries: FsEntry[] }>(
    `/api/fs?path=${encodeURIComponent(dir)}${sidParam(sid, draftRoot)}`,
    [dir, sid, draftRoot],
  );
  // 媒体与 office 文档由 FileRender 自己按 rawURL 取字节，其余先取文本预览
  const kind = file ? kindOf(file.path) : null;
  const needsText = kind ? !usesRawBytes(kind) : false;
  // html 取全量：截断会切掉尾部脚本/样式，iframe 里就是一片空白（与 PreviewPanel 同策）
  const limit = kind === "html" ? "" : `&limit=${PREVIEW_LINES}`;
  const preview = useFetch<FsFile>(
    file && needsText
      ? `/api/fs/file?path=${encodeURIComponent(file.path)}${sidParam(sid, draftRoot)}&offset=1${limit}`
      : null,
    [file?.path, sid, draftRoot],
  );

  // 这里始终按绝对路径浏览：一个任务可能落在别的项目目录（分类）里，服务端回的是
  // "它接受的那个根"下的相对路径，而拼回绝对路径才不依赖服务端选中了哪个根。子项、
  // 预览、下载都拿这份绝对路径，切换根目录时也不会串到别的项目上去。
  const normRoot = root.replace(/\/+$/, "");
  const join = (name: string) => (dir ? `${dir.replace(/\/+$/, "")}/${name}` : name);
  const entries = (list.data?.entries ?? []).map((e) => ({ ...e, path: join(e.name) }));
  const needle = filter.trim().toLowerCase();
  const shown = needle ? entries.filter((e) => e.name.toLowerCase().includes(needle)) : entries;

  // 往上不越过项目根：再往上一层可能已经出了这条会话能读的范围。
  const canUp = !!dir && (!normRoot || dir !== normRoot);
  const goUp = () => {
    if (!canUp) return;
    const i = dir.lastIndexOf("/");
    const parent = i <= 0 ? "" : dir.slice(0, i);
    setDir(normRoot && (parent === "" || !parent.startsWith(normRoot)) ? normRoot : parent);
  };

  const openEntry = (e: FsEntry) => {
    if (e.dir) {
      setDir(e.path);
      setFilter("");
    } else {
      setFile(e);
    }
  };

  // 右键在本地文件管理器中显示：目录直接打开、文件在其所在目录里选中。交给服务端
  // resolve 绝对路径并做边界校验，和 TreePanel 右键同一条 /api/fs/reveal。草稿态没有
  // sid，把浏览根一并带过去（与列表/预览用的同一份 root），否则会被判越界。
  const revealEntry = (e: FsEntry) => {
    void revealPath(e.path, draftRoot);
  };

  // 铺满只给桌面 C 列（PanelHost 那条定高宿主）：那里才有 C 区一半这块高度可量。
  // 手机端的设置页是普通滚动区，列表仍是自己的 42vh，所以铺满的那几条类必须由
  // desktop 开关放行，不能无条件写上 —— 否则同一个组件在手机上会得到 h-full
  // 撑不开、flex-1 又顶着 auto 高度的一列，比原样更难看。
  return (
    <div className={cn("anim-fade", desktop ? "flex h-full min-h-0 flex-col gap-2" : "space-y-2")}>
      <div className={cn("flex flex-wrap items-center gap-1.5 rounded-[10px] border border-line bg-sunken px-1.5 py-1", desktop && "shrink-0")}>
        <button
          onClick={goUp}
          disabled={!canUp}
          className={cn(btnGhost, "px-1.5 disabled:opacity-30")}
          title={t("files.up")}
        >
          <ArrowUp size={12} />
        </button>
        <span className="min-w-[5rem] flex-1 truncate font-mono text-[11.5px] text-muted" title={dir || "."}>
          {dir || "/"}
        </span>
        <button
          onClick={() => list.reload()}
          className={cn(btnGhost, "px-1.5")}
          title={t("files.refresh")}
        >
          <RefreshCw size={12} className={list.loading ? "anim-spin" : undefined} />
        </button>
      </div>

      <div className={cn("relative", desktop && "shrink-0")}>
        <Search size={12} className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-faint" />
        <input
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          placeholder={t("panel.filter")}
          className={cn(inputCls, "pl-7 text-[12px]")}
        />
        {filter ? (
          <button
            onClick={() => setFilter("")}
            className="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-1 text-faint hover:text-fg"
            title={t("common.close")}
          >
            <X size={11} />
          </button>
        ) : null}
      </div>

      {list.loading ? (
        <div className={cn("flex items-center justify-center gap-2 py-8 text-[12px] text-faint", desktop && "flex-1")}>
          <Spinner />
          {t("panel.loading")}
        </div>
      ) : list.error ? (
        <ErrorRow message={list.error} onRetry={list.reload} retryLabel={t("panel.retry")} />
      ) : shown.length === 0 ? (
        <div className={cn("flex items-center justify-center", desktop && "flex-1")}>
          <EmptyState
            icon={entries.length ? <Search size={18} /> : <FolderOpen size={18} />}
            text={entries.length ? t("panel.empty") : t("files.empty")}
          />
        </div>
      ) : (
        <ul className={cn("space-y-px overflow-y-auto", desktop ? "min-h-0 flex-1" : "max-h-[42vh]")}>
          {shown.map((e) => (
            <li key={e.path}>
              <button
                onClick={() => openEntry(e)}
                onContextMenu={(ev) => {
                  ev.preventDefault();
                  revealEntry(e);
                }}
                title={t("files.reveal")}
                className={cn(
                  "flex w-full items-center gap-2 rounded-[8px] px-2 py-1 text-left text-[12px] transition-colors",
                  file?.path === e.path ? "bg-accent-soft text-fg" : "text-muted hover:bg-raised hover:text-fg",
                )}
              >
                {e.dir ? (
                  <Folder size={12} className="shrink-0 text-accent" />
                ) : (
                  <File size={12} className="shrink-0 text-faint" />
                )}
                <span className="min-w-0 flex-1 truncate" title={e.name}>
                  {e.name}
                </span>
                {e.symlink ? <Link2 size={11} className="shrink-0 text-faint" /> : null}
                {e.dir ? null : (
                  <span className="shrink-0 font-mono text-[10.5px] text-faint">{fmtBytes(e.size)}</span>
                )}
                <span className="w-16 shrink-0 text-right font-mono text-[10.5px] text-faint">
                  {relTime(e.modified, lang === "zh")}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}

      {file ? (
        <EntryPreview
          entry={file}
          data={preview.data}
          error={preview.error}
          loading={preview.loading}
          onRetry={preview.reload}
          onClose={() => setFile(null)}
          desktop={desktop}
        />
      ) : null}
    </div>
  );
}

function EntryPreview({
  entry,
  data,
  error,
  loading,
  onRetry,
  onClose,
  desktop,
}: {
  entry: FsEntry;
  data: FsFile | null;
  error: string | null;
  loading: boolean;
  onRetry: () => void;
  onClose: () => void;
  // 桌面 C 列里占半列高；手机端仍是随内容走的卡片
  desktop: boolean;
}) {
  const t = useStore((s) => s.t);
  const [copied, setCopied] = useState(false);
  const { full, toggle } = useFullscreenPreview(entry.path);

  const kind = kindOf(entry.path);
  const shownLines = data ? data.content.split("\n").length : 0;

  const copyPath = () => {
    navigator.clipboard.writeText(entry.path).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1400);
    });
  };

  const head = (
    <div className="flex items-center gap-2">
      {kind === "image" ? (
        <ImageIcon size={12} className="shrink-0 text-accent" />
      ) : kind === "audio" ? (
        <Music size={12} className="shrink-0 text-accent" />
      ) : kind === "video" ? (
        <Video size={12} className="shrink-0 text-accent" />
      ) : kind === "other" ? (
        <File size={12} className="shrink-0 text-faint" />
      ) : (
        <FileText size={12} className="shrink-0 text-accent" />
      )}
      <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-fg" title={entry.path}>
        {entry.name}
      </span>
      <button
        onClick={copyPath}
        className="flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] text-faint transition-colors hover:bg-raised hover:text-fg"
        title={t("files.copyPath")}
      >
        {copied ? <Check size={11} className="text-ok" /> : <Copy size={11} />}
        {copied ? t("common.copied") : t("files.copyPath")}
      </button>
      <a
        href={rawURL(entry.path)}
        download
        className="shrink-0 rounded-md p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        title={t("preview.download")}
      >
        <Download size={12} />
      </a>
      <button
        onClick={toggle}
        className="shrink-0 rounded-md p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        title={full ? t("preview.exitFullscreen") : t("preview.fullscreen")}
      >
        {full ? <Minimize2 size={12} /> : <Maximize2 size={12} />}
      </button>
      <button
        onClick={onClose}
        className="shrink-0 rounded-md p-1 text-faint transition-colors hover:bg-raised hover:text-fg"
        title={t("common.close")}
      >
        <X size={11} />
      </button>
    </div>
  );

  const meta = (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 font-mono text-[10.5px] text-faint">
      <span>{fmtBytes(entry.size)}</span>
      {data && !data.binary ? <span>{data.lines} · {langOfPath(entry.path)}</span> : null}
      {data?.truncated ? (
        <span className="text-warn">{t("files.truncated", { n: shownLines })}</span>
      ) : null}
    </div>
  );

  // 全屏时 fill 交给遮罩那一列；半列预览里也铺满那一半 —— 不传就是 52vh，比容器
  // 高或矮都会在卡片里露出一截空白，或让正文自己再裹一层滚动条。手机端那份卡片
  // 没有确定高度，fill 只会把 auto 高度撑成 0，所以只在桌面打开。
  const body = (
    <FileRender
      path={entry.path}
      data={data}
      loading={loading}
      error={error}
      onRetry={onRetry}
      full={full}
      fill={full || desktop}
    />
  );

  if (full) {
    return (
      <FullscreenOverlay>
        <div className="shrink-0 space-y-2">
          {head}
          {meta}
        </div>
        {body}
      </FullscreenOverlay>
    );
  }

  return (
    // 预览钉在列表下方、占 C 区一半：h-1/2 量的是宿主的定高列，列表那一侧是 flex-1，
    // 于是两边各得一半。shrink-0 落在那几行文字上，正文（FileRender 的 fill）吃掉
    // 余下全部，不再按 52vh 截成一小块。手机端的容器没有确定高度，保持原样。
    <div
      className={cn(
        "anim-rise rounded-panel border border-line bg-surface px-2.5 py-2",
        desktop
          ? "flex h-1/2 min-h-0 shrink-0 flex-col gap-1.5 overflow-hidden"
          : "space-y-2",
      )}
    >
      <div className={cn(desktop && "shrink-0 space-y-1")}>
        {head}
        {meta}
      </div>
      {body}
    </div>
  );
}
