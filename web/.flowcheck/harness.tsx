import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { FlowPanel } from "../src/components/panels/FlowPanel";
import { useStore } from "../src/store/useStore";

const tasks = [
  { id: "a", sessionID: "s1", subject: "摸清面板登记点", status: "done", position: 0 },
  { id: "b", sessionID: "s1", subject: "新建 FlowPanel", status: "in_progress", position: 1, blockedBy: ["a"] },
  { id: "c", sessionID: "s1", subject: "登记到 TopBar", status: "pending", position: 2, blockedBy: ["b"] },
  { id: "d", sessionID: "s1", subject: "补 i18n 文案", status: "pending", position: 3, blockedBy: ["b"] },
];

function show(label: string) {
  const html = renderToStaticMarkup(React.createElement(FlowPanel));
  console.log(`\n### ${label}`); console.log(html.slice(0,400));
  console.log(JSON.stringify({
    nodes: (html.match(/flow-node/g) || []).length,
    edges: (html.match(/class="[^"]*flow-edge/g) || []).length,
    liveEdges: (html.match(/flow-edge-live/g) || []).length,
    stage: html.includes("flow-stage"),
    tilt: html.includes('class="flow-stage"'),
    lift: (html.match(/flow-lift/g) || []).length,
    breathe: (html.match(/flow-breathe/g) || []).length,
    counter: (html.match(/font-mono text-fg">(\d+\/\d+)/) || [])[1],
    onIt: html.includes("在跑"),
    delegated: html.includes("委派中的智能体"),
    hint: html.includes("只读的一层展示"),
  }, null, 1));
}

// 1) running session: the in_progress node is honest and animated
useStore.setState({ tasks, current: { id: "s1", status: "running" } as any, subagents: {} });
show("running + 4 tasks");

// 2) session stopped but a task still says in_progress -> must NOT spin (stale relic)
useStore.setState({ current: { id: "s1", status: "idle" } as any });
show("idle session, stale in_progress");

// 3) delegated feeds only, no plan
useStore.setState({ tasks: [], subagents: { s2: { agent: "review", sessionID: "s2", text: "", trail: ["read FlowPanel.tsx"], inflight: {} } } as any });
show("only delegated feed");

// 4) nothing at all -> empty state, and it must not throw
useStore.setState({ subagents: {} });
show("empty");
