"use client";

import { useEffect, useState } from "react";
import { Download, ExternalLink, RefreshCw } from "lucide-react";
import { Markdown } from "./Markdown";
import { btnGhost, cn, Spinner } from "./ui";
import { kindOf, usesRawBytes, type FileKind } from "@/lib/filekind";
import { openExternal } from "@/lib/desktop";
import { extOf, langOfPath } from "@/lib/format";
import { rawURL } from "@/lib/media";
import { useStore } from "@/store/useStore";
import type { FsFile } from "@/lib/types";

// 单个预览区间的高度：侧栏里受 440px 窄列约束保持紧凑；fill 交给调用方的弹性容器
// 铺满剩余高度；全屏时几乎占满视口。
function bodyH(full: boolean | undefined, fill: boolean | undefined): string {
  if (fill) return "min-h-0 flex-1";
  return full ? "max-h-[calc(100vh-190px)]" : "max-h-[52vh]";
}

/**
 * 一个文件的正文渲染：右侧预览面板与文件抽屉共用，同一份格式识别与降级策略。
 * 文本类（markdown/html/text/other）的内容由调用方从 /api/fs/file 取好传进来；
 * 媒体与 office 文档自己按 rawURL 取原始字节解析。
 */
export function FileRender({
  path,
  data,
  loading,
  error,
  onRetry,
  full,
  fill,
  mime,
}: {
  path: string;
  data: FsFile | null;
  loading: boolean;
  error: string | null;
  onRetry: () => void;
  full?: boolean;
  fill?: boolean;
  // 没有后缀的那份（图片字节落在 blobs 目录里，名字是 sha256）只能靠 part 自带的 mime
  // 判格式；有后缀的调用方不传，kindOf 自己从路径判
  mime?: string;
}) {
  const t = useStore((s) => s.t);
  const openLightbox = useStore((s) => s.openLightbox);
  // 草稿态（还没发出第一条消息）没有会话可引，浏览根只能由调用方交代给服务端
  const root = useStore((s) => (s.current?.location ? "" : s.draft.location || ""));
  const raw = (target: string, mime?: string) =>
    root ? rawURL(target, mime, undefined, root) : rawURL(target, mime);
  const name = path.split("/").pop() || path;
  const kind = kindOf(path, mime);
  const needsText = !usesRawBytes(kind);
  const [imgErr, setImgErr] = useState(false);
  // 同一格接着看下一个文件时，不该还挂着上一份的失败
  useEffect(() => setImgErr(false), [path]);

  if (loading && !data)
    return (
      <div className="flex items-center justify-center gap-2 py-6 text-[12px] text-faint">
        <Spinner />
        {t("panel.loading")}
      </div>
    );
  if (needsText && error) return <ErrorRow message={error} onRetry={onRetry} retryLabel={t("panel.retry")} />;

  switch (kind) {
    case "image":
      if (imgErr)
        return <ErrorRow message={t("preview.imageFailed")} onRetry={() => setImgErr(false)} retryLabel={t("panel.retry")} />;
      return (
        // 点开的是弹窗放大层，不是新标签页：以前这里是 <a target=_blank>，壳里锚点
        // 和 openExternal 会各开一页，系统浏览器里落下两个标签。去浏览器只留预览
        // 面板工具栏和弹窗里那两颗显式按钮。
        <button
          type="button"
          onClick={() => openLightbox(path, mime, name)}
          title={t("preview.clickToZoom")}
          className={cn("block w-full cursor-zoom-in", fill && "min-h-0 flex-1")}
        >
          <img
            src={raw(path, mime)}
            alt={name}
            onError={() => setImgErr(true)}
            className={cn(
              "w-full rounded-[8px] border border-line bg-sunken object-contain",
              fill ? "h-full max-h-full" : full ? "max-h-[calc(100vh-190px)]" : "max-h-64",
            )}
          />
        </button>
      );
    case "pdf":
      // 交给 WKWebView / WebView2 自带的 PDF 查看器：自己渲染 PDF 要拖进几 MB 的 wasm。
      return (
        <iframe
          src={raw(path, mime)}
          title={name}
          className={cn(
            "w-full rounded-[8px] border border-line bg-sunken",
            fill ? "min-h-0 flex-1" : full ? "h-[calc(100vh-150px)]" : "h-[58vh]",
          )}
        />
      );
    case "audio":
      // 音频没有画面可放大，全屏时把这条控制条摆正就行，别孤零零卡在顶上
      return <audio src={raw(path, mime)} controls className={cn("w-full", fill && "self-center")} />;
    case "video":
      return (
        <video
          src={raw(path, mime)}
          controls
          className={cn(
            "w-full rounded-[8px] border border-line bg-black object-contain",
            fill ? "min-h-0 flex-1" : full ? "max-h-[calc(100vh-190px)]" : "max-h-64",
          )}
        />
      );
    case "docx":
      return <DocxView path={path} full={full} fill={fill} />;
    case "sheet":
      return <SheetView path={path} full={full} fill={fill} />;
    case "ppt":
      return <PptView path={path} full={full} fill={fill} />;
    default:
      break;
  }

  // 文本类：/api/fs/file 失败在上面已经返回，这里只剩 二进制 / 正文 两支
  if (data?.binary)
    return (
      <div className="flex flex-wrap items-center gap-2 rounded-[10px] border border-line bg-sunken px-2.5 py-2 text-[12px] text-muted">
        <span>{t("files.binary")}</span>
        <span className="ml-auto flex items-center gap-1">
          <button
            onClick={() => void openExternal(raw(path))}
            className={cn(btnGhost, "shrink-0 px-1.5")}
            title={t("preview.openExternal")}
          >
            <ExternalLink size={12} />
          </button>
          <a href={raw(path)} download={name} className={cn(btnGhost, "shrink-0 px-1.5")} title={path}>
            <Download size={12} />
          </a>
        </span>
      </div>
    );

  const text = data?.content ?? "";
  if (kind === "html")
    // 沙箱里没有同源：脚本可以跑（图表要渲染），但碰不到本页的 origin 与 token。
    return (
      <iframe
        title={name}
        srcDoc={text}
        sandbox="allow-scripts"
        className={cn(
          "w-full rounded-[8px] border border-line bg-white",
          fill ? "min-h-0 flex-1" : full ? "h-[calc(100vh-150px)]" : "h-[52vh]",
        )}
      />
    );
  if (kind === "markdown")
    return (
      <div
        className={cn(
          "overflow-y-auto rounded-panel border border-line bg-surface px-3.5 py-3",
          bodyH(full, fill),
        )}
      >
        <Markdown text={text} />
      </div>
    );
  return (
    <div className={cn("overflow-y-auto", bodyH(full, fill))}>
      <CodeView path={path} text={text} />
    </div>
  );
}

// 复用 Markdown 的 CodeBlock（rehype-highlight 已经全局配好 hljs 配色），
// 比自己再挂一遍 highlight.js 便宜得多。围栏长度取正文里最长反引号串 +1，避免被内容截断。
export function CodeView({ path, text }: { path: string; text: string }) {
  const ext = extOf(path);
  const asMarkdown = ext === "md" || ext === "mdx";
  if (asMarkdown) return <Markdown text={text} />;
  const fence = "`".repeat(Math.max(3, longestBacktickRun(text) + 1));
  return <Markdown text={`${fence}${langOfPath(path)}\n${text}\n${fence}`} />;
}

function longestBacktickRun(s: string): number {
  let max = 0;
  let cur = 0;
  for (const ch of s) {
    if (ch === "`") {
      cur++;
      if (cur > max) max = cur;
    } else cur = 0;
  }
  return max;
}

// docx 没有浏览器原生渲染器：mammoth 转成 HTML 再显示。mammoth 连 jszip 有一兆多，
// 加上只在真打开时才用到的 xlsx / jszip，全部动态 import，不垫进首屏。
function DocxView({ path, full, fill }: { path: string; full?: boolean; fill?: boolean }) {
  const t = useStore((s) => s.t);
  const [html, setHtml] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let live = true;
    setError(null);
    setHtml(null);
    (async () => {
      try {
        const [mammoth, { default: purify }] = await Promise.all([import("mammoth"), import("dompurify")]);
        const res = await fetch(rawURL(path));
        if (!res.ok) throw new Error(`${res.status}`);
        const { value } = await mammoth.convertToHtml({ arrayBuffer: await res.arrayBuffer() });
        if (!live) return;
        // 文档内容属于工作区里的文件，也可能是 agent 刚写出来的：留结构和文本，
        // 不留任何能带脚本的东西。
        setHtml(purify.sanitize(value, { USE_PROFILES: { html: true } }));
      } catch (e) {
        if (live) setError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => {
      live = false;
    };
  }, [path, attempt]);

  if (error)
    return <ErrorRow message={error} onRetry={() => setAttempt((n) => n + 1)} retryLabel={t("panel.retry")} />;
  if (!html)
    return (
      <div className="flex items-center justify-center gap-2 py-6 text-[12px] text-faint">
        <Spinner />
        {t("panel.loading")}
      </div>
    );
  return (
    <div
      className={cn("docx overflow-y-auto rounded-[8px] border border-line bg-sunken px-3 py-2 text-[12.5px] leading-relaxed", bodyH(full, fill))}
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
}

// 电子表格（xlsx/xls/csv）：SheetJS 在前端解析，每个工作表一张表。同样是动态 import。
function SheetView({ path, full, fill }: { path: string; full?: boolean; fill?: boolean }) {
  const t = useStore((s) => s.t);
  const [sheets, setSheets] = useState<{ name: string; html: string }[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let live = true;
    setError(null);
    setSheets(null);
    (async () => {
      try {
        const [XLSX, { default: purify }] = await Promise.all([import("xlsx"), import("dompurify")]);
        const res = await fetch(rawURL(path));
        if (!res.ok) throw new Error(`${res.status}`);
        // csv 是文本，别把字节直接交给 SheetJS：它按 latin1 解，中文就成了乱码。先按
        // UTF-8 解码成字符串再解析，BOM 也顺手去掉——否则它赖在第一个表头单元格里。
        const asText = extOf(path) === "csv";
        const input = asText ? (await res.text()).replace(/^\uFEFF/, "") : await res.arrayBuffer();
        const wb = XLSX.read(input, { type: asText ? "string" : "array" });
        const out = wb.SheetNames.map((name) => ({
          name,
          // sheet_to_html 只产表格标签，没有可执行的东西；照 docx 的规矩再过一遍 sanitize
          html: purify.sanitize(XLSX.utils.sheet_to_html(wb.Sheets[name] ?? {}), {
            USE_PROFILES: { html: true },
          }),
        }));
        if (!live) return;
        setSheets(out);
      } catch (e) {
        if (live) setError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => {
      live = false;
    };
  }, [path, attempt]);

  if (error)
    return <ErrorRow message={error} onRetry={() => setAttempt((n) => n + 1)} retryLabel={t("panel.retry")} />;
  if (!sheets)
    return (
      <div className="flex items-center justify-center gap-2 py-6 text-[12px] text-faint">
        <Spinner />
        {t("panel.loading")}
      </div>
    );
  if (!sheets.length) return <div className="px-1 py-4 text-center text-[12px] text-faint">{t("files.empty")}</div>;
  return (
    <div className={cn("space-y-3 overflow-y-auto", bodyH(full, fill))}>
      {sheets.map((s) => (
        <div key={s.name} className="rounded-[8px] border border-line bg-sunken">
          <div className="border-b border-line px-2.5 py-1 font-mono text-[11px] text-muted">{s.name}</div>
          <div
            className="sheets overflow-x-auto px-2 py-1.5 text-[11.5px]"
            dangerouslySetInnerHTML={{ __html: s.html }}
          />
        </div>
      ))}
    </div>
  );
}

// pptx 是 zip 装的 XML，浏览器没有原生渲染器，完整还原版式要引几百 KB 的渲染引擎，
// 不值。这里只把每页幻灯片的文字 run（<a:t>）按顺序抽出来读内容；要看版式就开外部。
function PptView({ path, full, fill }: { path: string; full?: boolean; fill?: boolean }) {
  const t = useStore((s) => s.t);
  const [slides, setSlides] = useState<string[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let live = true;
    setError(null);
    setSlides(null);
    (async () => {
      try {
        const { default: JSZip } = await import("jszip");
        const res = await fetch(rawURL(path));
        if (!res.ok) throw new Error(`${res.status}`);
        const zip = await JSZip.loadAsync(await res.arrayBuffer());
        const names: { n: string; i: number }[] = [];
        for (const n of Object.keys(zip.files)) {
          const m = /^ppt\/slides\/slide(\d+)\.xml$/.exec(n);
          if (m) names.push({ n, i: Number(m[1]) });
        }
        names.sort((a, b) => a.i - b.i);
        const out: string[] = [];
        for (const { n } of names) {
          const f = zip.file(n);
          if (!f) continue;
          const xml = await f.async("string");
          const texts = [...xml.matchAll(/<a:t>([\s\S]*?)<\/a:t>/g)].map((m) => decodeXml(m[1]));
          out.push(texts.join("\n"));
        }
        if (!live) return;
        if (!out.length) throw new Error("no slides");
        setSlides(out);
      } catch (e) {
        if (live) setError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => {
      live = false;
    };
  }, [path, attempt]);

  if (error)
    return <ErrorRow message={error} onRetry={() => setAttempt((n) => n + 1)} retryLabel={t("panel.retry")} />;
  if (!slides)
    return (
      <div className="flex items-center justify-center gap-2 py-6 text-[12px] text-faint">
        <Spinner />
        {t("panel.loading")}
      </div>
    );
  return (
    <div className={cn("space-y-2 overflow-y-auto", bodyH(full, fill))}>
      {slides.map((text, i) => (
        <div key={i} className="rounded-[8px] border border-line bg-sunken px-3 py-2">
          <div className="mb-1 font-mono text-[10.5px] text-faint">{t("preview.slide", { n: i + 1 })}</div>
          <div className="whitespace-pre-wrap break-words text-[12.5px] leading-relaxed text-fg">
            {text || t("preview.emptySlide")}
          </div>
        </div>
      ))}
    </div>
  );
}

function decodeXml(s: string): string {
  return s
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'")
    .replace(/&amp;/g, "&");
}

export function ErrorRow({ message, onRetry, retryLabel }: { message: string; onRetry: () => void; retryLabel: string }) {
  const t = useStore((s) => s.t);
  return (
    <div className="flex items-center gap-2 rounded-[10px] border border-err/40 bg-err-soft px-2.5 py-1.5 text-[11.5px] text-err">
      <span className="min-w-0 flex-1 truncate" title={message}>
        {t("common.error")} · {message}
      </span>
      <button onClick={() => onRetry()} className={cn(btnGhost, "shrink-0 px-1.5 text-err")}>
        <RefreshCw size={11} />
        {retryLabel}
      </button>
    </div>
  );
}

export type { FileKind };
