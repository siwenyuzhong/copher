"use client";

import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Download, ExternalLink, X, ZoomIn, ZoomOut } from "lucide-react";
import { cn } from "./ui";
import { openExternal } from "@/lib/desktop";
import { nameOf, rawURL } from "@/lib/media";
import { useStore } from "@/store/useStore";

// 图片弹窗预览：点聊天里或预览列里的图片顶出这一层。portal 到 body、压在全屏预览
// （z-50）上面，理由同 FullscreenOverlay：右侧那一列的入场动画带 transform，会把
// position:fixed 圈在 440px 里。
//
// 去浏览器只留工具栏这一颗显式按钮（一次 openExternal）。图片本身不再是
// <a target=_blank>：壳里那条锚点和 openExternal 会各开一页，用户拿到两个标签页。
export function ImageLightbox() {
  const lightbox = useStore((s) => s.lightbox);
  const close = useStore((s) => s.closeLightbox);
  const t = useStore((s) => s.t);
  const toast = useStore((s) => s.toast);
  const [actual, setActual] = useState(false);

  // 换一张图不带着上一张的缩放跑
  useEffect(() => setActual(false), [lightbox?.path]);

  useEffect(() => {
    if (!lightbox) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") close();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [lightbox, close]);

  if (!lightbox || typeof document === "undefined") return null;
  const url = rawURL(lightbox.path, lightbox.mime ?? undefined);
  // blob 那份路径没有后缀，下载名按 mime 补一个，否则存下来是个打不开的文件
  const name = nameOf(lightbox.path, lightbox.mime ?? undefined);
  const tool = "rounded-lg p-1.5 text-white/70 transition-colors hover:bg-white/10 hover:text-white";

  return createPortal(
    <div className="fixed inset-0 z-[60] flex flex-col bg-black/85">
      <div className="flex h-11 shrink-0 items-center gap-1 px-3">
        <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-white/75" title={lightbox.path}>
          {lightbox.name}
        </span>
        <button
          onClick={() => setActual((v) => !v)}
          className={tool}
          title={t(actual ? "preview.zoomFit" : "preview.zoomActual")}
        >
          {actual ? <ZoomOut size={15} /> : <ZoomIn size={15} />}
        </button>
        <button onClick={() => void openExternal(url)} className={tool} title={t("preview.openExternal")}>
          <ExternalLink size={15} />
        </button>
        <a
          href={url}
          download={name}
          onClick={() => toast(t("preview.downloadStarted", { name }), "success")}
          className={tool}
          title={t("preview.download")}
        >
          <Download size={15} />
        </a>
        <button onClick={close} className={tool} title={t("common.close")}>
          <X size={15} />
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        <div
          className="flex min-h-full min-w-full items-center justify-center p-4"
          onClick={(e) => {
            if (e.target === e.currentTarget) close();
          }}
        >
          <img
            src={url}
            alt={lightbox.name}
            onClick={() => setActual((v) => !v)}
            className={cn(
              "rounded-[6px]",
              actual
                ? "max-w-none cursor-zoom-out"
                : "max-h-[calc(100dvh-76px)] max-w-full cursor-zoom-in object-contain",
            )}
          />
        </div>
      </div>
    </div>,
    document.body,
  );
}