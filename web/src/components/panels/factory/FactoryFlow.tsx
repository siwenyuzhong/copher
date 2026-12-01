"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { cn } from "../../ui";
import { useStore } from "@/store/useStore";
import type { TaskItem } from "@/lib/types";
import { FactoryScene, DEFAULT_PARAMS, type FactoryPalette, type FactoryTask } from "./FactoryScene";

function readPalette(theme: string): FactoryPalette {
  const cs = getComputedStyle(document.documentElement);
  const v = (k: string, fb: string) => (cs.getPropertyValue(k) || fb).trim();
  const bright = theme === "light" || theme === "beige" || theme === "pink";
  return {
    bright,
    bg: v("--c-canvas", bright ? "#f7f8fa" : "#0b0d11"),
    floor: bright ? "#fbfcfe" : "#12151a",
    accent: v("--c-accent", "#2f6bed"),
    ok: v("--c-ok", "#17915c"),
    warn: v("--c-warn", "#b47812"),
    faint: v("--c-faint", "#8a93a2"),
    fg: v("--c-fg", "#14171c"),
    surface: v("--c-surface", "#ffffff"),
    line: v("--c-line-strong", "#ccd3dd"),
  };
}

function toFactory(tasks: TaskItem[]): FactoryTask[] {
  return tasks.map((t) => ({
    id: t.id,
    subject: t.subject,
    position: t.position,
    status:
      t.status === "done" ? "done"
      : t.status === "skipped" ? "pending"
      // 进行中就一直是"在跑"：会话两轮之间短暂空闲由 setRunning 暂停画面，
      // 不把任务映射成 pending —— 那会让流水线把它退回排单桌、下一轮重新取货。
      : t.status === "in_progress" ? "running"
      : "blocked",
  }));
}

export function FactoryFlow({ tasks, running, full, sid }: { tasks: TaskItem[]; running: boolean; full?: boolean; sid: string }) {
  const t = useStore((s) => s.t);
  const theme = useStore((s) => s.theme);
  const hostRef = useRef<HTMLDivElement>(null);
  const sceneRef = useRef<FactoryScene | null>(null);
  const [failed, setFailed] = useState(false);

  const mapped = useMemo(() => toFactory(tasks), [tasks]);

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    let scene: FactoryScene | null = null;
    try {
      scene = new FactoryScene(host, readPalette(useStore.getState().theme));
      sceneRef.current = scene;
      scene.applyParams({ ...DEFAULT_PARAMS });
      scene.setRunning(running);
      scene.setTasks(toFactory(useStore.getState().tasks), sid);
    } catch {
      setFailed(true);
    }
    return () => {
      scene?.dispose();
      sceneRef.current = null;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    sceneRef.current?.applyPalette(readPalette(theme));
  }, [theme]);

  useEffect(() => {
    sceneRef.current?.setRunning(running);
  }, [running]);

  useEffect(() => {
    sceneRef.current?.setTasks(mapped, sid);
  }, [mapped, sid]);

  if (failed) {
    return (
      <div className="flex flex-col gap-2 rounded-xl border border-line bg-surface p-3">
        <p className="text-[11.5px] text-muted">{t("flow.webglFail")}</p>
        <ul className="space-y-1">
          {tasks.map((x) => (
            <li key={x.id} className="flex items-center gap-2 text-[11.5px]">
              <span className="font-mono text-faint">{String(x.position).padStart(2, "0")}</span>
              <span className={cn("truncate", x.status === "done" ? "text-faint line-through" : "text-fg")}>{x.subject}</span>
            </li>
          ))}
        </ul>
      </div>
    );
  }

  return (
    <div
      ref={hostRef}
      // 侧栏里贴满四边（PanelHost 已去掉内边距），全屏遮罩里才有圆角边框
      className={cn(
        "flow-canvas relative w-full overflow-hidden",
        full ? "min-h-0 flex-1 rounded-xl border border-line" : "min-h-0 flex-1",
      )}
    />
  );
}