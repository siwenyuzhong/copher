"use client";

import type { ReactNode } from "react";
import { Loader, Square } from "lucide-react";
import { cn } from "./ui";
import type { LiveRow } from "@/lib/process";
import { useStore } from "@/store/useStore";

// 对话栏跑动那一列与右侧链路面板共用的行渲染：思考按行挂在 │ 那道栏下，一次调用是
// ▪ Tool(name args)（正在跑的换一只转圈的 Loader 加单条结束按钮），它的输出收在 └ 下。
//
// 两处同一份字形、同一套顺序，只有裁不裁的分别：对话里那一列把过长的输出折成前几行并
// 说还剩多少行，链路面板拿的是不裁的那一份（liveRows 的 FULL_ROWS）。所以右侧那一列不是
// "另一种讲法"，而是同一段过程的完整一份。
export function ProcessRows({ rows, blockKey }: { rows: LiveRow[]; blockKey: string }) {
  const t = useStore((s) => s.t);
  const openChain = useStore((s) => s.openChain);
  const killTool = useStore((s) => s.killTool);

  const out: ReactNode[] = [];
  let prev = "";
  rows.forEach((r, i) => {
    // 一段新的思考顶上再打一次 Thinking：卡片自己那一行标题已经是它了，所以只有
    // "工具又转回思考"的那种第二份才值得重复 —— 开头那一份标两遍是噪音。
    if (r.kind === "think" && prev !== "think" && prev !== "") {
      out.push(
        <div key={`head-${i}`} className="text-[10.5px] text-faint">
          {t("reasoning.title")}
        </div>,
      );
    }
    prev = r.kind;
    if (r.kind === "tool") {
      const busy = r.state === "running" || r.state === "streaming";
      // queued 的那条不转圈也不变色成"警告"：它没有慢，它只是还没轮到。静止的方块
      // 加灰一点的字，就是这一行该说的话。
      const waiting = r.state === "queued";
      // 一次调用得有自己的颜色：思考是灰色斜体，工具是正体的 accent，否则这一列读下来
      // 是一片同样的字，分不清哪句是模型在想、哪句是它在动手
      const tone =
        r.state === "error" ? "text-err" : busy ? "text-warn" : waiting ? "text-muted" : "text-accent";
      out.push(
        <div key={i} className="flex min-w-0 items-start gap-1.5">
          {/* 正在跑的那一次用转圈顶上 ▪：这一行可能几十秒不动，方块读起来是"结束了"，
              转圈才说得出"它还活着、在替你看门"。这颗圈与侧栏"这条正在跑"、工具卡片
              标题上那只是同一只 Loader —— 一处正在干活，屏幕上就是同一种转法。
              mt-1 让 12px 的圈落在 11.5px/1.7 行高的文字正中 */}
          {busy ? <Loader size={12} className="anim-spin mt-1 shrink-0 text-accent" /> : <span className={cn("shrink-0", tone)}>▪</span>}
          <span className={cn("min-w-0 flex-1 break-words", tone)}>{r.text}</span>
          {r.state === "running" && r.callID ? (
            // 输入框那头的停会结束整个回合；这一只只掐这一条 —— 模型随后读到
            // "user ended"，对话继续。参数还在生成（streaming）的不放：调用还没开始。
            <button
              onClick={() => void killTool(r.callID as string)}
              title={t("tool.kill")}
              className="shrink-0 p-0.5 text-faint transition-colors hover:text-err"
            >
              <Square size={10} className="fill-current" />
            </button>
          ) : null}
        </div>,
      );
    } else if (r.kind === "out") {
      // 输出的每一行都收在同一个 └ 栏下：一行看不出来这一步报了什么，
      // 而被省掉的行数要说出来，不然翻上去也以为就只有这几行。
      out.push(
        <div key={i} className="flex min-w-0 gap-1.5">
          <span className="shrink-0 text-line-strong">└</span>
          <span
            className={cn(
              "min-w-0 flex-1 whitespace-pre-wrap break-words text-faint",
              r.state === "error" && "text-err",
            )}
          >
            {r.text}
          </span>
        </div>,
      );
      if (r.hidden) {
        out.push(
          <div key={`more-${i}`} className="flex min-w-0 gap-1.5">
            <span className="shrink-0 invisible">└</span>
            <button
              onClick={() => openChain(blockKey, "process")}
              className="min-w-0 flex-1 text-left text-faint transition-colors hover:text-accent"
              title={t("chain.open")}
            >
              {t("process.moreLines", { n: r.hidden })}
            </button>
          </div>,
        );
      }
    } else if (r.kind === "say") {
      out.push(
        <div key={i} className="whitespace-pre-wrap break-words text-fg">
          {r.text}
        </div>,
      );
    } else {
      // 思考原文按终端那份样子逐行挂在 │ 栏下：整段挤在一个左边框里读不出
      // 一句到下一句的边界，一行一道栏才是"在跟着它想"。空行不配那道栏。
      r.text
        .split("\n")
        .map((line) => line.trim())
        .filter(Boolean)
        .forEach((line, j) => {
          out.push(
            <div key={`${i}-${j}`} className="flex min-w-0 gap-1.5">
              <span className="shrink-0 text-line-strong">│</span>
              <span className="min-w-0 flex-1 whitespace-pre-wrap break-words text-muted italic">{line}</span>
            </div>,
          );
        });
    }
  });
  return <>{out}</>;
}
