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

useStore.setState({ tasks: [{ id: "a", sessionID: "s1", subject: "x", status: "done", position: 0 }] });
const st = useStore.getState();
console.log("after setState -> tasks:", st.tasks.length, "| current:", st.current);
const html = renderToStaticMarkup(React.createElement(FlowPanel));
console.log("html head:", html.slice(0, 300).replace(/<[^>]+>/g, "|"));
