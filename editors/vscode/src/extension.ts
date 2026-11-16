import * as vscode from "vscode";
import { spawn, ChildProcess } from "child_process";
import { Writable, Readable } from "stream";

// MCP protocol version the `copher mcp` stdio server advertises.
const PROTOCOL_VERSION = "2025-03-26";

// Per-request response deadline. Server startup can be slow on first spawn,
// so the initialize handshake gets a longer window than routine calls.
const DEFAULT_TIMEOUT_MS = 15_000;
const INITIALIZE_TIMEOUT_MS = 30_000;

// How much of the child's stderr we retain for error messages.
const STDERR_TAIL_LIMIT = 4_096;

interface RpcErrorObject {
  code: number;
  message: string;
  data?: unknown;
}

// A line as it arrives from the server: it may be a response to one of our
// requests (no `method`), or a server-initiated request/notification.
interface RpcInbound {
  jsonrpc?: string;
  id?: number | string;
  method?: string;
  result?: unknown;
  error?: RpcErrorObject;
}

interface RpcRequest {
  jsonrpc: "2.0";
  id: number;
  method: string;
  params?: unknown;
}

interface RpcNotification {
  jsonrpc: "2.0";
  method: string;
  params?: unknown;
}

interface PendingRequest {
  resolve: (result: unknown) => void;
  reject: (err: Error) => void;
  timer: NodeJS.Timeout;
}

interface RawTool {
  name?: unknown;
  description?: unknown;
}

interface ToolsListResult {
  tools?: unknown;
}

interface ToolContentItem {
  type?: unknown;
  text?: unknown;
}

interface CallToolResult {
  content?: unknown;
  isError?: unknown;
}

export interface ToolInfo {
  name: string;
  description: string;
}

export interface CallToolArgs {
  tool?: string;
  input?: Record<string, unknown>;
}

function toError(err: unknown): Error {
  return err instanceof Error ? err : new Error(String(err));
}

/**
 * A minimal, dependency-free MCP client that talks JSON-RPC 2.0 to a child
 * process over newline-delimited stdio (one JSON object per line).
 */
class McpStdioClient {
  private readonly child: ChildProcess;
  private readonly stdin: Writable;
  private readonly stdout: Readable;

  private nextId = 1;
  private readonly pending = new Map<number, PendingRequest>();
  private inboundBuffer = "";
  private stderrTail = "";

  private dead = false;
  private deathReason = "";
  private disposed = false;
  private exitHandler: ((message: string) => void) | undefined;

  constructor(command: string, args: readonly string[]) {
    const child = spawn(command, [...args], { stdio: ["pipe", "pipe", "pipe"] });
    if (!child.stdin || !child.stdout) {
      child.kill();
      throw new Error("the spawned process did not expose stdin/stdout pipes");
    }
    this.child = child;
    this.stdin = child.stdin;
    this.stdout = child.stdout;

    if (child.stderr) {
      child.stderr.on("data", (chunk: Buffer) => {
        this.stderrTail = (this.stderrTail + chunk.toString("utf8")).slice(-STDERR_TAIL_LIMIT);
      });
    }

    this.stdout.on("data", (chunk: Buffer) => this.consumeChunk(chunk));

    child.on("error", (err: Error) => {
      this.markDead(`failed to run "${command}": ${err.message}`);
    });
    child.on("close", (code: number | null) => {
      this.markDead(`process exited${code === null ? "" : ` with code ${code}`}`);
    });
  }

  onExit(handler: (message: string) => void): void {
    this.exitHandler = handler;
  }

  isDead(): boolean {
    return this.dead;
  }

  /** Human-readable reason the server is unavailable, including stderr tail. */
  deathMessage(): string {
    const tail = this.stderrTail.trim();
    const base = `copher MCP server is not running (${this.deathReason || "not started"})`;
    return tail ? `${base}\nstderr tail:\n${tail}` : base;
  }

  call(method: string, params?: unknown, timeoutMs: number = DEFAULT_TIMEOUT_MS): Promise<unknown> {
    if (this.dead) {
      return Promise.reject(new Error(this.deathMessage()));
    }
    const id = this.nextId++;
    return new Promise<unknown>((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`copher MCP: request "${method}" timed out after ${timeoutMs}ms`));
      }, timeoutMs);
      this.pending.set(id, { resolve, reject, timer });
      const request: RpcRequest = { jsonrpc: "2.0", id, method, params };
      try {
        this.send(request, id);
      } catch (err) {
        clearTimeout(timer);
        this.pending.delete(id);
        reject(toError(err));
      }
    });
  }

  notify(method: string, params?: unknown): void {
    if (this.dead) {
      return;
    }
    const notification: RpcNotification = { jsonrpc: "2.0", method, params };
    this.send(notification);
  }

  async listTools(): Promise<ToolInfo[]> {
    const result = (await this.call("tools/list", {})) as ToolsListResult;
    const raw = Array.isArray(result.tools) ? result.tools : [];
    const tools: ToolInfo[] = [];
    for (const entry of raw as RawTool[]) {
      if (!entry || typeof entry.name !== "string" || entry.name === "") {
        continue;
      }
      tools.push({ name: entry.name, description: typeof entry.description === "string" ? entry.description : "" });
    }
    return tools;
  }

  async callTool(name: string, input: Record<string, unknown>): Promise<string> {
    const result = (await this.call("tools/call", { name, arguments: input })) as CallToolResult;
    const items = Array.isArray(result.content) ? (result.content as ToolContentItem[]) : [];
    const text = items
      .filter((item) => item && item.type === "text" && typeof item.text === "string")
      .map((item) => item.text as string)
      .join("\n");
    if (result.isError === true) {
      throw new Error(text.trim() !== "" ? text : "copher MCP tool reported an error");
    }
    return text;
  }

  dispose(): void {
    if (this.disposed) {
      return;
    }
    this.disposed = true;
    this.markDead("extension deactivated");
    try {
      this.stdin.end();
    } catch {
      // The pipe may already be gone; nothing useful to do here.
    }
    if (!this.child.killed) {
      this.child.kill();
    }
  }

  private send(message: RpcRequest | RpcNotification, requestId?: number): void {
    const line = `${JSON.stringify(message)}\n`;
    this.stdin.write(line, (err?: Error | null) => {
      if (!err || requestId === undefined) {
        return;
      }
      const pending = this.pending.get(requestId);
      if (pending) {
        this.pending.delete(requestId);
        clearTimeout(pending.timer);
        pending.reject(new Error(`copher MCP: failed to write request: ${err.message}`));
      }
    });
  }

  private consumeChunk(chunk: Buffer): void {
    this.inboundBuffer += chunk.toString("utf8");
    let newline = this.inboundBuffer.indexOf("\n");
    while (newline !== -1) {
      const line = this.inboundBuffer.slice(0, newline).trim();
      this.inboundBuffer = this.inboundBuffer.slice(newline + 1);
      if (line !== "") {
        this.handleLine(line);
      }
      newline = this.inboundBuffer.indexOf("\n");
    }
  }

  private handleLine(line: string): void {
    let message: RpcInbound;
    try {
      message = JSON.parse(line) as RpcInbound;
    } catch {
      // Not a JSON-RPC object we understand; ignore the stray line.
      return;
    }
    // A response carries an id but no method; anything else is server-initiated
    // and is not handled by this scaffold.
    if (message.method !== undefined || typeof message.id !== "number") {
      return;
    }
    const pending = this.pending.get(message.id);
    if (!pending) {
      return;
    }
    this.pending.delete(message.id);
    clearTimeout(pending.timer);
    if (message.error) {
      pending.reject(new Error(`copher MCP error ${message.error.code}: ${message.error.message}`));
    } else {
      pending.resolve(message.result);
    }
  }

  private markDead(reason: string): void {
    if (this.dead) {
      return;
    }
    this.dead = true;
    this.deathReason = reason;
    const pending = [...this.pending.values()];
    this.pending.clear();
    for (const entry of pending) {
      clearTimeout(entry.timer);
      entry.reject(new Error(this.deathMessage()));
    }
    if (!this.disposed && this.exitHandler) {
      this.exitHandler(this.deathMessage());
    }
  }
}

let client: McpStdioClient | undefined;

export function activate(context: vscode.ExtensionContext): void {
  const config = vscode.workspace.getConfiguration("copher");
  const binaryPath = config.get<string>("path", "copher");
  const binaryArgs = config.get<string[]>("args", ["mcp"]);

  const status = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 100);
  status.name = "Copher MCP";
  context.subscriptions.push(status);

  let instance: McpStdioClient;
  try {
    instance = new McpStdioClient(binaryPath, binaryArgs);
  } catch (err) {
    status.text = "$(error) Copher";
    status.tooltip = toError(err).message;
    status.show();
    void vscode.window.showErrorMessage(`Copher MCP: failed to start server: ${toError(err).message}`);
    return;
  }
  client = instance;

  instance.onExit((message) => {
    status.text = "$(error) Copher";
    status.tooltip = message;
    status.show();
  });

  status.text = "$(sync~spin) Copher";
  status.tooltip = `Starting copher MCP server (${binaryPath})`;
  status.show();

  const handshake = (async () => {
    await instance.call(
      "initialize",
      {
        protocolVersion: PROTOCOL_VERSION,
        capabilities: {},
        clientInfo: { name: "copher-mcp-vscode", version: "0.0.1" },
      },
      INITIALIZE_TIMEOUT_MS
    );
    instance.notify("notifications/initialized", {});
    const tools = await instance.listTools();
    status.text = `$(tools) Copher: ${tools.length}`;
    status.tooltip = `Copher MCP server exposes ${tools.length} tool${tools.length === 1 ? "" : "s"}`;
    status.show();
  })();
  void handshake.catch((err: unknown) => {
    status.text = "$(error) Copher";
    status.tooltip = toError(err).message;
    status.show();
    void vscode.window.showErrorMessage(`Copher MCP: ${toError(err).message}`);
  });

  context.subscriptions.push(
    vscode.commands.registerCommand("copher.listTools", async () => {
      if (!client || client.isDead()) {
        void vscode.window.showErrorMessage(`Copher MCP: ${client ? client.deathMessage() : "server is not running"}`);
        return;
      }
      try {
        const tools = await client.listTools();
        const names = tools.map((tool) => tool.name);
        void vscode.window.showInformationMessage(`Copher MCP tools: ${names.length > 0 ? names.join(", ") : "(none)"}`);
      } catch (err) {
        void vscode.window.showErrorMessage(`Copher MCP tools/list failed: ${toError(err).message}`);
      }
    }),

    vscode.commands.registerCommand("copher.callTool", async (args?: CallToolArgs) => {
      if (!client || client.isDead()) {
        void vscode.window.showErrorMessage(`Copher MCP: ${client ? client.deathMessage() : "server is not running"}`);
        return;
      }
      const active = client;

      let tool = args?.tool;
      if (!tool) {
        let names: string[] = [];
        try {
          names = (await active.listTools()).map((entry) => entry.name);
        } catch (err) {
          void vscode.window.showErrorMessage(`Copher MCP tools/list failed: ${toError(err).message}`);
          return;
        }
        tool = await vscode.window.showQuickPick(names, { placeHolder: "Select a Copher MCP tool" });
        if (!tool) {
          return;
        }
      }

      let input = args?.input;
      if (input === undefined) {
        const raw = await vscode.window.showInputBox({
          prompt: `JSON arguments for "${tool}"`,
          value: "{}",
        });
        if (raw === undefined) {
          return;
        }
        if (raw.trim() === "") {
          input = {};
        } else {
          try {
            input = JSON.parse(raw) as Record<string, unknown>;
          } catch {
            void vscode.window.showErrorMessage("Copher MCP: arguments are not valid JSON");
            return;
          }
        }
      }

      try {
        const text = await active.callTool(tool, input);
        void vscode.window.showInformationMessage(`Copher MCP result: ${text.trim() !== "" ? text : "(no text output)"}`);
      } catch (err) {
        void vscode.window.showErrorMessage(`Copher MCP tools/call failed: ${toError(err).message}`);
      }
    })
  );
}

export function deactivate(): void {
  if (client) {
    client.dispose();
    client = undefined;
  }
}
