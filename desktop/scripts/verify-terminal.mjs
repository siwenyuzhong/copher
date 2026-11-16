// Drives web/src/lib/terminal.ts — the file the desktop window actually runs — against
// a real `copher serve -terminals`, in a scratch home and an empty workspace.
//
// Needs Node 22.6+ (run with --experimental-strip-types, which npm run verify:terminal
// passes). The client is copied to a temp dir with one rewrite: bundlers resolve "./api"
// while Node resolves it literally, so the specifier becomes "./api.ts". Everything else
// that runs here is byte-identical to what the browser runs.
import { spawn } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const repo = path.resolve(here, "..", "..");
const token = "verify-terminal-token";

// A port of our own, the same way the desktop shell picks one: a fixed number would
// silently talk to whatever happened to be listening there and blame the client.
const port = await new Promise((resolve, reject) => {
  const probe = net.createServer();
  probe.on("error", reject);
  probe.listen(0, "127.0.0.1", () => {
    const taken = probe.address().port;
    probe.close(() => resolve(taken));
  });
});
const origin = `http://127.0.0.1:${port}`;

function sidecar() {
  const dir = path.join(repo, "desktop", "src-tauri", "binaries");
  const hit = fs.existsSync(dir) ? fs.readdirSync(dir).find((n) => /^copher-/.test(n)) : null;
  if (!hit) throw new Error(`no sidecar in ${dir} — run \`npm --prefix desktop run sidecar\` first`);
  return path.join(dir, hit);
}

const home = fs.mkdtempSync(path.join(os.tmpdir(), "copher-terminal-home-"));
const work = fs.mkdtempSync(path.join(os.tmpdir(), "copher-terminal-work-"));
const lib = fs.mkdtempSync(path.join(os.tmpdir(), "copher-terminal-lib-"));
for (const name of ["terminal.ts", "api.ts"]) {
  const text = fs.readFileSync(path.join(repo, "web", "src", "lib", name), "utf8");
  fs.writeFileSync(path.join(lib, name), text.replaceAll('from "./api"', 'from "./api.ts"'));
}

// Scratch HOME, or the server would read this developer's own configuration — including
// the sandbox and interpreter it has configured for real work.
const server = spawn(sidecar(), ["serve", "-addr", `127.0.0.1:${port}`, "-token", token, "-db", path.join(home, "c.db"), "-dir", work, "-terminals"], {
  env: { ...process.env, HOME: home, XDG_CONFIG_HOME: path.join(home, ".config") },
  stdio: "ignore",
});
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Node's fetch wants an absolute URL; a browser resolves the client's relative paths
// against the document, so the harness supplies the same thing.
const realFetch = globalThis.fetch;
globalThis.fetch = (u, o) => realFetch(typeof u === "string" && u.startsWith("/") ? origin + u : u, o);
globalThis.location = new URL(`${origin}/`);
globalThis.history = { replaceState() {} };
const vault = new Map([["copher_token", token]]);
globalThis.localStorage = { getItem: (k) => vault.get(k) ?? null, setItem: (k, v) => vault.set(k, v) };

const failures = [];
function check(label, ok, detail = "") {
  console.log(`${ok ? "ok   " : "FAIL "} ${label}${detail ? ` — ${detail}` : ""}`);
  if (!ok) failures.push(label);
}

async function main() {
  let ready = false;
  for (let i = 0; i < 60 && !ready; i++) {
    await sleep(250);
    ready = (await realFetch(`${origin}/healthz`).catch(() => null))?.ok;
  }
  if (!ready) throw new Error("copher serve never came up");

  const term = await import(path.join(lib, "terminal.ts"));
  check("scope starts empty", (await term.listTerminals()).length === 0);

  const info = await term.spawnTerminal(90, 28);
  check("spawn returns a terminal", typeof info?.id === "string" && info.pid > 0, JSON.stringify(info));

  const seen = [];
  let size = null;
  let exited = false;
  const handle = term.openTerminal(info.id, undefined, { cursor: 0 }, {
    ready: (r) => {
      size = [r.cols, r.rows];
    },
    output: (bytes) => seen.push(Buffer.from(bytes).toString("utf8")),
    notice: () => {},
    exit: () => {
      exited = true;
    },
    gone: () => {},
    refused: () => {},
  });
  await sleep(800);
  check("handshake reports the live size", String(size) === "90,28", String(size));

  const marker = `copher-m4-${process.pid}`;
  handle.send(`printf '${marker}\\n'\r`);
  await sleep(1200);
  check("keystrokes reach the shell and come back", seen.join("").includes(marker), JSON.stringify(seen.join("").slice(0, 120)));

  handle.resize(120, 40);
  await sleep(400);
  const [alive] = await term.listTerminals();
  check("resize lands on the server", alive?.cols === 120 && alive?.rows === 40, JSON.stringify(alive));

  // A tab closing is not a kill: the program keeps running, and a new socket reads the
  // ring buffer from the beginning, which is what the panel relies on when reopened.
  handle.close();
  await sleep(400);
  const replayed = [];
  const second = term.openTerminal(info.id, undefined, { cursor: 0 }, {
    ready: () => {},
    output: (bytes) => replayed.push(Buffer.from(bytes).toString("utf8")),
    notice: () => {},
    exit: () => {},
    gone: () => {},
    refused: () => {},
  });
  await sleep(800);
  check("a reconnect replays what the ring buffer holds", replayed.join("").includes(marker));
  second.close();

  await term.killTerminal(info.id);
  check("kill takes it out of the list", (await term.listTerminals()).length === 0);

  // The exit frame is what tells the panel to stop reconnecting to a finished program.
  const done = await term.spawnTerminal(80, 24);
  const watcher = term.openTerminal(done.id, undefined, { cursor: 0 }, {
    ready: () => {},
    output: () => {},
    notice: () => {},
    exit: () => {
      exited = true;
    },
    gone: () => {},
    refused: () => {},
  });
  await sleep(300);
  exited = false;
  await term.killTerminal(done.id);
  await sleep(900);
  check("an exited program sends one exit frame", exited);
  watcher.close();
}

try {
  await main();
} finally {
  server.kill("SIGTERM");
  for (const dir of [home, work, lib]) fs.rmSync(dir, { recursive: true, force: true });
}

if (failures.length) {
  console.error(`\n${failures.length} check(s) failed: ${failures.join(", ")}`);
  process.exit(1);
}
console.log("\nterminal client protocol verified");
