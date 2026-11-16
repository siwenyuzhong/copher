import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "Copher",
  description: "copher — 本地优先的编码智能体服务",
  icons: { icon: "/icon.svg" },
  // static export 下不做预渲染优化，产物是纯静态壳
};

// 主题在首屏绘制前落地，避免深浅色闪一下。默认浅色：一个亮着白墙的桌面应用才是常态。
// store 用 JSON 字符串读写这个键，所以这里也要 JSON.parse。认得的值只有三个，和 store 的
// Theme 联合一一对应；认不出的（手改过的存储、别处写进来的）回落浅色，而不是让 <html>
// 带一个 globals.css 里没有的 data-theme —— 那会命中 :root 那组深色令牌，首屏深色、
// 水合后被 store 改回浅色，闪的就是这一下。
const themeBoot = `
(function(){var k=['dark','light','monokai'];var v='light';try{v=JSON.parse(localStorage.getItem('copher_theme')||'"light"');}catch(e){}document.documentElement.dataset.theme=k.indexOf(v)>=0?v:'light';})();
`;

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="zh-CN" data-theme="light" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: themeBoot }} />
      </head>
      <body>{children}</body>
    </html>
  );
}
