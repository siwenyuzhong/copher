import type { Metadata, Viewport } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "Copher",
  description: "copher — 本地优先的编码智能体服务，可从手机远程控制",
  icons: {
    icon: "/icon.svg",
    // PWA 图标与各平台触摸图标，支撑"添加到主屏幕"安装。
    apple: "/apple-touch-icon.png",
  },
  manifest: "/manifest.webmanifest",
  // 安装到主屏幕时浏览器与状态栏用的主题色，与应用外壳底色一致。
  // 主题色在 Next 15 里归 viewport 导出管，不再写在 metadata 里。
  // static export 下不做预渲染优化，产物是纯静态壳
};

export const viewport: Viewport = {
  themeColor: "#0b0d11",
  width: "device-width",
  initialScale: 1,
  // Android WebView 默认把软键盘当覆盖层，输入框会被顶到键盘下面。
  // resizes-content 让可视视口随键盘收缩，配合输入框的 scrollIntoView 就能顶起来。
  interactiveWidget: "resizes-content",
};

// 主题在首屏绘制前落地，避免深浅色闪一下。默认：桌面浏览器浅色（亮着白墙的桌面应用
// 才是常态），手机 App（Tauri 壳）深色 —— 原生窗口底色已是 copher 深色画布，状态栏
// 图标走浅色，首帧必须同色，否则白底一闪、图标看不清。
// store 用 JSON 字符串读写这个键，所以这里也要 JSON.parse。认得的值只有五个，和 store 的
// Theme 联合一一对应；认不出的（手改过的存储、别处写进来的）回落到上面算出的默认值，
// 而不是让 <html> 带一个 globals.css 里没有的 data-theme —— 那会命中 :root 那组令牌，
// 首屏和水合后不一致就会闪一下。
const themeBoot = `
(function(){var k=['dark','light','monokai','beige','pink'];var mygo=new URLSearchParams(location.search).get('shell')==='mygo'||!!(window.mygo&&window.mygo.call);var inShell=!!(window.__TAURI__||window.__TAURI_INTERNALS__)||mygo;if(mygo)document.documentElement.dataset.mygo='1';if(inShell&&!mygo)document.documentElement.dataset.ft='1';var def=inShell?'dark':'light';var v=def,had=false;try{var raw=localStorage.getItem('copher_theme');if(raw!==null){v=JSON.parse(raw);had=true;}}catch(e){}document.documentElement.dataset.theme=(!had&&inShell&&v==='light')?'dark':(k.indexOf(v)>=0?v:def);try{if(mygo&&window.mygo&&window.mygo.call)window.mygo.call('Shell.SyncTheme',document.documentElement.dataset.theme);}catch(e){}var bars=window.CopherSystemBars;if(bars&&bars.setTheme)bars.setTheme(document.documentElement.dataset.theme);var s=true;try{s=JSON.parse(localStorage.getItem('copher_splash')||'true');}catch(e){}if(s===false)document.documentElement.dataset.splashOff='1';if(/[?&]ambient=(wake|notifier|tasks|ambient-tasks)([&#]|$)/.test(location.search))document.documentElement.dataset.ambient='1';var fu='',fc='',fus=100,fcs=100;try{fu=JSON.parse(localStorage.getItem('copher_font_ui_stack')||'""');fc=JSON.parse(localStorage.getItem('copher_font_code_stack')||'""');fus=JSON.parse(localStorage.getItem('copher_font_ui_size')||'100');fcs=JSON.parse(localStorage.getItem('copher_font_code_size')||'100');}catch(e){}if(fu)document.documentElement.style.setProperty('--font-sans-stack',fu);if(fc)document.documentElement.style.setProperty('--font-mono-stack',fc);var pct=function(v){return typeof v==='number'&&isFinite(v)?Math.max(1,Math.min(150,Math.round(v)))/100:1;};document.documentElement.style.setProperty('--ui-font-scale',String(pct(fus)));document.documentElement.style.setProperty('--code-font-scale',String(pct(fcs)));})();
`;

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="zh-CN" data-theme="light" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: themeBoot }} />
      </head>
      <body>
        {children}
        {/* PWA：注册 service worker，让手机端可安装并离线启动。桌面壳自带本地
            server，不需要离线外壳；旧版本在这里也注册过，而它的缓存会跟着 origin
            跨版本存活，升级后界面和版本号还停在上一版。桌面端因此主动注销并清空
            一次缓存，再重载到真正的新外壳。 */}
        <script
          dangerouslySetInnerHTML={{
            __html: `(function(){if(!('serviceWorker' in navigator))return;if(window.__TAURI__||window.__TAURI_INTERNALS__){navigator.serviceWorker.getRegistrations().then(function(rs){if(!rs.length)return;Promise.all(rs.map(function(r){return r.unregister();})).then(function(){function done(){if(sessionStorage.getItem('copher_sw_reset')==='1')return;sessionStorage.setItem('copher_sw_reset','1');location.reload();}if(window.caches){caches.keys().then(function(ks){return Promise.all(ks.map(function(k){return caches.delete(k);}));}).then(done,done);}else{done();}});}).catch(function(){});return;}window.addEventListener('load',function(){navigator.serviceWorker.register('/sw.js').then(function(reg){reg.update().catch(function(){});}).catch(function(){});});})();`,
          }}
        />
      </body>
    </html>
  );
}
