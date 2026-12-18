"use client";

import { BotBrandIcon, hasBotBrandIcon } from "./panels/BotBrandIcon";
import { Spin } from "./ui";
import { Loader } from "lucide-react";
import { botForAgent, groupDialogFor } from "@/lib/workgroup";
import type { SubagentFeed } from "@/store/useStore";

// BotChatter 把群任务里正在干活的子 agent 画成 QQ 式消息：一颗头像、一个名字、
// 一段正在长出来的正文。在这之前，谁被派出去只能从「思考过程」里读出来——那一段
// 是 Copher 调度员的自述，不是被派出去的 Bot 在说话，多 Bot 并发时更是分不清谁在动。
//
// 只画当前回合的 feed：上一回合读完的答案已经由父消息落进对话，再留一份就是重复。
// 每条 feed 的 key 是子会话 id，所以多个 Bot 同时跑时它们并排出现，各自冒各自的字。
export function BotChatter({ feeds, sessionID }: { feeds: SubagentFeed[]; sessionID: string | null }) {
  const dialog = groupDialogFor(sessionID);
  if (!feeds.length) return null;
  return (
    <div className="space-y-3">
      {feeds.map((feed) => {
        const botId = botForAgent(sessionID, feed.agent);
        const member = botId ? dialog?.members.find((m) => m.botId === botId) : undefined;
        // 群任务里能对上成员就报 Bot 名，否则退回 agent 名（非群会话的子代理）。
        const who = member?.name || botId || feed.agent;
        // 正文/思考都完整保留，不再只留结尾：生命周期内可在定高区域里上下滚动回看。
        const text = (feed.text || "").trim();
        const reasoning = (feed.reasoning || "").trim();
        // 已收尾却没有留下任何内容（只跑了工具、答案走父消息汇总）不占位置：
        // 画一个空气泡比不画更让人以为这个 Bot 什么也没干。
        if (feed.finished && !text && !reasoning) return null;
        const trail = feed.trail[feed.trail.length - 1];
        // 认领：feed 刚冒头、正文还没来，先发一条「{who} 接单」的冒头气泡，让对话里
        // 看得清「谁接了活」；正文随后流进来时它自然接上，不再让对话里只出现一行
        // 思考过程里的委派自述。
        const claiming = !text && !reasoning && !feed.finished && !feed.waiting;
        return (
          <div key={feed.sessionID} className="my-3 flex gap-2.5">
            <div className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-[6px]" title={feed.agent}>
              {botId && hasBotBrandIcon(botId) ? (
                <BotBrandIcon id={botId} size={20} />
              ) : (
                <img src="/icon.svg" alt="Copher" className="h-full w-full" />
              )}
            </div>
            <div className="min-w-0 flex-1">
              <div className="mb-1 flex items-center gap-2 text-[10.5px] text-faint">
                <span className="font-medium text-muted">{who}</span>
                {feed.waiting ? (
                  <span className="text-warn">等待确认</span>
                ) : !feed.finished ? (
                  <Spin className="text-accent">
                    <Loader size={10} />
                  </Spin>
                ) : (
                  <span className="text-ok">已完成</span>
                )}
                {trail && !feed.finished ? <span className="truncate font-mono">{trail}</span> : null}
              </div>
              {/* 认领冒头：正文还没来，先立一条「{who} 接单」的小气泡，
                  让对话里看得清谁接了活；正文流进来时它自然接上，不再让对话里只出现
                  一行思考过程里的委派自述。 */}
              {claiming ? (
                <div className="mb-1.5 inline-flex items-center gap-1 rounded-md border border-accent/30 bg-accent/5 px-2 py-0.5 text-[10.5px] text-accent">
                  <span>{who}</span>
                  <span>接单</span>
                </div>
              ) : null}
              {/* 思考与输出都完整保留，在定高区域里各自滚动：
                  过去整段文字被截到只剩结尾，过程中产生的思考从顶部不断消失，
                  生命周期结束只能看到最后一段输出。这里不再截字，容器固定高度、
                  内容在里面上下滚动，agent 从头到尾想过什么、说过什么都能翻到。 */}
              {reasoning ? (
                <div title="思考过程" className="mb-1.5 max-h-[160px] overflow-y-auto whitespace-pre-wrap break-words rounded-lg border border-line/50 bg-sunken/40 px-2.5 py-1.5 text-[11.5px] leading-5 text-faint">
                  {reasoning}
                </div>
              ) : null}
              {text ? (
                <div className="max-h-[220px] overflow-y-auto whitespace-pre-wrap break-words rounded-lg border border-line/60 bg-surface/60 px-2.5 py-1.5 text-[12px] leading-5 text-fg/90">
                  {text}
                </div>
              ) : feed.waiting ? (
                <div className="max-h-[220px] overflow-y-auto rounded-lg border border-line/60 bg-surface/60 px-2.5 py-1.5 text-[12px] leading-5 text-fg/90">
                  在等你确认…
                </div>
              ) : null}
            </div>
          </div>
        );
      })}
    </div>
  );
}
