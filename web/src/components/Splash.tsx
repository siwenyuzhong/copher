"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { cn } from "./ui";
import { Typewriter } from "./Typewriter";
import { useStore } from "@/store/useStore";

// 开屏：C 从左侧滚入、圆点从上方坠落弹定，底座弹出接住二者合成图标；
// 标语逐字打完后光影扫过字面，扫完停一拍整屏缓缓缩往右侧直至消失，
// 右侧欢迎页这时才滑出。退场不猜固定时刻：跟着光影的 animationend 走，
// 中英文标语长短不同也能等字打完、光扫完才收。
// logo 固定深色那套配色（--logo-*），四套主题里都是同一枚图标；背景才随主题走。
const EXIT_MS = 950;
const SHEEN_HOLD = 400;

export function Splash() {
  const t = useStore((s) => s.t);
  const lang = useStore((s) => s.lang);
  const tagline = useStore((s) => s.tagline);
  const endSplash = useStore((s) => s.endSplash);
  const [exit, setExit] = useState(false);
  const [typedDone, setTypedDone] = useState(false);
  const doneRef = useRef(false);
  const exitTimerRef = useRef(0);

  const finish = useCallback(() => {
    if (doneRef.current) return;
    doneRef.current = true;
    endSplash();
  }, [endSplash]);

  // 换语言会重打标语：光影的起步状态跟着复位，两行字再一起扫一次
  useEffect(() => {
    setTypedDone(false);
  }, [lang]);

  useEffect(() => () => window.clearTimeout(exitTimerRef.current), []);

  // animationend 是正主；兜底计时防个别内核不派发事件时开屏永远盖着。
  useEffect(() => {
    if (!exit) return;
    const fallback = window.setTimeout(finish, EXIT_MS + 300);
    return () => window.clearTimeout(fallback);
  }, [exit, finish]);

  return (
    <div
      role="button"
      tabIndex={0}
      aria-label={t("splash.skip")}
      onClick={() => setExit(true)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " " || e.key === "Escape") setExit(true);
      }}
      onAnimationEnd={(e) => {
        if (e.animationName === "splash-exit") finish();
        else if (e.animationName === "sheen-text" && !exitTimerRef.current) {
          // 两行字各派发一次 sheen-text 结束，只排一次退场
          exitTimerRef.current = window.setTimeout(() => setExit(true), SHEEN_HOLD);
        }
      }}
      className={cn(
        "splash fixed inset-0 z-[100] flex cursor-pointer flex-col items-center justify-center overflow-hidden bg-canvas outline-none",
        exit && "splash-exit",
      )}
    >
      <div aria-hidden className="splash-glow-a absolute -left-[20%] -top-[30%] h-[70vmax] w-[70vmax] rounded-full blur-3xl" />
      <div aria-hidden className="splash-glow-b absolute -bottom-[35%] -right-[15%] h-[65vmax] w-[65vmax] rounded-full blur-3xl" />
      <div aria-hidden className="splash-grain absolute inset-0" />
      <div
        aria-hidden
        className="absolute inset-0"
        style={{ background: "radial-gradient(120% 90% at 50% 45%, transparent 55%, var(--c-canvas) 100%)" }}
      />

      <div className="relative flex flex-col items-center">
        <div className="relative h-40 w-40 sm:h-44 sm:w-44">
          <div aria-hidden className="splash-flash absolute inset-0 rounded-[28%] bg-accent-soft blur-2xl" />
          <div aria-hidden className="splash-ring absolute inset-0 rounded-[28%] border-2" />
          <svg viewBox="0 0 64 64" className="relative h-full w-full overflow-visible" aria-hidden>
            <g className="splash-tile">
              <rect width="64" height="64" rx="15" fill="var(--logo-tile)" />
              <rect x="4.5" y="4.5" width="55" height="55" rx="12" fill="none" stroke="var(--logo-line)" strokeWidth="3" />
            </g>
            <path
              className="splash-c"
              d="M29 22a11 11 0 1 0 0 20"
              fill="none"
              stroke="var(--logo-c)"
              strokeWidth="7"
              strokeLinecap="round"
            />
            <circle className="splash-dot" cx="42" cy="32" r="4.5" fill="var(--logo-dot)" />
          </svg>
        </div>
        <div className="relative mt-6 flex flex-col items-center">
          <div className="splash-word font-mono text-[13px]">
            <span className={cn("sheen-text", typedDone && "sheen-run")}>Copher</span>
          </div>
          <Typewriter
            text={tagline.trim() || t("splash.tagline")}
            startDelay={3000}
            speed={75}
            sheen
            onDone={() => setTypedDone(true)}
            className="mt-2 text-[12.5px] text-muted"
          />
        </div>
      </div>

      <div className="splash-hint absolute bottom-6 text-[11px] text-faint">{t("splash.skip")}</div>
    </div>
  );
}