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
// Opaque corners: macOS Tahoe synthesises glass edges for alpha-cornered legacy
// icons and that pass leaves a grey hook artifact at mid-left at 128-256pt.
await sharp(src, { density: 600 }).flatten({ background: "#0b0d11" }).resize(1024, 1024).png().toFile(dst);
console.log(`icon source ready: ${dst}`);
