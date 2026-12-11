package agentruntime

import (
	"os"
	"os/exec"
	"strings"
)

// The three external agents that speak ACP rather than a protocol of their own.
//
// Claude Code and Antigravity both ship an ACP server: Claude Code through the
// @agentclientprotocol/claude-agent-acp adapter, Antigravity through the `agy
// acp` subcommand of its own CLI. Neither needs a client of its own, so both
// are the same ACP runtime with a different program to run.
//
// Codex is the exception and has its own client (codex.go): its app-server
// speaks a different vocabulary, even though it frames its messages the same
// way.

// ClaudeSpec describes how to start Claude Code's ACP server.
type ClaudeSpec struct {
	// Command is the program to run, e.g. "npx".
	Command string
	// Args are passed verbatim, e.g. ["--yes", "@agentclientprotocol/claude-agent-acp"].
	Args []string
	// Env is the environment, nil to inherit.
	Env []string
}

// NewClaude builds an ACP runtime for Claude Code. It does not start it.
func NewClaude(spec ClaudeSpec) *Runtime {
	return New(Spec{Command: spec.Command, Args: spec.Args, Env: spec.Env})
}

// AntigravitySpec describes how to start Antigravity's ACP server.
type AntigravitySpec struct {
	// Command is the program to run, e.g. "agy".
	Command string
	// Args are passed verbatim, e.g. ["acp"].
	Args []string
	// Env is the environment, nil to inherit.
	Env []string
}

// NewAntigravity builds an ACP runtime for Antigravity. It does not start it.
func NewAntigravity(spec AntigravitySpec) *Runtime {
	return New(Spec{Command: spec.Command, Args: spec.Args, Env: spec.Env})
}

// AvailableProgram reports whether a program can be found the way the user's
// shell would find it.
//
// It is the check a caller makes before routing a session to a runtime, and it
// is deliberately the same rule for every runtime: a program installed for
// this user alone lives in a directory only their shell knows about, and a
// desktop app is started by the window server rather than by a terminal, so
// its PATH is the bare system one.
func AvailableProgram(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	if strings.ContainsRune(command, os.PathSeparator) {
		if fi, err := os.Stat(command); err != nil || fi.IsDir() {
			return false
		}
		return true
	}
	if _, err := exec.LookPath(command); err == nil {
		return true
	}
	return false
}

// CommandAvailable reports whether an ACP runtime's program is installed.
//
// The arguments are not checked: a program can be present and still refuse to
// speak the protocol it was asked for, and that failure belongs to the turn
// that tried to use it, not to the routing decision made before it.
func (r *Runtime) CommandAvailable() bool {
	if r == nil {
		return false
	}
	return AvailableProgram(r.spec.Command)
}

// CodexCommandAvailable reports whether the Codex app-server program is
// installed.
func (r *CodexRuntime) CodexCommandAvailable() bool {
	if r == nil {
		return false
	}
	return AvailableProgram(r.spec.Command)
}
