"use client";

import { useStore } from "@/store/useStore";

// 和 TUI 的欢迎页同一个取向（cmd/copher/tui_full.go 的 welcomeBox）：只放品牌的脸面 ——
// 图标、问候、tagline。模型和工作目录不写在这儿：中间那一列的空态已经写了工作目录，
// 输入框上沿也挂着模型 chip，欢迎页再抄一遍就变成第二块要读的面板。
// 图标用全站同一枚矢量 /icon.svg：原先用 █ 方块拼的 COPHER 在系统等宽字体里
// 字宽/行高对不齐，会散成一块块分离的砖，读不出品牌字样。
export function WelcomePanel() {
  const t = useStore((s) => s.t);
  const version = useStore((s) => s.version);
  const tagline = useStore((s) => s.tagline);

  return (
    <div className="anim-fade flex min-h-[46vh] flex-col items-center justify-center gap-3 text-center">
      <div className="relative">
        <div aria-hidden className="absolute -inset-4 rounded-full bg-accent-soft blur-2xl" />
        <img src="/icon.svg" alt="Copher" className="relative h-20 w-20 rounded-2xl border border-line shadow-raise" />
      </div>
      <div className="text-[15px] font-medium text-fg">{t("welcome.greeting")}</div>
      <div className="text-[12px] text-muted">{tagline.trim() || t("welcome.tagline")}</div>
      {version ? <div className="font-mono text-[11px] text-faint">{`${t("common.version")} ${version}`}</div> : null}
    </div>
  );
}
