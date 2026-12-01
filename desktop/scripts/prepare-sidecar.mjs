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

// The phone proxy is third sidecar built from this repo. It sits between frp and
// `copher serve`, smoothing the cross-origin Tauri origin away; the desktop app
// starts it against whichever port `copher serve` picked this run.
const proxyName = `mobile-proxy-${triple}${triple.includes("windows") ? ".exe" : ""}`;
execFileSync("go", ["build", "-o", path.join(out, proxyName), "./mobile-proxy"], {
  cwd: repo,
  stdio: "inherit",
  env: { ...process.env, GOOS, GOARCH, CGO_ENABLED: "0" },
});
console.log(`mobile-proxy sidecar ready: ${path.join(out, proxyName)} (${GOOS}/${GOARCH})`);

// The FreeTokens gateway is a second sidecar built from the sibling free_tokens
// checkout (its own Go module). Rebuild it when that source is there so the
// bundle never ships a stale gateway; otherwise keep whatever binary is already
// in binaries/, which is how machines without the sibling repo still build.
const ftSrc = process.env.FREE_TOKENS_DIR ?? path.resolve(repo, "..", "free_tokens");
const ftName = `freetokens-${triple}${triple.includes("windows") ? ".exe" : ""}`;
if (fs.existsSync(path.join(ftSrc, "cmd", "freetokens"))) {
  execFileSync("go", ["build", "-o", path.join(out, ftName), "./cmd/freetokens"], {
    cwd: ftSrc,
    stdio: "inherit",
    env: { ...process.env, GOOS, GOARCH, CGO_ENABLED: "0" },
  });
  console.log(`freetokens sidecar ready: ${path.join(out, ftName)} (${GOOS}/${GOARCH})`);
} else {
  console.warn(`freetokens sidecar source not found at ${ftSrc}; keeping ${ftName}`);
}
