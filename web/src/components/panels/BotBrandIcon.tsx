"use client";

// 内置 Bot 的品牌图标：官方图标文件放在 web/public/bot-icons/ 下。
// 静态导出下 public/ 里的文件挂在站点根，故用绝对路径 /bot-icons/*.

type IconProps = { size?: number; className?: string };

const IMAGES: Record<string, string> = {
  opencode: "/bot-icons/opencode.svg",
  codex: "/bot-icons/codex.png",
  antigravity: "/bot-icons/antigravity.png",
  workbuddy: "/bot-icons/workbuddy.png",
  qoder: "/bot-icons/qoder.png",
  "claude-code": "/bot-icons/claude-code.svg",
};

// 是否真有这个 Bot 的品牌图。调用方拿到的 botId 可能来自旧存档里的未知成员，
// 那时 BotBrandIcon 返回 null，直接画会留一个空框，调用方要自己退回默认图标。
export function hasBotBrandIcon(id: string | null | undefined): boolean {
  return !!id && !!IMAGES[id];
}

export function BotBrandIcon({ id, size = 16, className }: IconProps & { id: string }) {
  const image = IMAGES[id];
  if (!image) return null;
  // opencode / qoder 是透明底纯黑图形，深色主题下反白才看得清（见 globals.css）。
  const invert = id === "opencode" || id === "qoder" ? " bot-icon-dark-invert" : "";
  return <img src={image} alt="" width={size} height={size} aria-hidden="true" className={`${className ?? ""}${invert}`} />;
}
