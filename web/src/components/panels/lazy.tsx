"use client";

import dynamic from "next/dynamic";

// 3D 流水线依赖 three.js（体积大），只在首次打开流水线面板时才下载，别拖慢首屏。
// PanelHost 与 MobileSettings 共用这一份声明，避免任一处静态 import 把 three 带回首屏包。
export const FlowPanel = dynamic(
  () => import("./FlowPanel").then((m) => m.FlowPanel),
  {
    ssr: false,
    loading: () => (
      <div className="flex h-full items-center justify-center text-[11.5px] text-muted">
        加载流水线画面…
      </div>
    ),
  },
);
