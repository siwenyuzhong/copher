const store = new Map();
global.window = {
  localStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k) },
  matchMedia: () => ({ matches: false, addEventListener() {}, addListener() {} }),
  addEventListener() {}, removeEventListener() {},
};
global.localStorage = global.window.localStorage;
global.navigator = { language: "zh-CN" };

const React = require("react");
const { renderToStaticMarkup } = require("react-dom/server");
const { FlowPanel, useStore } = require("./together.cjs");

function show(label) {
  const html = renderToStaticMarkup(React.createElement(FlowPanel));
  const g = (re) => (html.match(re) || []).length;
  console.log(`\n### ${label}`);
  console.log(JSON.stringify({
    nodes: g(/flow-node/g), edges: g(/class="[^"]*flow-edge[ "]/g), liveEdges: g(/flow-edge-live/g),
    stage: html.includes("flow-stage"), tilt: !html.includes("is-flat"), lift: g(/flow-lift/g),
    breathe: g(/flow-breathe/g), counter: (html.match(/font-mono text-fg">(\d+\/\d+)/) || [])[1],
    onIt: html.includes(">在跑<"), delegated: html.includes("委派中的智能体"), hint: html.includes("只读的一层展示"),
    empty: html.includes("还没有任务清单"),
  }));
}

// A live session: current + tasks arrive the way openSession leaves them.
useStore.setState({
  current: { id: "s1", status: "running" },
  tasks: [
    { id: "a", sessionID: "s1", subject: "摸清面板登记点", status: "done", position: 0 },
    { id: "b", sessionID: "s1", subject: "新建 FlowPanel", status: "in_progress", position: 1, blockedBy: ["a"] },
    { id: "c", sessionID: "s1", subject: "登记到 TopBar", status: "pending", position: 2, blockedBy: ["b"] },
  ],
});
show("running + 3 tasks (chain)");

// Session stopped, one task still says in_progress: stale relic must not spin.
useStore.setState({ current: { id: "s1", status: "idle" } });
show("idle session, stale in_progress");

// Delegated feeds with no plan at all.
useStore.setState({ tasks: [], current: null, subagents: { s2: { agent: "review", sessionID: "s2", text: "", trail: ["read FlowPanel.tsx"], inflight: {} } } });
show("only delegated feed");

// Nothing: empty state, no throw.
useStore.setState({ subagents: {}, tasks: [] });
show("empty");
