// Builds the copher sidecar the bundle will carry, under the name Tauri's
// externalBin expects: binaries/copher-<rust target triple>[.exe].
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = path.resolve(here, "..", "..");
const out = path.join(here, "..", "src-tauri", "binaries");

// The UI is go:embed'ed into this binary, so a stale internal/httpapi/ui means a
// bundle that shows the placeholder page instead of copher.
const ui = path.join(repo, "internal", "httpapi", "ui");
if (!fs.existsSync(path.join(ui, "index.html")) || !fs.existsSync(path.join(ui, "_next"))) {
  throw new Error(
    `${ui} has no web export — run \`npm --prefix web ci && npm --prefix web run build\` first`,
  );
}

const host = execFileSync("rustc", ["-vV"], { encoding: "utf8" }).match(/^host: (\S+)$/m);
const triple = process.env.TAURI_TARGET_TRIPLE ?? host?.[1];
if (!triple) throw new Error("could not read the rustc host triple");
const name = `copher-${triple}${triple.includes("windows") ? ".exe" : ""}`;

// The name carries the triple, so GOOS/GOARCH have to be set to match it
// (TAURI_TARGET_TRIPLE only exists for cross builds driven by CI). Guessing wrong
// here would ship the host binary under a foreign name and fail only at runtime.
const goTarget = {
  "x86_64": "amd64",
  "aarch64": "arm64",
  "arm64": "arm64",
  "i686": "386",
};
const goOS = { darwin: "darwin", linux: "linux", windows: "windows" };

function targetFor(t) {
  const [arch, , os] = t.split("-");
  const GOARCH = goTarget[arch];
  const GOOS = goOS[os];
  if (!GOARCH || !GOOS) throw new Error(`unrecognized rust target triple: ${t}`);
  return { GOOS, GOARCH };
}

const { GOOS, GOARCH } = targetFor(triple);

fs.mkdirSync(out, { recursive: true });
// No cgo anywhere in this module graph (sqlite here is the pure-Go modernc one), so
// turning it off is what makes a cross build reproducible rather than accidental.
execFileSync("go", ["build", "-o", path.join(out, name), "./cmd/copher"], {
  cwd: repo,
  stdio: "inherit",
  env: { ...process.env, GOOS, GOARCH, CGO_ENABLED: "0" },
});
console.log(`sidecar ready: ${path.join(out, name)} (${GOOS}/${GOARCH})`);
