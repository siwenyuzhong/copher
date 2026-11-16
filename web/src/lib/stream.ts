import type { CopherEvent, Message, Part, ToolPartState } from "./types";

// 服务端只写 `data:` 帧，事件类型在 JSON 的 type 字段里；且 text/reasoning 的
// part 是在第一个 delta 到来时才惰性创建的（服务端不会提前推 message.updated），
// 所以客户端必须自己按 delta 合成 part —— 这是真流式渲染的关键。
export function reduceEvent(msgs: Message[], ev: CopherEvent): Message[] {
  const d = ev.data || {};
  switch (ev.type) {
    case "message.updated": {
      const m = d as Message;
      if (!m || !m.id) return msgs;
      return upsertMessage(msgs, m);
    }
    case "message.part.delta": {
      if (!d.messageID || !d.partID || typeof d.delta !== "string") return msgs;
      const field = d.field === "reasoning" ? "reasoning" : "text";
      return mutateMessage(msgs, d.messageID, (m) => {
        const parts = m.parts ? [...m.parts] : [];
        const i = parts.findIndex((p) => p && p.id === d.partID);
        if (i >= 0) {
          parts[i] = { ...parts[i], text: (parts[i].text || "") + d.delta };
        } else {
          parts.push({ id: d.partID, type: field, text: d.delta, state: "streaming" });
        }
        return { ...m, parts };
      });
    }
    case "tool.delta": {
      if (!d.messageID || !d.partID) return msgs;
      return mutateMessage(msgs, d.messageID, (m) => {
        const parts = m.parts ? [...m.parts] : [];
        const i = parts.findIndex((p) => p && p.id === d.partID);
        if (i >= 0) {
          const p = parts[i];
          const tool: ToolPartState = { ...(p.tool || ({} as ToolPartState)) };
          if (typeof d.delta === "string") {
            tool.rawInput = (tool.rawInput || "") + d.delta;
          }
          if (d.state) tool.state = d.state;
          if (d.tool) tool.name = d.tool;
          if (d.callID) tool.callID = d.callID;
          return { ...m, parts: [...parts.slice(0, i), { ...p, type: "tool", tool }, ...parts.slice(i + 1)] };
        }
        const created: Part = {
          id: d.partID,
          type: "tool",
          state: d.state || "streaming",
          tool: {
            callID: d.callID || "",
            name: d.tool || "tool",
            state: d.state || "streaming",
          },
        };
        return { ...m, parts: [...parts, created] };
      });
    }
    default:
      return msgs;
  }
}

export function reduceEvents(msgs: Message[], evs: CopherEvent[]): Message[] {
  let out = msgs;
  for (const ev of evs) out = reduceEvent(out, ev);
  return out;
}

function upsertMessage(msgs: Message[], m: Message): Message[] {
  const i = msgs.findIndex((x) => x.id === m.id);
  if (i < 0) return [...msgs, m];
  // 保留已有列表的引用位置，只替换内容：complete message 是权威快照
  const next = [...msgs];
  next[i] = m;
  return next;
}

function mutateMessage(msgs: Message[], id: string, fn: (m: Message) => Message): Message[] {
  const i = msgs.findIndex((m) => m.id === id);
  if (i < 0) {
    // 目标消息还没落到本地（例如断线期间建的）：造一个占位，等 message.updated 覆盖
    const stub: Message = {
      id,
      sessionID: "",
      role: "assistant",
      parts: [],
      createdAt: new Date().toISOString(),
    };
    return [...msgs, fn(stub)];
  }
  const next = [...msgs];
  next[i] = fn(msgs[i]);
  return next;
}

export function messageText(m: Message): string {
  return (m.parts || []).filter((p) => p && p.type === "text").map((p) => p.text || "").join("");
}

// 还没出结果的三种状态：这一条还活着，后面的事件会推进它。queued 与 streaming
// 只在"当下是不是在干活"上和 running 分开——排队的那一条不转圈，但它是活的：
// 把它当成已收尾，委派计数就会少一个。
export function liveTool(state?: string): boolean {
  return state === "streaming" || state === "queued" || state === "running";
}
