// Smoke-tests a built bundle the way an installer would: the sidecar is really
// inside it, the app boots against a scratch HOME and its own state directory, its
// server answers /healthz, and quitting leaves no process or port behind.
//
// Run after `npm run build`. Exit code is non-zero on the first failed assertion.
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const desktop = path.resolve(here, "..");
const bundleRoots = [
  path.join(desktop, "src-tauri", "target", "release", "bundle"),
  path.join(desktop, "src-tauri", "target", "debug", "bundle"),
];

const failures = [];
function check(label, ok, detail = "") {
  console.log(`${ok ? "ok   " : "FAIL "} ${label}${detail ? ` — ${detail}` : ""}`);
  if (!ok) failures.push(label);
}

function bundleDir(...parts) {
  for (const root of bundleRoots) {
    const dir = path.join(root, ...parts);
    if (fs.existsSync(dir)) return dir;
  }
  return null;
}

function firstFile(dir, match) {
  if (!dir) return null;
  const hit = fs.readdirSync(dir).filter((n) => match(n)).sort().pop();
  return hit ? path.join(dir, hit) : null;
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// The log line naming the port is written right after spawn, before the sidecar has
// opened a listener, so "addr appeared" is not the same as "the port accepts": a cold
// Go runtime plus the first SQLite open easily outlasts one poll. Without this the
// check dies with ECONNREFUSED on a bundle that is fine.
async function waitForHealth(url, tries = 40) {
  for (let i = 0; i < tries; i++) {
    try {
      return await fetch(url);
    } catch {
      await sleep(500);
    }
  }
  return null;
}

// lsof and pgrep report "nothing matched" with exit code 1, which is a result here
// rather than a failure of the check.
function probe(cmd, args) {
  try {
    return execFileSync(cmd, args, { encoding: "utf8" });
  } catch (e) {
    if (e.status === 1) return e.stdout ?? "";
    throw e;
  }
}

// — macOS: mount the dmg, run the app, talk to its server, quit cleanly —

async function verifyMacOS() {
  const app = bundleDir("macos", "Copher Freetokens.app");
  check("Copher Freetokens.app bundled", app !== null, app ?? bundleRoots.join(", "));
  if (!app) return;

  const dmg = firstFile(bundleDir("dmg"), (n) => n.endsWith(".dmg"));
  check("disk image built", dmg !== null, dmg ?? "");

  // externalBin lands next to the main executable, named without the triple.
  const sidecar = path.join(app, "Contents", "MacOS", "copher");
  check(
    "sidecar inside the app",
    fs.existsSync(sidecar) && fs.statSync(sidecar).size > 1_000_000,
    fs.existsSync(sidecar) ? `${Math.round(fs.statSync(sidecar).size / 1e6)} MB` : sidecar,
  );

  let mounted = null;
  if (dmg) {
    mounted = path.join(os.tmpdir(), `copher-dmg-${process.pid}`);
    fs.rmSync(mounted, { recursive: true, force: true });
    fs.mkdirSync(mounted, { recursive: true });
    try {
      execFileSync("hdiutil", ["attach", "-nobrowse", "-readonly", "-mountpoint", mounted, dmg], {
        stdio: "pipe",
      });
      check("dmg contains the app", fs.existsSync(path.join(mounted, "Copher Freetokens.app")));
    } catch (e) {
      check("dmg mounts", false, String(e).slice(0, 200));
    } finally {
      try {
        execFileSync("hdiutil", ["detach", "-force", mounted], { stdio: "pipe" });
      } catch {}
    }
  }

  // A scratch HOME is not enough on macOS: Tauri answers its path APIs from
  // NSHomeDirectory, which ignores $HOME, so the shell is told where to keep its own
  // files. HOME still matters — the sidecar is a Go program and does honor it — and
  // together the two keep the developer's preferences, log, window state and database
  // out of this run's blast radius.
  const state = fs.mkdtempSync(path.join(os.tmpdir(), "copher-verify-state-"));
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "copher-verify-home-"));
  const workspace = fs.mkdtempSync(path.join(os.tmpdir(), "copher-verify-ws-"));
  const log = path.join(state, "Logs", "copher-serve.log");
  const child = spawn(path.join(app, "Contents", "MacOS", "copher-desktop"), [], {
    env: {
      ...process.env,
      HOME: home,
      COPHER_DESKTOP_STATE: state,
      COPHER_WORKSPACE: workspace,
    },
    stdio: "ignore",
    detached: true,
  });
  child.unref();

  try {
    let addr = null;
    for (let i = 0; i < 60 && !addr; i++) {
      await sleep(500);
      const text = fs.existsSync(log) ? fs.readFileSync(log, "utf8") : "";
      addr = text.match(/addr=(127\.0\.0\.1:\d+)/g)?.pop() ?? null;
      if (child.killed) break;
    }
    check("server reported its address", addr !== null, addr ?? `no ${log}`);
    if (!addr) return;

    const port = addr.split(":")[1];
    const health = await waitForHealth(`http://127.0.0.1:${port}/healthz`);
    check("healthz answers without a token", health !== null && health.status === 200, health === null ? `port ${port} never accepted a connection` : `status ${health.status}`);
    if (!health) return;
    const body = await health.json();
    check("healthz reports a version", typeof body.version === "string", body.version ?? "");

    const blocked = await fetch(`http://127.0.0.1:${port}/api/sessions`);
    check("api refuses an unauthenticated request", blocked.status === 401, `status ${blocked.status}`);

    const listening = probe("lsof", ["-nP", `-iTCP:${port}`, "-sTCP:LISTEN", "-F", "p"])
      .split("\n")
      .filter((l) => l.startsWith("p"));
    check("exactly one process listens", listening.length === 1, listening.join(" "));

    // /api/terminals is the one route here that runs a program with no permission
    // prompt in front of it, and the server leaves it unregistered unless the shell
    // asks. The banner names the pid, so the command line is the direct proof.
    const logText = fs.readFileSync(log, "utf8");
    const banner = (logText.match(/=== copher serve pid=\d+ [^\n]*/g) ?? []).pop() ?? "";
    const sidecarPid = banner.match(/pid=(\d+)/)?.[1];
    const args = sidecarPid ? probe("ps", ["-o", "args=", "-p", sidecarPid]) : "";
    // Redacted and shortened: this script's own stdout is how a CI log would leak it,
    // and the interesting part is the flags at the end, not a 120-character bundle path.
    const shown = args
      .replace(/-token\s+\S+/, "-token ***")
      .replace(/-dir\s+\S+/, "-dir <workspace>")
      .replace(/^.*?\/MacOS\/copher\b/, "copher")
      .trim();
    check("sidecar serves browser terminals", args.includes("-terminals"), shown);
    // The token is handed over on the command line and never written down: this log is
    // the one file a curious person can read without the user's password. Compare against
    // the value the process actually got, because "token" as a word appears in the
    // server's own startup banner ("auth: bearer token required").
    const secret = args.match(/-token\s+(\S+)/)?.[1] ?? "";
    check("token never reached the log", secret !== "" && !logText.includes(secret), secret === "" ? "no token in argv" : "");

    try {
      const title = execFileSync("osascript", [
        "-e",
        'tell application "System Events" to get name of window 1 of (first process whose unix id is ' +
          child.pid +
          ")",
      ], { encoding: "utf8" }).trim();
      check("window is titled Copher Freetokens", title.startsWith("Copher Freetokens"), title);
    } catch (e) {
      console.log(`note  window title unreadable (needs Accessibility permission): ${e.message}`);
    }

    child.kill("SIGTERM");
    let gone = false;
    for (let i = 0; i < 30 && !gone; i++) {
      await sleep(500);
      gone = !processExists(child.pid);
    }
    check("app quit on SIGTERM", gone);

    // The sidecar watches its parent precisely so a killed shell cannot strand a
    // server holding a port and a token.
    await sleep(3000);
    const orphans = probe("pgrep", ["-f", path.join(app, "Contents", "MacOS", "copher")])
      .trim()
      .split("\n")
      .filter(Boolean);
    check("no orphaned sidecar", orphans.length === 0, `pids ${orphans.join(", ")}`);

    const stillListening = probe("lsof", ["-nP", `-iTCP:${port}`, "-sTCP:LISTEN"]).trim();
    check("port released after quit", stillListening === "", stillListening);
  } finally {
    if (processExists(child.pid)) child.kill("SIGKILL");
    fs.rmSync(home, { recursive: true, force: true });
    fs.rmSync(state, { recursive: true, force: true });
    fs.rmSync(workspace, { recursive: true, force: true });
  }
}

function processExists(pid) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

// — Linux: the deb has to carry the sidecar; running it needs a display, CI has none —

function verifyLinux() {
  const deb = firstFile(bundleDir("deb"), (n) => n.endsWith(".deb"));
  check("deb built", deb !== null, deb ?? "");
  if (!deb) return;
  const listing = execFileSync("dpkg-deb", ["-c", deb], { encoding: "utf8" });
  // The sidecar keeps its target triple on Linux, so match on both names rather
  // than assuming how the bundler renames it.
  const bins = listing.split("\n").filter((l) => /bin\/copher/.test(l));
  check("deb ships shell + sidecar", bins.length >= 2, bins.join("\n"));
}

// — Windows: the installer is built by the Windows job and cannot be inspected here —

function verifyWindows() {
  const exe = firstFile(bundleDir("nsis"), (n) => n.endsWith(".exe")) ?? firstFile(bundleDir("wix"), (n) => n.endsWith(".msi"));
  check("windows installer built", exe !== null, exe ?? "");
}

const platform = process.argv[2] ?? os.platform();
if (platform === "darwin") await verifyMacOS();
else if (platform === "linux") verifyLinux();
else if (platform === "win32") verifyWindows();
else {
  console.error(`unsupported platform: ${platform}`);
  process.exit(2);
}

if (failures.length) {
  console.error(`\n${failures.length} check(s) failed: ${failures.join(", ")}`);
  process.exit(1);
}
console.log("\npackaged bundle verified");
