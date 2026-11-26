"use client";

import { useEffect, useRef, useState } from "react";
import { cn } from "./ui";

// 打字机：startDelay 后按 speed 逐字输出，整句打完光标立刻收掉。
// 隐形全文先占住整行宽度，打字的每一帧整块不左右晃。
// onDone 在整句打完那一拍触发（reduced-motion 直接全文时也算打完），
// 开屏的光影要等它才起步，而不是猜一个固定延迟。
export function Typewriter({
  text,
  startDelay = 340,
  speed = 55,
  sheen = false,
  onDone,
  className,
}: {
  text: string;
  startDelay?: number;
  speed?: number;
  sheen?: boolean;
  onDone?: () => void;
  className?: string;
}) {
  const [n, setN] = useState(0);
  const [caret, setCaret] = useState(true);
  const doneRef = useRef(onDone);
  doneRef.current = onDone;

  useEffect(() => {
    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      setN(text.length);
      setCaret(false);
      doneRef.current?.();
      return;
    }
    setN(0);
    setCaret(true);
    let i = 0;
    let interval = 0;
    const start = window.setTimeout(() => {
      interval = window.setInterval(() => {
        i += 1;
        setN(i);
        if (i >= text.length) {
          window.clearInterval(interval);
          setCaret(false);
          doneRef.current?.();
        }
      }, speed);
    }, startDelay);
    return () => {
      window.clearTimeout(start);
      window.clearInterval(interval);
    };
  }, [text, startDelay, speed]);

  return (
    <div className={cn("relative", className)}>
      <span className="invisible">{text}</span>
      <span
        className={cn(
          "absolute inset-0 text-left",
          sheen && "sheen-text",
          sheen && n >= text.length && "sheen-run",
        )}
      >
        {text.slice(0, n)}
        {/* 光标跟第一个字一起出现：startDelay 那段空等里不该有一根光标独自闪 */}
        {caret && n > 0 ? <span className="type-caret" /> : null}
      </span>
    </div>
  );
}