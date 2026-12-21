// WKWebView 在真实触控板/鼠标滚动期间会挂起合成器（CoreAnimation）动画：
// 动画时钟照走，画面却不提交，转圈看起来冻住，手停才恢复。合成事件复现不了，
// 只有物理输入触发。主线程 rAF 改 transform 走的是普通 layer commit，滚动时
// 照常上屏 —— 桌面壳里改用它驱动转圈；浏览器/手机端没有这个问题，保留 CSS 动画。

// 包含任务列表里那颗 .tasks-spin：它和 .anim-spin 一样是 CSS 关键帧动画，
// 在 WKWebView 滚动时同样会被挂起，必须一起交给 JS 驱动（用户看到的三处冻结：
// A 区任务列表、B 区标题「运行中」、对话框上方「等待模型响应」）。
const SELECTOR = ".anim-spin,.animate-spin,.tasks-spin,.stream-ring";

export function startSpinDriver() {
  if (typeof window === "undefined") return;
  // MyGo 壳和 Tauri 壳都用 WKWebView，滚动时都会挂起合成器动画，都要 JS 驱动转圈。
  // MyGo 没有 __TAURI__，它靠 window.mygo.call / <html data-mygo> 暴露身份。
  const tauri = "__TAURI__" in window || "__TAURI_INTERNALS__" in window;
  const mygo =
    typeof (window as any).mygo?.call === "function" ||
    document.documentElement.dataset.mygo === "1";
  if (!tauri && !mygo) return;
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  if (reduced.matches) return;

  const els = new Set<HTMLElement>();
  let raf = 0;
  let dirty = true;

  const scan = () => {
    document.querySelectorAll<HTMLElement>(SELECTOR).forEach((el) => {
      if (!els.has(el)) {
        el.style.animation = "none";
        els.add(el);
      }
    });
  };

  const frame = (now: number) => {
    raf = 0;
    if (dirty) {
      dirty = false;
      scan();
    }
    for (const el of els) {
      if (!el.isConnected || !el.matches(SELECTOR)) {
        els.delete(el);
        el.style.transform = "";
        el.style.animation = "";
        continue;
      }
      const period = el.classList.contains("stream-ring") ? 700 : 900;
      const ang = ((now % period) / period) * 360;
      el.style.transform = `translateZ(0) rotate(${ang}deg)`;
    }
    if (els.size > 0 || dirty) raf = requestAnimationFrame(frame);
  };

  const kick = () => {
    dirty = true;
    if (!raf) raf = requestAnimationFrame(frame);
  };

  new MutationObserver(kick).observe(document.body, { childList: true, subtree: true });
  kick();
}