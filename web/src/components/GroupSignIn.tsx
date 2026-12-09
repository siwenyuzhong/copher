"use client";

import { useEffect, useMemo, useState } from "react";
import { BotBrandIcon } from "./panels/BotBrandIcon";
import { cn } from "./ui";
import type { GroupDialog } from "@/lib/workgroup";
import type { Role } from "@/lib/workgroup";
import { useStore } from "@/store/useStore";

// 群任务开场签到：进入群任务对话框时，你那条「各位准备开工了～」先落地，随后每个
// 被选中的 Bot 依次冒头说一句就绪的话。
//
// 这里刻意不调用大模型：签到只是「人都到齐了吗」的仪式，真让模型各回一句，既慢
// （每条都是一次推理）又费 token，而且回什么内容对后续执行没有任何影响。所以文案
// 从本地池子里按 Bot 挑，同一句话不会让所有人复读——重复感的来源是「一条固定文本
// 发给所有人」，而不是「文案是预置的」。

// 每个角色的就绪话术池。角色主题不同，说话的气质也不同：思考的沉一点，执行的
// 干脆一点，验收的挑剔一点。同一个 Bot 每次进来挑一句，顺序按 botId 定，刷新不会乱跳。
const ROLE_LINES: Record<Role, string[]> = {
  think: [
    "思路已经理清，随时可以拆需求。",
    "方案在我脑子里排过一遍了，可以开始。",
    "前提和边界都想好了，等你说开始。",
    "图纸备好，缺的只是开工信号。",
  ],
  execute: [
    "工具都挂上了，随时能动手。",
    "键盘热着，等任务落指令。",
    "代码和命令已就位，可以开工。",
    "手已经放上键盘了，就等一句开始。",
  ],
  verify: [
    "用例先写好了，等着挑毛病。",
    "验收标准已列齐，可以随时开测。",
    "我盯着质量，你们只管往前推。",
    "回归清单已备好，开工即验。",
  ],
};

// 通用兜底：角色缺失（未分配）时也要能开口。
const FALLBACK_LINES = ["我已就位。", "准备好了，随时听指令。", "在的，可以开始了。"];

// hash 取一个稳定的下标：同一个 bot 在同一个任务里总是同一句话，
// 换任务（seed 变化）才换语气，避免「每次刷新都换一句」的跳脱感。
function pickLine(botId: string, role: Role | null, seed: string): string {
  const pool = role ? ROLE_LINES[role] ?? FALLBACK_LINES : FALLBACK_LINES;
  let h = 0;
  const key = `${botId}:${seed}`;
  for (let i = 0; i < key.length; i++) h = (h * 31 + key.charCodeAt(i)) >>> 0;
  return pool[h % pool.length];
}

const ROLE_TONE: Record<Role, string> = {
  think: "border-accent/30 bg-accent-soft/60 text-accent",
  execute: "border-ok/30 bg-ok/10 text-ok",
  verify: "border-warn/30 bg-warn/10 text-warn",
};

export function GroupSignIn({ dialog }: { dialog: GroupDialog }) {
  const t = useStore((s) => s.t);
  // revealed 记录已经「冒头」到第几个 Bot。逐个露脸而不是一起刷出来：
  // 一起出现像一张表格，逐个出现才像有人真的在陆续到齐。
  const [revealed, setRevealed] = useState(0);

  const lines = useMemo(
    () =>
      dialog.members.map((m) => ({
        botId: m.botId,
        name: m.name,
        role: m.role,
        line: pickLine(m.botId, m.role, dialog.title || dialog.sessionID || ""),
      })),
    [dialog],
  );

  useEffect(() => {
    setRevealed(0);
    if (!lines.length) return;
    let i = 0;
    // 第一个快一点（像是有人立刻接话），后面每 300ms 一个，队伍感明显又不拖沓。
    const timers: ReturnType<typeof setTimeout>[] = [];
    const step = () => {
      i += 1;
      setRevealed(i);
      if (i < lines.length) timers.push(setTimeout(step, 300));
    };
    timers.push(setTimeout(step, 260));
    return () => timers.forEach(clearTimeout);
  }, [lines]);

  if (!lines.length) return null;

  return (
    <div className="mx-auto max-w-[1600px] space-y-2.5 py-3">
      {/* 你那条开工语：和真实用户消息同一侧的样式，但注明是「进入群任务时自动发出」。
          这里刻意把「你」写成真人一方的气泡——它不是提示词，是「我来了，你们报个到」。
          真正的分工指令不发到对话里，模型不会在这里看到它。 */}
      <div className="group/user anim-rise relative ml-auto flex max-w-[85%] flex-col items-end">
        <div className="rounded-2xl rounded-br-md border border-line bg-raised px-3.5 py-2 text-[13.5px] text-fg shadow-sm">
          {t("workgroup.signInUser")}
        </div>
        <span className="mt-1 pr-1 text-[10px] text-faint">{t("workgroup.signInAuto")}</span>
      </div>

      {/* 各 Bot 冒头：头像 + 名字 + 角色 + 一句签到的话。 */}
      {lines.slice(0, revealed).map((m) => (
        <div key={m.botId} className="anim-rise flex items-start gap-2.5">
          <span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-line bg-sunken">
            <BotBrandIcon id={m.botId} size={15} />
          </span>
          <div className="min-w-0 flex-1">
            <div className="flex min-w-0 items-center gap-1.5">
              <span className="truncate text-[12.5px] font-medium text-fg">{m.name}</span>
              {m.role ? (
                <span
                  className={cn(
                    "shrink-0 rounded border px-1 text-[9px] leading-4",
                    ROLE_TONE[m.role],
                  )}
                >
                  {t(
                    m.role === "think"
                      ? "workgroup.role.think"
                      : m.role === "execute"
                        ? "workgroup.role.execute"
                        : "workgroup.role.verify",
                  )}
                </span>
              ) : null}
              {/* 签到里的「已就绪」只作为一句话的尾巴：带边框底色会把它变成一颗标签，
                  和上面那排角色标签挤在一起，用户要去掉的就是这块底。 */}
              <span className="shrink-0 text-[10px] text-ok">{t("workgroup.ready")}</span>
            </div>
            <div className="mt-1 inline-block rounded-2xl rounded-tl-md border border-line bg-surface px-3 py-1.5 text-[13px] leading-relaxed text-fg">
              {m.line}
            </div>
          </div>
        </div>
      ))}

      {/* 提示下一步：签到完就停住，等用户下指令。这句话是界面文案，不是模型说的。 */}
      <div className="pt-1 text-center text-[11px] text-faint">{t("workgroup.signInWait")}</div>
    </div>
  );
}
