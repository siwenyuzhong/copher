// Rasterises the app's own SVG mark into the 1024² square PNG `tauri icon`
// wants. sharp comes from web/node_modules, so no second install.
import { createRequire } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = path.resolve(here, "..", "..");
const require = createRequire(path.join(repo, "web", "package.json"));

let sharp;
try {
  sharp = require("sharp");
} catch {
  throw new Error("sharp is missing — run `npm ci` in web/ first");
}

const src = path.join(repo, "web", "public", "icon.svg");
const dst = path.join(here, "..", "icon-source.png");
// macOS 自带 "superellipse" 遮罩的只有圆角矩形那套资源；一个直角 PNG 会被 Dock 原样
// 摆出来，就是"方方正正"的来历。这里先把源图裁成 Apple 图标模板的圆角比例 —— 圆角
// 直径约为边长的 22.37%（819/1024 半径），四角透明交给系统合成 —— 再栅格化。
// 半像素内缩让抗锯齿的边缘有地方落在画布内，不留一条直角毛边。
const RADIUS = Math.round(1024 * 0.2237);
const roundedMask = Buffer.from(
  `<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024">
     <rect x="0.5" y="0.5" width="1023" height="1023" rx="${RADIUS}" ry="${RADIUS}" fill="#fff"/>
   </svg>`,
);
await sharp(src, { density: 600 })
  .resize(1024, 1024)
  .composite([{ input: roundedMask, blend: "dest-in" }])
  .png()
  .toFile(dst);
console.log(`icon source ready (rounded, r=${RADIUS}): ${dst}`);
