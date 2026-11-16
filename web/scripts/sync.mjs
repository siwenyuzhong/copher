#!/usr/bin/env node
// 把 next build 的静态导出产物同步进 Go 的 embed 目录 internal/httpapi/ui/。
// 整目录清空后替换，避免旧产物残留；保留一个最小占位 index.html 不在这里做
// （占位文件由仓库自身维护，构建成功后会被真实产物覆盖）。
import { execSync } from "node:child_process";
import { cpSync, rmSync, existsSync, readdirSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const webDir = resolve(here, "..");
const outDir = join(webDir, "out");
const repoRoot = resolve(webDir, "..");
const uiDir = join(repoRoot, "internal", "httpapi", "ui");

if (!existsSync(outDir) || readdirSync(outDir).length === 0) {
  console.error("[sync] 找不到构建产物 web/out —— 请先运行 `next build`");
  process.exit(1);
}
if (!existsSync(join(outDir, "index.html"))) {
  console.error("[sync] web/out 里没有 index.html，export 可能未成功");
  process.exit(1);
}

rmSync(uiDir, { recursive: true, force: true });
cpSync(outDir, uiDir, { recursive: true });
console.log(`[sync] out/ -> ${uiDir}`);
