# Copher MCP — VS Code extension scaffold

A small Visual Studio Code extension that launches the local `copher` binary as a
[Model Context Protocol](https://modelcontextprotocol.io) (MCP) server over stdio
and talks to it with a hand-written, dependency-free JSON-RPC 2.0 client.

Running `copher mcp` starts a JSON-RPC 2.0 MCP server on stdin/stdout. It
negotiates the protocol version from the client's `initialize` request — this
extension asks for `2025-03-26` and is answered with it — and exposes
`tools/list`, `tools/call`, `resources/*`, and `prompts/*`. This extension starts
that process and drives it.

> **Scaffold only.** This extension is explicitly *never published* and
> *never integration-tested*. It exists to show the wiring between VS Code and a
> local MCP stdio server, not to ship.
>
> It has not even been type-checked here: `@types/vscode` and `@types/node` are
> not in this environment and there is no network install. The source parses
> cleanly and every `tsc` complaint is a missing type package, which is as far as
> the verification goes.

## Why it talks to the server directly

VS Code 1.90 has no public API for registering arbitrary MCP servers of your own,
so the extension cannot hand the server to the built-in MCP host. Instead it
embeds a tiny MCP-over-stdio client: one JSON-RPC object per line on stdin, and
responses read back line-by-line on stdout, matched to requests by `id`.

## Settings

- `copher.path` — path to the `copher` binary (default: `copher`).
- `copher.args` — arguments passed to the binary (default: `["mcp"]`).

## What it does

On activation (`onStartupFinished`) it starts the server, performs the MCP
`initialize` → `notifications/initialized` handshake, then calls `tools/list` and
shows the tool count in a status-bar item. Two commands are registered:

- `copher.listTools` — runs `tools/list` and shows the tool names.
- `copher.callTool` — runs `tools/call` for a chosen tool and shows the text result.

If the child process exits, the client marks itself dead and surfaces the tail of
the server's stderr in the error message. `deactivate()` kills the child.

## Build and run locally

There is no published package and no network install here; you compile from
source on your own machine:

```sh
cd editors/vscode
npm install
npm run compile
```

Then either install the produced folder as a VSIX:

```sh
code --install-extension .   # or package with the vsce tooling of your choice
```

or open this folder in VS Code and press `F5` to launch an Extension Development
Host window that runs `activate()` directly.
