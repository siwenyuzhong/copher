const React = require("react");
const { renderToStaticMarkup } = require("react-dom/server");

// Minimal browser-ish globals, NO __TAURI__: this is the desktop guard under test.
const store = new Map();
global.window = {
  localStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k) },
  matchMedia: () => ({ matches: false, addEventListener: () => {}, addListener: () => {} }),
  addEventListener: () => {}, removeEventListener: () => {},
};
global.localStorage = global.window.localStorage;
global.navigator = { language: "zh-CN" };

const mod = require("./ssr.cjs");
// The store is a zustand singleton inside the bundle; drive it through its own setState.
// It is not exported, so reach it by rendering with the app's defaults first.
function render(label) {
  try {
    const html = renderToStaticMarkup(React.createElement(mod.FlowPanel));
    console.log(`\n### ${label}`);
    console.log("nodes:", (html.match(/flow-node/g) || []).length, "| edges:", (html.match(/flow-edge/g) || []).length, "| stage:", html.includes("flow-stage"), "| lift:", html.includes("flow-lift"));
    const m = html.match(/<span class="font-mono text-fg">([^<]*)<\/span>/);
    console.log("counter:", m && m[1]);
    return html;
  } catch (e) {
    console.log(`\n### ${label} THREW:`, e.message);
    return "";
  }
}
render("default store (no tasks, no feeds)");
