import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { create } from "zustand";

const useMini = create<{ n: number }>((set) => ({ n: 0 }));
const App = () => { const n = useMini((s) => s.n); return React.createElement("span", null, "n=" + n); };
export function go() {
  useMini.setState({ n: 7 });
  return {
    getState: useMini.getState().n,
    rendered: renderToStaticMarkup(React.createElement(App)).replace(/<[^>]*>/g, ""),
  };
}
