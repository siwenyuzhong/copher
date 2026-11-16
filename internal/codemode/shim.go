package codemode

// shimSource is the module every script runs behind. It owns the two things a
// model-written script must not be able to break: stdout, which carries only the
// protocol, and the process lifetime, which ends when the top level is done.
const shimSource = `// Copher Code Mode shim. Do not edit: generated for every run.
const pending = new Map();
let nextID = 1;

function send(msg) {
  process.stdout.write(JSON.stringify(msg) + "\n");
}

function rpc(method, params) {
  return new Promise((resolve, reject) => {
    const id = nextID++;
    pending.set(id, { resolve, reject });
    try {
      send({ jsonrpc: "2.0", id, method, params });
    } catch (err) {
      pending.delete(id);
      reject(err);
    }
  });
}

function record(obj) {
  try {
    process.stderr.write(JSON.stringify(obj) + "\n");
  } catch (err) {
    process.stderr.write(JSON.stringify({ __copher: "console", level: "error", text: "unprintable value: " + String(err && err.message) }) + "\n");
  }
}

function render(arg) {
  if (typeof arg === "string") return arg;
  if (arg instanceof Error) return arg.stack || arg.message || String(arg);
  try {
    return JSON.stringify(arg);
  } catch (err) {
    return String(arg);
  }
}

// console goes to stderr: a line the model prints must never be mistaken for a
// protocol frame.
for (const level of ["log", "info", "warn", "error", "debug", "trace"]) {
  console[level] = (...args) => record({ __copher: "console", level, text: args.map(render).join(" ") });
}

let buf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buf += chunk;
  let nl;
  while ((nl = buf.indexOf("\n")) >= 0) {
    const line = buf.slice(0, nl).trim();
    buf = buf.slice(nl + 1);
    if (!line) continue;
    let msg;
    try { msg = JSON.parse(line); } catch (err) { continue; }
    if (msg.id !== undefined && pending.has(msg.id)) {
      const wait = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) wait.reject(new Error(msg.error.message || "host error"));
      else wait.resolve(msg.result);
    }
  }
});
process.stdin.on("end", () => {
  for (const [id, wait] of [...pending]) {
    pending.delete(id);
    wait.reject(new Error("the host closed the connection"));
  }
});

export function install() {
  globalThis.availableTools = [];
  globalThis.tools = new Proxy({}, {
    get(_target, name) {
      if (typeof name !== "string") return undefined;
      return async (args) => {
        const res = await rpc("tools/call", { name, arguments: args === undefined ? {} : args });
        if (res && res.isError) throw new Error(res.text);
        if (res && res.json !== undefined && res.json !== null) return res.json;
        return res ? res.text : null;
      };
    },
    has() { return true; },
    ownKeys() { return globalThis.availableTools.slice(); },
    getOwnPropertyDescriptor() { return { enumerable: true, configurable: true }; },
  });
}

export async function listTools() {
  const res = await rpc("tools/list", {});
  globalThis.availableTools = (res && res.tools ? res.tools : []).map((t) => t.name);
  return globalThis.availableTools;
}

export function fail(err) {
  exitWith(1, safeLine({ __copher: "error", text: (err && (err.stack || err.message)) || String(err) }));
}

// done reports the exported value and lets the process end.
export function done(value) {
  let raw;
  try {
    raw = JSON.stringify(value === undefined ? null : value);
  } catch (err) {
    return fail(new Error("the exported value cannot be JSON-encoded: " + (err && err.message)));
  }
  exitWith(0, '{"__copher":"result","value":' + raw + "}");
}

// The exit waits for the write callback on purpose: to a pipe, stderr is
// asynchronous in node, so a bare process.exit() throws away everything the
// script printed a moment earlier. Destroying stdin is what releases the event
// loop the stream listener is holding open.
function exitWith(code, line) {
  const quit = () => {
    try { process.stdin.destroy(); } catch (err) {}
    process.exit(code);
  };
  try {
    process.stderr.write(line + "\n", quit);
  } catch (err) {
    quit();
  }
}

function safeLine(obj) {
  try {
    return JSON.stringify(obj);
  } catch (err) {
    return '{"__copher":"error","text":"unreportable failure"}';
  }
}
`

// entrySource is the module node is pointed at. The model's code is a separate
// module so its own imports and top-level await behave the way they would in a
// file it wrote itself.
const entrySource = `import { install, listTools, done, fail } from "./shim.mjs";

try {
  install();
  await listTools();
  const mod = await import("./user.mjs");
  let value = mod.default;
  if (value && typeof value.then === "function") value = await value;
  done(value);
} catch (err) {
  fail(err);
}
`
