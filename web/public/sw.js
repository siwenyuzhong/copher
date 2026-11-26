// Copher 手机端 PWA service worker。
//
// 缓存只服务一件事：断网时还能画出外壳。因此只有带内容哈希的静态资源走
// 缓存优先，页面导航走网络优先（失败才回退缓存），/healthz 与 /api/ 一律
// 放行网络。
//
// 旧版本把导航和 /healthz 也缓存了，且缓存优先：装上新版后界面和版本号仍
// 停在上一版，直到手动清缓存。v2 换掉缓存名，激活时把旧缓存整个删掉。
const VERSION = "copher-pwa-v2";
const APP_SHELL = "copher-shell-" + VERSION;

self.addEventListener("install", (event) => {
  event.waitUntil(self.skipWaiting());
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(
        keys.filter((k) => k !== APP_SHELL).map((k) => caches.delete(k)),
      );
      await self.clients.claim();
    })(),
  );
});

// 只有 Next 导出的哈希资源与图标可以长期缓存；其余路径（/healthz、/api/、
// 终端、下载）都是实时内容，交给网络。
function isStaticAsset(pathname) {
  return (
    pathname.startsWith("/_next/static/") ||
    pathname === "/manifest.webmanifest" ||
    pathname === "/favicon.ico" ||
    pathname.startsWith("/icon") ||
    pathname.startsWith("/apple-touch-icon")
  );
}

async function networkFirst(req) {
  const cache = await caches.open(APP_SHELL);
  try {
    const res = await fetch(req);
    if (res.ok) await cache.put(req, res.clone());
    return res;
  } catch (err) {
    const cached = await cache.match(req);
    if (cached) return cached;
    // 桌面壳升级会换掉 ?v=，离线回退时仍用同一个外壳。
    const shell = await cache.match("/");
    if (shell) return shell;
    throw err;
  }
}

async function cacheFirst(req) {
  const cached = await caches.match(req);
  if (cached) return cached;
  try {
    const res = await fetch(req);
    if (res.ok) {
      const cache = await caches.open(APP_SHELL);
      cache.put(req, res.clone());
    }
    return res;
  } catch {
    return new Response("", { status: 504, statusText: "offline" });
  }
}

self.addEventListener("fetch", (event) => {
  const req = event.request;
  const url = new URL(req.url);

  if (req.method !== "GET" || url.origin !== self.location.origin) return;

  if (req.mode === "navigate") {
    event.respondWith(networkFirst(req));
    return;
  }

  if (!isStaticAsset(url.pathname)) return;

  event.respondWith(cacheFirst(req));
});

self.addEventListener("message", (event) => {
  if (event.data === "skipWaiting") self.skipWaiting();
});
