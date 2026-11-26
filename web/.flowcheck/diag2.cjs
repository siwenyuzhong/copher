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
const mod = require("./together.cjs");
console.log("bundle exports:", Object.keys(mod));
const useStore = mod.useStore;
useStore.setState({ tasks: [{ id: "a", sessionID: "s1", subject: "x", status: "done", position: 0 }] });

// what does the selector see at render time?
const spy = () => {
  const seenTasks = useStore((s) => s.tasks);
  return React.createElement("div", null, "seen=" + (Array.isArray(seenTasks) ? seenTasks.length : String(seenTasks)));
};
console.log("selector in my own component:", renderToStaticMarkup(React.createElement(spy)));
console.log("getState tasks:", useStore.getState().tasks.length);
