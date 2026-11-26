const panel = require("./panel.cjs");
const store = require("./store.cjs");
if (panel.useStore !== store.useStore) {
  console.error("SINGLETON MISMATCH: FlowPanel reads a different store than the test",
    "\n  panel keys:", Object.keys(panel.useStore.getState()).length,
    "\n  store  keys:", Object.keys(store.useStore.getState()).length);
} else {
  console.log("singleton shared: OK");
}
module.exports = { FlowPanel: panel.FlowPanel, useStore: store.useStore };
