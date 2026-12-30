package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"copher/internal/agentruntime"
	"copher/internal/config"
	"copher/internal/session"
)

// runtimeRegistry is the built-in table of external agent programs. A runtime
// only enters it as a name, a command and the arguments that put the program
// into its agent-protocol mode; whether the program is installed is decided per
// turn by the runtime's own Available, not here.
//
// The list is short on purpose. A runtime is worth a row only if the program
// speaks a protocol this server can drive: ACP for OpenCode, Claude Code and
// Antigravity, and the Codex app-server for Codex. Anything else would need its
// own client and its own idea of what a turn is.
// runtimeDef is one row of the registry: the name an agent config uses, the
// protocol the program speaks, the program itself and the arguments that put
// it into that protocol's agent mode.
type runtimeDef struct {
	name    string
	kind    string
	command string
	args    []string
	hint    string
}

var runtimeRegistry = []runtimeDef{
	{
		name:    "opencode",
		kind:    "acp",
		command: "opencode",
		args:    []string{"acp"},
		hint:    "install with `curl -fsSL https://opencode.ai/install | bash`",
	},
	{
		// Codex speaks its own protocol: the `app-server` subcommand is a
		// JSON-RPC program with a different vocabulary from ACP, so it gets
		// its own client rather than an ACP adapter.
		name:    "codex",
		kind:    "codex",
		command: "codex",
		args:    nil,
		hint:    "install with `npm i -g @openai/codex`",
	},
	{
		// Claude Code ships an ACP server; the adapter is run through npx so
		// the user does not have to install anything but Node.
		name:    "claude-code",
		kind:    "acp",
		command: "npx",
		args:    []string{"--yes", "@agentclientprotocol/claude-agent-acp"},
		hint:    "install with `npm i -g @agentclientprotocol/claude-agent-acp`",
	},
	{
		// Antigravity's own CLI speaks ACP through its `acp` subcommand.
		name:    "antigravity",
		kind:    "acp",
		command: "agy",
		args:    []string{"acp"},
		hint:    "install the Antigravity CLI, then run `agy acp`",
	},
	{
		// Qoder's CLI speaks the Claude Code stream-json protocol, but as a
		// one-shot print-mode program rather than a long-lived server, so it gets
		// its own client (qoder.go).
		name:    "qoder",
		kind:    "qoder",
		command: "qodercli",
		args:    nil,
		hint:    "install the Qoder CLI so `qodercli` is on your PATH",
	},
}

// registerRuntimes wires every known external runtime into the session manager.
//
// The command is resolved through the login shell's PATH when the plain lookup
// fails. A desktop app is started by the window server, not by a terminal, so
// its PATH is the bare system one; an agent installed by a user's package
// manager lives in a directory only their shell knows about. Without this, an
// agent that works perfectly from a terminal would be reported as missing by
// the app that most needs it.
func (a *App) registerRuntimes(mgr *session.Manager) {
	if a.Runtimes == nil {
		a.Runtimes = map[string]agentruntime.Runner{}
	}
	// Resolving a runtime can spawn a login shell (~1.5s on macOS). Do all of them
	// concurrently: a desktop cold start must not pay 5 x that serially.
	commands := make([]string, len(runtimeRegistry))
	var wg sync.WaitGroup
	for i, def := range runtimeRegistry {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			commands[i] = resolveRuntimeCommand(name)
		}(i, def.command)
	}
	wg.Wait()

	for i, def := range runtimeRegistry {
		command := commands[i]
		if command == "" {
			command = def.command
		}
		rt := a.newRuntime(def, command)
		a.Runtimes[def.name] = rt
		log := a.Log
		rt.SetEventSink(func(sessionID, kind string, data any) {
			if sessionID == "" {
				// The handshake reports what the program is; it happens once, so
				// it is worth a line in the log rather than a per-turn event.
				log.Info("agent runtime ready", "runtime", def.name, "detail", data)
				return
			}
			// A failure the agent reported is the one thing here a person can
			// act on (an expired key, a model their account cannot reach), so it
			// is logged at a level that survives a default log config.
			if kind == "prompt_error" {
				log.Warn("agent runtime turn failed", "runtime", def.name, "session", sessionID, "detail", data)
				return
			}
			log.Debug("agent runtime event", "runtime", def.name, "session", sessionID, "kind", kind)
		})
		mgr.SetRuntime(def.name, rt, func() bool {
			if rt.Available() {
				return true
			}
			log.Debug("agent runtime not installed; falling back to the built-in engine",
				"runtime", def.name, "command", command, "hint", def.hint)
			return false
		})
	}
}

// newRuntime builds the runtime a registry row describes.
//
// The kind is part of the row rather than a guess: two protocols are in play,
// and a program that speaks one of them will not answer the other.
func (a *App) newRuntime(def runtimeDef, command string) agentruntime.Runner {
	switch def.kind {
	case "codex":
		return agentruntime.NewCodex(agentruntime.CodexSpec{
			Command:    command,
			MCPServers: runtimeMCPServers(a.Cfg),
			Undo:       a.Undo,
			Mask:       a.Engine.MaskText,
		})
	case "qoder":
		return agentruntime.NewQoder(agentruntime.QoderSpec{
			Command:    command,
			Args:       def.args,
			MCPServers: runtimeMCPServers(a.Cfg),
			Undo:       a.Undo,
			Mask:       a.Engine.MaskText,
		})
	default:
		return agentruntime.New(agentruntime.Spec{
			Command:    command,
			Args:       def.args,
			MCPServers: runtimeMCPServers(a.Cfg),
			Undo:       a.Undo,
			Mask:       a.Engine.MaskText,
		})
	}
}

// runtimeMCPServers converts the configured MCP entries into the list every
// external runtime receives in its own form: ACP takes mcpServers on session/new,
// Codex takes the same table as a thread/start config override, and Qoder takes
// it as --mcp-config. The built-in engine connects them itself.
func runtimeMCPServers(cfg *config.Config) []agentruntime.MCPServer {
	if cfg == nil || len(cfg.MCP.Servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(cfg.MCP.Servers))
	for name := range cfg.MCP.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]agentruntime.MCPServer, 0, len(names))
	for _, name := range names {
		sc := cfg.MCP.Servers[name]
		srv := agentruntime.MCPServer{
			Name:    name,
			Command: sc.Command,
			Args:    sc.Args,
			Env:     sc.Env,
			URL:     sc.URL,
			Headers: sc.Headers,
			Type:    sc.Type,
		}
		if srv.Type == "" {
			if srv.Command != "" {
				srv.Type = "local"
			} else if srv.URL != "" {
				srv.Type = "remote"
			}
		}
		out = append(out, srv)
	}
	return out
}

// loginPathOnce is shared by the concurrent runtime lookups below: starting a
// login shell costs ~1.5s on macOS, so all of them share one invocation.
var loginPathOnce sync.Once
var loginPathDirs []string

func loginShellPathDirs() []string {
	loginPathOnce.Do(func() {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "/bin/zsh"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, shell, "-lic", "printf '%s' \"$PATH\"").Output()
		if err != nil {
			return
		}
		for _, dir := range filepath.SplitList(strings.TrimSpace(string(out))) {
			if dir != "" {
				loginPathDirs = append(loginPathDirs, dir)
			}
		}
	})
	return loginPathDirs
}

// resolveRuntimeCommand finds an executable the way the user's shell would.
//
// exec.LookPath is tried first because it is cheap and correct for a server
// started from a terminal. Only when it fails does the login shell's PATH get
// consulted, since that costs a process spawn and must not happen on a hot path
// — it happens once, at startup.
func resolveRuntimeCommand(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	// A common install location that a login shell's PATH may not include when
	// the tool is installed for this user only.
	if home, err := os.UserHomeDir(); err == nil {
		candidate := filepath.Join(home, ".opencode", "bin", name)
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	for _, dir := range loginShellPathDirs() {
		candidate := filepath.Join(dir, name)
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// closeRuntimes ends every agent process this server started.
func (a *App) closeRuntimes() {
	for name, rt := range a.Runtimes {
		if rt == nil {
			continue
		}
		rt.CloseAll()
		if a.Log != nil {
			a.Log.Debug("agent runtime stopped", "runtime", name)
		}
	}
}
