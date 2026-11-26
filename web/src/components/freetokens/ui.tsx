import { useEffect, useState, type CSSProperties } from "react";
import { openExternal } from "@/lib/desktop";

export function ErrorBox({ err }: { err: string | null }) {
  return err ? <div className="ft-errorbox">{err}</div> : null;
}

export function useToast() {
  const [message, setMessage] = useState<string | null>(null);
  useEffect(() => {
    if (!message) return;
    const t = setTimeout(() => setMessage(null), 2500);
    return () => clearTimeout(t);
  }, [message]);
  return {
    toast: setMessage,
    node: message ? <div className="ft-toast">{message}</div> : null,
  };
}

export async function copy(text: string, toast: (m: string) => void) {
  try {
    await navigator.clipboard.writeText(text);
    toast("已复制到剪贴板");
  } catch {
    toast("复制失败");
  }
}

export const msg = (e: unknown) => (e instanceof Error ? e.message : String(e));

// 只给文字上色、不铺底色：浅色主题用深一档的色相，深色主题（color-scheme: dark）
// 自动换成浅一档，同一 provider 在哪套主题里都读得清。
const PALETTE: [string, string][] = [
  ["#1d4ed8", "#93c5fd"],
  ["#15803d", "#86efac"],
  ["#b45309", "#fcd34d"],
  ["#6d28d9", "#c4b5fd"],
  ["#0e7490", "#67e8f9"],
  ["#be185d", "#f9a8d4"],
];
const colorIdx = new Map<string, number>();
export function provStyle(name: string): CSSProperties {
  let i = colorIdx.get(name);
  if (i === undefined) {
    const used = new Set(colorIdx.values());
    i = 0;
    while (used.has(i % PALETTE.length) && i < PALETTE.length) i++;
    colorIdx.set(name, i % PALETTE.length);
  }
  const [light, dark] = PALETTE[i];
  return { color: `light-dark(${light}, ${dark})` };
}

// 遮罩只留前缀：sk-ft… 。不显示后四位，避免把密钥的一段尾巴也泄露出去。
export const maskSecret = (_s: string) => "sk-ft…";

export function openUrl(url: string) {
  // 壳里的 WKWebView 不会为 window.open 开新页，授权链接必须交给系统浏览器。
  void openExternal(url);
}
