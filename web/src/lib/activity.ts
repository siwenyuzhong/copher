import type { Key } from "./i18n";
import { summarize } from "./process";
import { liveTool } from "./stream";
import type { Message, ToolPartState } from "./types";

// Activity 说"现在在干什么"：转圈本身只说明回合还活着，说不出是在等模型、在思考
// 还是在跑某个工具。渲染端只拿到一组消息，这里按消息流里的 part 现推一份出来，
// 不引入新事件 —— 凡是能进入消息列的东西（流式 delta 还是轮询快照）都能被看见。
export type Activity = {
  label: Key;
  tool?: string;
  detail?: string;
  tone?: "wait" | "think" | "tool" | "answer";
  // 这一行正在说“某个工具在跑”：给要画结束按钮的地方用（行渲染那里按 part 自己
  // 的 state 判断，这里只是让“正在干什么”与那一行是同一件事）。
  callID?: string;
};

// 最新一条还活着的 part 或 tool 决定当下显示什么。倒着扫：靠后的消息/part 更新。
export function currentActivity(messages: Message[]): Activity {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m.role !== "assistant") continue;
    const parts = m.parts || [];
    for (let j = parts.length - 1; j >= 0; j--) {
      const p = parts[j];
      if (!p) continue;
      if (p.type === "tool" && p.tool) {
        const tool = p.tool;
        if (!liveTool(tool.state)) continue;
        const name = tool.name || "tool";
        // 参数还没组装完（streaming）和已经放行执行（running）是两件事：
        // 前者说"在写参数"，后者说"正在跑"。
        if (tool.state === "streaming") {
          return { label: "run.args", tool: name, detail: summarize(tool), tone: "tool", callID: tool.callID };
        }
        if (tool.state === "queued") {
          return { label: "run.queued", tool: name, detail: summarize(tool), tone: "wait", callID: tool.callID };
        }
        return { label: "run.tool", tool: name, detail: summarize(tool), tone: "tool", callID: tool.callID };
      }
      if (p.type === "reasoning" && p.state === "streaming" && p.text) {
        return { label: "run.thinking", tone: "think" };
      }
      if (p.type === "text" && p.state === "streaming") {
        return { label: "run.generating", tone: "answer" };
      }
    }
  }
  return { label: "run.waiting", tone: "wait" };
}

// liveToolActivity 只看"正在跑的那一次调用"，给面板上的单行提示用。
export function liveToolActivity(messages: Message[]): ToolPartState | null {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m.role !== "assistant") continue;
    const parts = m.parts || [];
    for (let j = parts.length - 1; j >= 0; j--) {
      const t = parts[j]?.tool;
      if (t && liveTool(t.state)) return t;
    }
  }
  return null;
}
