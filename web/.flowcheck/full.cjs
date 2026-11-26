import { FlowPanel } from "./src/components/panels/FlowPanel";
import { useStore } from "./src/store/useStore";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";

function Spy() {
  const tasks = useStore((s) => s.tasks);
  const current = useStore((s) => s.current);
  return React.createElement("span", null, `spy:${Array.isArray(tasks) ? tasks.length : "?"}:${current && current.status}`);
}

export function run(label, patch) {
  useStore.setState(patch);
  console.log(`\n### ${label}`);
  console.log("SPY   :", renderToStaticMarkup(React.createElement(Spy)));
  const html = renderToStaticMarkup(React.createElement(FlowPanel));
  console.log("PANEL :", html.replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").slice(0, 160));
}
