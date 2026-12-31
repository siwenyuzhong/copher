import { describe, expect, it } from "vitest";
import type { Message } from "./types";
import { groupBlocks, isCancelError, turnCancelled, turnText } from "./turns";

const msg = (id: string, role: Message["role"], text = "") =>
  ({ id, role, parts: text ? [{ id: id + "p", type: "text", text, state: "done" }] : [] }) as unknown as Message;

describe("groupBlocks", () => {
  it("starts a new turn at every user message", () => {
    const blocks = groupBlocks([msg("u1", "user"), msg("a1", "assistant"), msg("u2", "user"), msg("a2", "assistant")]);
    expect(blocks.map((b) => b.kind)).toEqual(["user", "turn", "user", "turn"]);
  });
});

describe("turnText", () => {
  it("joins the text of a turn's messages", () => {
    const blocks = groupBlocks([msg("u1", "user", "question"), msg("a1", "assistant", "answer")]);
    expect(turnText(blocks[1])).toContain("answer");
  });
});

describe("isCancelError", () => {
  it("recognises the cancellation wording", () => {
    expect(isCancelError("context canceled")).toBe(true);
    expect(isCancelError("任务已被用户中止")).toBe(true);
    expect(isCancelError("connection refused")).toBe(false);
  });
});

describe("turnCancelled", () => {
  it("is true when any step of the turn carries the stop wording", () => {
    const blocks = groupBlocks([msg("u1", "user"), { ...msg("a1", "assistant"), error: "任务已被用户中止" } as Message]);
    expect(turnCancelled(blocks[1] as never)).toBe(true);
  });

  it("is true when a tool part was cut by the stop (context canceled on the part)", () => {
    const a = msg("a1", "assistant") as unknown as Record<string, unknown>;
    a.parts = [{ id: "p1", type: "tool", tool: { callID: "c1", name: "shell", state: "error", error: "context canceled" } }];
    const blocks = groupBlocks([msg("u1", "user"), a as unknown as Message]);
    expect(turnCancelled(blocks[1] as never)).toBe(true);
  });

  it("is false for a turn that finished on its own", () => {
    const blocks = groupBlocks([msg("u1", "user"), msg("a1", "assistant", "done")]);
    expect(turnCancelled(blocks[1] as never)).toBe(false);
  });
});
