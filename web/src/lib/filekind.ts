import { extOf } from "./format";

/**
 * 右侧预览与文件抽屉共用的一份文件分类：命中任何一种都不再只看 /api/fs/file
 * （那里对二进制只会回"二进制"），各自走自己的渲染或取原始字节的通路。
 */
export type FileKind =
  | "markdown"
  | "html"
  | "image"
  | "pdf"
  | "audio"
  | "video"
  | "docx"
  | "sheet"
  | "ppt"
  | "text"
  | "other";

const IMAGE_EXT = ["png", "jpg", "jpeg", "gif", "webp", "svg", "avif"];
// 浏览器 <audio>/<video> 解得了的容器。mkv/avi 这类不列：能装上，但放不出来，
// 不如让人拿到下载按钮。
const AUDIO_EXT = ["mp3", "wav", "ogg", "oga", "opus", "flac"];
const VIDEO_EXT = ["mp4", "webm", "mov", "m4v", "ogv"];
// xls（旧的二进制格式）SheetJS 其实解得动，一并走同一个查看器。
const SHEET_EXT = ["xlsx", "xls", "csv"];
// ppt 是老式二进制容器，zip 都解不开；只认 pptx，ppt 落到 other 给下载。
const PPT_EXT = ["pptx"];

// blob 里的图片文件名是一串 sha256，同目录还混着被截断的文本溢出，所以没有后缀时只有
// part 自己带的 mime 分得开这两种。mime 只在路径给不出后缀时参与判断。
export function kindOf(path: string, mime = ""): FileKind {
  const ext = extOf(path);
  if (!ext && mime) {
    const base = mime.split("/")[0];
    const sub = mime.split("/")[1] || "";
    if (base === "image") return "image";
    if (base === "audio") return "audio";
    if (base === "video") return "video";
    if (sub === "pdf") return "pdf";
  }
  if (ext === "md" || ext === "mdx") return "markdown";
  if (ext === "html" || ext === "htm") return "html";
  if (IMAGE_EXT.includes(ext)) return "image";
  if (ext === "pdf") return "pdf";
  if (AUDIO_EXT.includes(ext)) return "audio";
  if (VIDEO_EXT.includes(ext)) return "video";
  if (ext === "docx") return "docx";
  if (SHEET_EXT.includes(ext)) return "sheet";
  if (PPT_EXT.includes(ext)) return "ppt";
  if (ext === "txt" || ext === "log") return "text";
  return "other";
}

/** 走原始字节（rawURL/前端解析）的类别，其余的要先过一遍 /api/fs/file 取文本。 */
export function usesRawBytes(kind: FileKind): boolean {
  return kind === "image" || kind === "pdf" || kind === "audio" || kind === "video" || kind === "docx" || kind === "sheet" || kind === "ppt";
}

// write/edit 落盘后自动顶开右侧预览的扩展名：文档类格式全覆盖，代码/配置文件
// 不弹（模型一轮里常写十几个 .ts，弹面板就成了干扰）。
const AUTO_PREVIEW_EXT = [
  "md", "mdx", "txt", "log", "html", "htm", "pdf", "docx", "xlsx", "xls", "csv", "pptx",
  ...IMAGE_EXT, ...AUDIO_EXT, ...VIDEO_EXT,
];

export function autoPreviewable(path: string): boolean {
  return AUTO_PREVIEW_EXT.includes(extOf(path));
}
