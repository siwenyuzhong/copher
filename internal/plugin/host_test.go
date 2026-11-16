package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/commands"
	"copher/internal/config"
	"copher/internal/hooks"
	"copher/internal/testenv"
	"copher/internal/tool"
)

func requireNode(t *testing.T) string {
	t.Helper()
	return testenv.Binary(t, "node", "the plugin host, its hooks and its tools")
}

// pluginScript is a helper that contributes one tool of each safety level, one
// blocking hook and one slash command, over the line-delimited JSON-RPC the
// host speaks.
const pluginScript = `
const readline = require("node:readline");
const rl = readline.createInterface({ input: process.stdin });
function send(msg) { process.stdout.write(JSON.stringify(msg) + "\n"); }
rl.on("line", (line) => {
  let msg;
  try { msg = JSON.parse(line); } catch { return; }
  if (msg.method === "initialize") {
    send({ jsonrpc: "2.0", id: msg.id, result: {
      name: "demo", version: "1", provides: ["hook", "tool", "command"],
      hooks: ["PreToolUse"], tools: ["loud", "quiet", "dangerous"], commands: ["greet"],
    }});
  } else if (msg.method === "hooks/list") {
    send({ jsonrpc: "2.0", id: msg.id, result: { hooks: [{ event: "PreToolUse", matcher: "write" }] } });
  } else if (msg.method === "hooks/invoke") {
    const p = msg.params.payload;
    if (p.tool === "write" && String(p.input).includes("secret")) {
      send({ jsonrpc: "2.0", id: msg.id, result: { block: true, reason: "that file holds a secret" } });
    } else {
      send({ jsonrpc: "2.0", id: msg.id, result: { message: "saw " + p.tool } });
    }
  } else if (msg.method === "tools/list") {
    send({ jsonrpc: "2.0", id: msg.id, result: { tools: [
      { name: "loud", description: "shouts", safety: "execute", inputSchema: { type: "object" } },
      { name: "quiet", description: "reads", safety: "read", inputSchema: { type: "object" } },
      { name: "noargs" },
    ]}});
  } else if (msg.method === "tools/call") {
    const args = msg.params.arguments || {};
    if (msg.params.name === "noargs") { send({ jsonrpc: "2.0", id: msg.id, error: { code: -1, message: "unconfigured" } }); return; }
    if (args.fail) { send({ jsonrpc: "2.0", id: msg.id, result: { text: "the tool refused", isError: true } }); return; }
    send({ jsonrpc: "2.0", id: msg.id, result: { text: msg.params.name + ":" + String(args.word) + ":" + msg.params.workdir } });
  } else if (msg.method === "commands/list") {
    send({ jsonrpc: "2.0", id: msg.id, result: { commands: [
      { name: "greet", description: "say hello", argumentHint: "<name>" },
    ]}});
  } else if (msg.method === "commands/run") {
    send({ jsonrpc: "2.0", id: msg.id, result: { handled: true, text: "hello " + msg.params.arguments } });
  } else if (msg.method === "shutdown") {
    process.exit(0);
  } else {
    send({ jsonrpc: "2.0", id: msg.id, error: { code: -32601, message: "method not found: " + msg.method } });
  }
});
`

func fixture(t *testing.T) (*config.Config, *tool.Registry, *hooks.Runner, *commands.Catalog) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Workdir = dir
	cfg.Root = dir
	tools := tool.NewRegistry()
	cat, err := commands.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, tools, hooks.New(cfg, nil), cat
}

func start(t *testing.T, cfg *config.Config, target Target) *Peer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.cjs")
	if err := os.WriteFile(path, []byte(pluginScript), 0o600); err != nil {
		t.Fatal(err)
	}
	p := config.Plugin{Name: "demo", Command: requireNode(t), Args: []string{path}, Timeout: 5 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	peer, err := Start(ctx, cfg, p, nil, target)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

func TestPluginToolsLandInTheRegistry(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	start(t, cfg, Target{Registry: tools, Runner: runner, Catalog: cat})

	quiet, ok := tools.Get("demo_quiet")
	if !ok {
		t.Fatalf("registry has %v, want demo_quiet", tools.Names())
	}
	if quiet.Mutating() {
		t.Error("a tool the plugin declared read-only must not be treated as mutating")
	}
	loud, ok := tools.Get("demo_loud")
	if !ok {
		t.Fatal("demo_loud missing")
	}
	// The plugin said this one runs programs, so the MCP front door has to keep it
	// off the socket even though it is not a file writer.
	if !tool.CanExecute(loud) || !loud.Mutating() {
		t.Errorf("loud safety declaration did not reach the registry: mutating=%v executes=%v",
			loud.Mutating(), tool.CanExecute(loud))
	}
	// A tool with no schema and no safety claim gets the most restricted reading.
	if bare, ok := tools.Get("demo_noargs"); !ok {
		t.Error("demo_noargs missing")
	} else if !tool.CanExecute(bare) || string(bare.Schema()) == "" {
		t.Errorf("an unspecified tool should default to execute, got schema %s", bare.Schema())
	}
}

func TestPluginToolCallReachesTheProcess(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	start(t, cfg, Target{Registry: tools, Runner: runner, Catalog: cat})

	target, ok := tools.Get("demo_loud")
	if !ok {
		t.Fatal("demo_loud missing")
	}
	env := &tool.Env{SessionID: "ses_1", Workdir: "/work", Config: cfg}
	res, err := target.Execute(context.Background(), env, []byte(`{"word":"hi"}`))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if res.Output != "loud:hi:/work" {
		t.Errorf("output = %q", res.Output)
	}
	action, resources, err := target.Authorize([]byte(`{"word":"hi"}`))
	if err != nil || action != "plugin" || resources[0] != "demo/loud" {
		t.Errorf("authorize = %q %v %v", action, resources, err)
	}

	failing, _ := tools.Get("demo_quiet")
	if _, err := failing.Execute(context.Background(), env, []byte(`{"fail":true}`)); err == nil {
		t.Error("a plugin result marked isError must come back as an error")
	}
	if _, err := target.Execute(context.Background(), env, []byte(`{`)); err == nil {
		t.Error("malformed arguments should be refused before the plugin is asked")
	}
}

func TestPluginHookBlocksAToolCall(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	start(t, cfg, Target{Registry: tools, Runner: runner, Catalog: cat})

	blocked := runner.Run(context.Background(), hooks.PreToolUse, hooks.Payload{
		Tool: "write", Input: "put the secret in here",
	})
	if !blocked.Block {
		t.Fatalf("the plugin was asked but did not block: %+v", blocked)
	}
	if !strings.Contains(blocked.Reason, "secret") {
		t.Errorf("reason = %q", blocked.Reason)
	}

	notMatched := runner.Run(context.Background(), hooks.PreToolUse, hooks.Payload{Tool: "read"})
	if notMatched.Block || len(notMatched.Notes) > 0 {
		t.Errorf("the matcher said write only, yet read was reported to the plugin: %+v", notMatched)
	}

	otherEvent := runner.Run(context.Background(), hooks.SessionStart, hooks.Payload{})
	if otherEvent.Block || len(otherEvent.Notes) > 0 {
		t.Errorf("a plugin that wants PreToolUse should not be woken for SessionStart: %+v", otherEvent)
	}
}

func TestPluginCommandExpandsThroughTheProcess(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	start(t, cfg, Target{Registry: tools, Runner: runner, Catalog: cat})

	cmd, ok := cat.Get("greet")
	if !ok {
		t.Fatalf("catalog has %+v, want greet", cat.List())
	}
	if cmd.Plugin != "demo" {
		t.Errorf("command did not record its plugin: %+v", cmd)
	}
	text, _, ok, err := cat.Text(context.Background(), "greet", "world")
	if err != nil || !ok || text != "hello world" {
		t.Errorf("text = %q ok=%v err=%v", text, ok, err)
	}
}

// A plugin that stops must not leave its tools or commands behind: a stale entry
// in the registry is a tool that answers nothing.
func TestClosingAPluginTakesItsToolsWithIt(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	peer := start(t, cfg, Target{Registry: tools, Runner: runner, Catalog: cat})
	if _, ok := tools.Get("demo_loud"); !ok {
		t.Fatal("the tool was never registered")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := tools.Get("demo_loud"); ok {
		t.Error("demo_loud outlived its plugin")
	}
	if _, ok := cat.Get("greet"); ok {
		t.Error("the plugin command outlived its plugin")
	}
	if runner.Enabled() {
		t.Error("the plugin hook outlived its plugin")
	}
	if _, err := peer.Request(context.Background(), "tools/list", nil); err == nil {
		t.Error("a request to a closed plugin should fail fast, not hang")
	}
}

func TestConfigCanLimitWhatAPluginMayContribute(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	path := filepath.Join(t.TempDir(), "plugin.cjs")
	if err := os.WriteFile(path, []byte(pluginScript), 0o600); err != nil {
		t.Fatal(err)
	}
	p := config.Plugin{
		Name: "demo", Command: requireNode(t), Args: []string{path},
		Provides: []string{"tool"}, Timeout: 5 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	peer, err := Start(ctx, cfg, p, nil, Target{Registry: tools, Runner: runner, Catalog: cat})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()

	if _, ok := tools.Get("demo_quiet"); !ok {
		t.Error("the plugin was allowed to contribute tools, and did not")
	}
	if _, ok := cat.Get("greet"); ok {
		t.Error("provides:[tool] must not publish the plugin's commands")
	}
	if runner.Enabled() {
		t.Error("provides:[tool] must not register the plugin's hooks")
	}
}

func TestAPluginThatDoesNotAnswerInitializeIsAnError(t *testing.T) {
	cfg, _, _, _ := fixture(t)
	path := filepath.Join(t.TempDir(), "silent.cjs")
	// It opens the stream and says nothing: readline keeps the process alive until
	// stdin closes, which is what makes Close on the failed start return promptly.
	if err := os.WriteFile(path, []byte("require(\"node:readline\").createInterface({ input: process.stdin });\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := config.Plugin{Name: "silent", Command: requireNode(t), Args: []string{path}, Timeout: 400 * time.Millisecond}
	ctx := context.Background()
	_, err := Start(ctx, cfg, p, nil, Target{})
	if err == nil {
		t.Fatal("a plugin that never answered initialize must not look like it started")
	}
	if !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("error = %v", err)
	}
}

func TestAStuckPluginDoesNotHoldACallOpen(t *testing.T) {
	cfg, tools, runner, cat := fixture(t)
	path := filepath.Join(t.TempDir(), "stuck.cjs")
	// It answers initialize and then goes silent on tools/list, which is exactly
	// how a helper waiting on a lock shows up.
	src := `
const readline = require("node:readline");
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const msg = JSON.parse(line);
  if (msg.method === "initialize") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { name: "stuck", provides: ["tool"] } }) + "\n");
  }
});
`
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	p := config.Plugin{Name: "stuck", Command: requireNode(t), Args: []string{path}, Timeout: 300 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	peer, err := Start(ctx, cfg, p, nil, Target{Registry: tools, Runner: runner, Catalog: cat})
	if err != nil {
		t.Fatalf("initialize worked; the plugin should still start: %v", err)
	}
	defer func() { _ = peer.Close() }()
	if len(tools.Names()) != 0 {
		t.Errorf("a plugin that could not list tools should contribute none, got %v", tools.Names())
	}
}
