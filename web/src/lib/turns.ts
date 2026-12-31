import type { Message, Part } from "./types";

export type Block = { kind: "user"; key: string; msg: Message } | { kind: "turn"; key: string; msgs: Message[] };

// 一个回合 = 两条 user 消息之间的一切。服务端每个模型步骤新建一条 assistant 消息
// （internal/agent/engine.go:288），回合中途还会插 compaction（:703），所以断句只看
// user，不看"连续的 assistant"——否则一次多工具调用就被切成好几条回复。
export function groupBlocks(msgs: Message[]): Block[] {
  const out: Block[] = [];
  let turn: Message[] | null = null;
  for (const m of msgs) {
    if (!m) continue;
    if (m.role === "user") {
      turn = null;
      out.push({ kind: "user", key: m.id, msg: m });
      continue;
    }
    if (!turn) {
      turn = [];
      out.push({ kind: "turn", key: m.id, msgs: turn });
    }
    turn.push(m);
  }
  return out;
}

export function stepsOf(block: Block): Message[] {
  return block.kind === "turn" ? block.msgs.filter((m) => m.role === "assistant") : [];
}

export type Turn = Extract<Block, { kind: "turn" }>;

// isCancelError 认出"人按了停止"留下的那句话：engine.go 的 errUserStopped 包着
// context.Canceled，旧记录里也可能是裸的库文案。它不是失败，是用户自己的动作的
// 确认 —— 所以不进对话里的红色错误框，收进回合详情的「系统消息」。
export function isCancelError(text?: string): boolean {
  if (!text) return false;
  return /^\s*任务已被用户中止/.test(text) || /^\s*context canceled\s*$/.test(text);
}

export type TurnNode = { key: string; msg: Message; part: Part };

export type TurnSplit = {
  process: TurnNode[];
  answer: TurnNode[];
  stray: Message[];
  steps: number;
  tools: number;
};

// splitTurn 把一个回合切成"过程"与"回答"：只有最后那段文字是回答，思考、工具调用、
// 中间步骤的叙述都是过程。切点取"最后一条带文字的消息里最后一个 text part 起"，只看
// part 自己是什么，不看整块末尾还有什么 —— 流式途中 part 一个个长出来，这样的切点
// 不会随每个增量来回跳。以工具收尾的回合自然退回到上一段叙述，不会出现只有折叠、
// 正文空着。compaction 之类的非 assistant 消息是 stray：它们是分隔线，不是过程的一步。
export function splitTurn(block: Turn): TurnSplit {
  const steps = stepsOf(block);
  const process: TurnNode[] = [];
  const answer: TurnNode[] = [];
  const stray: Message[] = [];
  let tools = 0;

  let cut: { msg: Message; index: number } | null = null;
  for (let i = steps.length - 1; i >= 0 && !cut; i--) {
    const parts = steps[i].parts || [];
    for (let j = parts.length - 1; j >= 0; j--) {
      if (parts[j] && parts[j].type === "text") {
        cut = { msg: steps[i], index: j };
        break;
      }
    }
  }

  for (const m of block.msgs) {
    if (m.role !== "assistant") {
      stray.push(m);
      continue;
    }
    // 中止确认按系统消息归档：正文 parts 照旧切成过程/回答（半截回答留在对话里），
    // 错误那句话另存一份剥掉 parts 的副本进 stray —— NoticeCard 读的就是 error 字段。
    // 对话、回合详情、导出三处都从这份 stray 取数，归档只写这一处。
    if (isCancelError(m.error)) stray.push({ ...m, parts: [] });
    const parts = m.parts || [];
    for (let j = 0; j < parts.length; j++) {
      const p = parts[j];
      if (!p) continue;
      if (p.type === "tool") tools++;
      const isAnswer = !!cut && cut.msg === m && j >= cut.index && p.type === "text";
      (isAnswer ? answer : process).push({ key: `${m.id}:${p.id || j}`, msg: m, part: p });
    }
  }

  return { process, answer, stray, steps: steps.length, tools };
}

export function turnText(block: Block): string {
  return stepsOf(block)
    .map((m) => (m.parts || []).filter((p) => p && p.type === "text").map((p) => p.text || "").join("\n\n"))
    .filter(Boolean)
    .join("\n\n");
}

// turnCancelled 报告这一回合是不是"人按了停止"结束的：任一 assistant 消息带了
// isCancelError 认得出的中止文案就是。中止的标记有两个落点 —— 消息级的 error
// （整步被打断，engine.go 的 stoppedByTheUser 包装）和工具 part 的 tool.error
// （一条工具执行到一半被掐，context canceled 落在 part 上）；两处都要查，只看
// 消息级会漏掉"工具被打断"这种最常见的收场。只有中止的回合要在过程列里留一条
// 可读的过程 —— 正常跑完的回合收起过程只塌它自己那一块（用户正看着答案），
// 中止是不经意发生的，内容一塌就没人翻得到上面的历史了。
export function turnCancelled(block: Turn): boolean {
  return stepsOf(block).some((m) => {
    if (isCancelError(m.error)) return true;
    return (m.parts || []).some((p) => p && p.type === "tool" && p.tool && isCancelError(p.tool.error));
  });
}

// findTurn 按 block.key（该轮第一条消息的 id）在消息里找回那一轮：右侧链路面板只拿着
// 这个 key，消息归谁所有由它自己算。
export function findTurn(msgs: Message[], key: string | null): Turn | null {
  if (!key) return null;
  const b = groupBlocks(msgs).find((x): x is Turn => x.kind === "turn" && x.key === key);
  return b ?? null;
}

// 一轮的耗时 = 第一条 assistant 消息开始，到最后一条结束。服务端只在回合结束时写
// completedAt，没写就退回它最后一条消息的 createdAt（跑动中就是"到目前为止"）。
export function turnDuration(block: Turn): number {
  const steps = stepsOf(block);
  if (!steps.length) return 0;
  let start = Number.POSITIVE_INFINITY;
  let end = 0;
  for (const m of steps) {
    const from = new Date(m.createdAt).getTime();
    if (Number.isFinite(from)) start = Math.min(start, from);
    const to = new Date(m.completedAt || m.createdAt).getTime();
    if (Number.isFinite(to)) end = Math.max(end, to);
  }
  return Number.isFinite(start) && end > start ? end - start : 0;
}
