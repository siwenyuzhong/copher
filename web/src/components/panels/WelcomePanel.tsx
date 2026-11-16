"use client";

import { useStore } from "@/store/useStore";

// 和 TUI 的欢迎页同一个取向（cmd/copher/tui_full.go 的 welcomeBox）：只放品牌的脸面 ——
// 方块标、问候、tagline。模型和工作目录不写在这儿：中间那一列的空态已经写了工作目录，
// 输入框上沿也挂着模型 chip，欢迎页再抄一遍就变成第二块要读的面板。
const MARK = [
  "████ ████ ████ █  █ ████ ████",
  "█    █  █ █  █ █  █ █    █  █",
  "█    █  █ ████ ████ ███  ███ ",
  "█    █  █ █    █  █ █    █  █",
  "████ ████ █    █  █ ████ █  █",
];

export function WelcomePanel() {
  const t = useStore((s) => s.t);
  const version = useStore((s) => s.version);

  return (
    <div className="anim-fade flex min-h-[46vh] flex-col items-center justify-center gap-3 text-center">
      {/* 对读屏的人这几行只是"COPHER"四个字母的画法，正文是下面那句问候 */}
      <pre aria-hidden className="font-mono text-[9px] leading-[1.2] text-fg">
        {MARK.join("\n")}
      </pre>
      <div className="text-[15px] font-medium text-fg">{t("welcome.greeting")}</div>
      <div className="text-[12px] text-muted">{t("welcome.tagline")}</div>
      {version ? <div className="font-mono text-[11px] text-faint">{`${t("common.version")} ${version}`}</div> : null}
    </div>
  );
}
