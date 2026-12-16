"use client";

import { useState } from "react";
import { ArrowUp, Check, Copy, Download, ExternalLink, FileText, FolderTree, Maximize2, Minimize2, RefreshCw, ShieldCheck } from "lucide-react";
import { FileRender } from "../FileRender";
import { FullscreenOverlay, useFullscreenPreview } from "../FullscreenPreview";
import { btnGhost, cn, EmptyState } from "../ui";
import { api } from "@/lib/api";
import { useFetch } from "@/lib/useFetch";
import { rawURL, nameOf, sidParam } from "@/lib/media";
import { openExternal } from "@/lib/desktop";
import { treeTarget } from "@/lib/fs";
import { kindOf, usesRawBytes } from "@/lib/filekind";
import { fmtBytes, langOfPath } from "@/lib/format";
import { useStore } from "@/store/useStore";
import type { FsFile } from "@/lib/types";

// 单次最多取这么多行：抽屉宽度有限，再多也只是让浏览器排版卡顿（与 FilesPanel 同策）
const PREVIEW_LINES = 1200;

// 生成文件的浏览器式预览：一条地址栏摆事实（路径、大小、行数），正文按格式渲染
// （markdown、代码、html、pdf、图片、音视频、word/excel/ppt……与文件抽屉共用同一套
// FileRender）。由 store 在 write/edit 落盘后自动顶开，也支持点击聊天里的路径打开。
// 全屏查看把同一份内容顶到 fixed 遮罩里，Esc 或还原按钮退出。
export function PreviewPanel() {
  const t = useStore((s) => s.t);
  const toast = useStore((s) => s.toast);
  const path = useStore((s) => s.previewFile);
  // 聊天里那张图递过来的类型提示：blob 的名字是 sha256，光看路径判不出它是图
  const mime = useStore((s) => s.previewMime) || "";
  // 服务端拿当前会话的记录作为项目外的读取边界：点了什么，就是这次对话里出现过什么
  const sid = useStore((s) => s.currentID) || "";
  const openTree = useStore((s) => s.openTree);
  const workdir = useStore((s) => s.workdir);
  const [copied, setCopied] = useState(false);
  const { full, toggle } = useFullscreenPreview(path);

  const kind = path ? kindOf(path, mime) : null;
  const needsText = kind ? !usesRawBytes(kind) : false;
  // html 取全量：iframe 里渲染的是文档本身，按行截断会切掉尾部的 <script>/<style>，
  // 生成的手册正文常由尾部脚本注入，截了就是整页空白。服务端仍有 2MB 上限兜底。
  const limit = kind === "html" ? "" : `&limit=${PREVIEW_LINES}`;
  const file = useFetch<FsFile>(
    path && needsText
      ? `/api/fs/file?path=${encodeURIComponent(path)}${sidParam(sid)}&offset=1${limit}`
      : null,
    [path, sid],
  );


  if (!path) return <EmptyState icon={<FileText size={18} className="text-line-strong" />} text={t("preview.noFile")} />;

  // 下载名要带上类型：blob 那份路径根本没有后缀，照着路径下载下来是个打不开的文件
  const name = nameOf(path, mime);
  const shownLines = file.data ? file.data.content.split("\n").length : 0;

  const copyText = async () => {
    try {
      // 复制要整份正文，不是预览取到的那 1200 行：不传 limit 就是全量（handlers.go:653）
      const whole = await api<FsFile>(`/api/fs/file?path=${encodeURIComponent(path)}${sidParam(sid)}`);
      await navigator.clipboard.writeText(whole.content);
      setCopied(true);
      setTimeout(() => setCopied(false), 1400);
    } catch (e) {
      toast(String((e as Error)?.message || e), "error");
    }
  };

  // 只有取得到正文的格式才谈得上复制：图片/pdf/office 的"正文"根本不存在
  const canCopy = needsText && !!file.data && !file.data.binary;

  // C 列可拖拽变窄：这一条默认单行，7 颗 shrink-0 按钮在窄列里会把路径压到 0 后
  // 继续往外挤。改成可换行，路径窄到一定程度就独占一行，按钮整体落到下一行。
  const bar = (
    <div className="flex flex-wrap items-center gap-1.5 rounded-[10px] border border-line bg-sunken px-2 py-1.5">
      <ShieldCheck size={12} className="shrink-0 text-ok" />
      <span className="min-w-[5rem] flex-1 truncate font-mono text-[11.5px] text-muted" title={path}>
        {path}
      </span>
      {canCopy ? (
        <button onClick={() => void copyText()} className={cn(btnGhost, "shrink-0 px-1.5")} title={t("preview.copyText")}>
          {copied ? <Check size={12} className="text-ok" /> : <Copy size={12} />}
        </button>
      ) : null}
      {/* 返回上一级：预览完一个文件，最常去的下一步就是它所在的目录。以父目录为树根、
          仍定位到这个文件 —— 树里的 ↑ 还能接着往上走。 */}
      <button
        onClick={() => {
          const i = path.lastIndexOf("/");
          openTree(i < 0 ? "" : path.slice(0, i), path);
        }}
        className={cn(btnGhost, "shrink-0 px-1.5")}
        title={t("preview.upDir")}
      >
        <ArrowUp size={12} />
      </button>
      <button
        onClick={() => {
          const { root, focus } = treeTarget(path, workdir);
          openTree(root, focus);
        }}
        className={cn(btnGhost, "shrink-0 px-1.5")}
        title={t("preview.showTree")}
      >
        <FolderTree size={12} />
      </button>
      <button
        onClick={() => void openExternal(rawURL(path, mime, sid))}
        className={cn(btnGhost, "shrink-0 px-1.5")}
        title={t("preview.openExternal")}
      >
        <ExternalLink size={12} />
      </button>
      <a
        href={rawURL(path, mime, sid)}
        download={name}
        onClick={() => toast(t("preview.downloadStarted", { name }), "success")}
        className={cn(btnGhost, "shrink-0 px-1.5")}
        title={t("preview.download")}
      >
        <Download size={12} />
      </a>
      <button onClick={() => file.reload()} className={cn(btnGhost, "shrink-0 px-1.5")} title={t("files.refresh")}>
        <RefreshCw size={12} className={file.loading ? "anim-spin" : undefined} />
      </button>
      <button
        onClick={toggle}
        className={cn(btnGhost, "shrink-0 px-1.5")}
        title={full ? t("preview.exitFullscreen") : t("preview.fullscreen")}
      >
        {full ? <Minimize2 size={12} /> : <Maximize2 size={12} />}
      </button>
    </div>
  );

  const meta = (
    <div className="flex flex-wrap items-center gap-x-2 font-mono text-[10.5px] text-faint">
      <span className="truncate text-muted">{name}</span>
      <span>{t("preview.written")}</span>
      {file.data && !file.data.binary ? (
        <span>
          {fmtBytes(file.data.size)} · {file.data.lines} · {langOfPath(path)}
        </span>
      ) : null}
      {file.data?.truncated ? (
        <span className="text-warn">{t("files.truncated", { n: shownLines })}</span>
      ) : null}
    </div>
  );

  const body = (
    <FileRender
      path={path}
      data={file.data}
      loading={file.loading}
      error={file.error}
      onRetry={file.reload}
      full={full}
      fill
      mime={mime}
    />
  );

  if (!full) {
    return (
      // 铺满侧栏剩余高度：外层是定高的 flex 容器，正文自己滚，不再被 52vh 压成一小块
      <div className="anim-fade flex h-full min-h-0 flex-col gap-2">
        <div className="shrink-0 space-y-2">
          {bar}
          {meta}
        </div>
        {body}
      </div>
    );
  }

  return (
    <FullscreenOverlay>
      <div className="shrink-0 space-y-2">
        {bar}
        {meta}
      </div>
      {body}
    </FullscreenOverlay>
  );
}
