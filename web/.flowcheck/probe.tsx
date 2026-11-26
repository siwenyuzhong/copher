import { useStore } from "../src/store/useStore";
export function probe() {
  console.log("has setState:", typeof (useStore as any).setState);
  const s = (useStore as any).getState();
  console.log("keys sample:", Object.keys(s).filter((k) => ["tasks", "subagents", "current", "panel", "t"].includes(k)));
  return null;
}
