package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"copher/internal/agentruntime"
	"copher/internal/session"
)

// runtimeRegistry is the built-in table of external agent programs. A runtime
// only enters it as a name, a command and the arguments that put the program
// into its agent-protocol mode; whether the program is installed is decided per
// turn by agentruntime.Runtime.Available, not here.
//
// The list is short on purpose. A runtime is worth a row only if the program
// speaks ACP, because that is the protocol this client implements: anything
// else would need its own adapter and its own idea of what a turn is.
var runtimeRegistry = []struct {
	name    string
	command string
	args    []string
	hint    string
}{
	{
		name:    "opencode",
		command: "opencode",
		args:    []string{"acp"},
		hint:    "install with `curl -fsSL https://opencode.ai/install | bash`",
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
		a.Runtimes = map[string]*agentruntime.Runtime{}
	}
	for _, def := range runtimeRegistry {
		command := resolveRuntimeCommand(def.command)
		if command == "" {
			command = def.command
		}
		rt := agentruntime.New(agentruntime.Spec{Command: command, Args: def.args})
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

// resolveRuntimeCommand finds an executable the way the user's shell would.
//
// exec.LookPath is tried first because it is cheap and correct for a server
// started from a terminal. Only when it fails does the login shell get asked,
// since that costs a process spawn and must not happen on a hot path — it
// happens once, at startup.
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
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*1e9)
	defer cancel()
	out, err := exec.CommandContext(ctx, shell, "-lic", "command -v "+name).Output()
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(string(out))
	// A login shell can print a greeting before the answer; the path is the
	// last line that looks like one.
	for _, line := range strings.Split(p, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/") {
			return line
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
