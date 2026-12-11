package agentruntime

import "copher/internal/core"

// Runner is what the session manager needs from an external agent program: a
// way to run a turn, a way to ask whether the program is installed, and a way
// to stop it.
//
// ACP agents and the Codex app-server are different protocols, so they are
// different types; this interface is what lets the registry hold both and the
// session manager route to either without knowing which is which.
type Runner interface {
	core.Runner
	// Available reports whether the program can be found. A session routed to
	// an unavailable runtime falls back to the built-in engine.
	Available() bool
	// SetEventSink installs an observer for protocol events.
	SetEventSink(fn func(sessionID, kind string, data any))
	// CloseAll ends the agent process.
	CloseAll()
}

// The runtime kinds satisfy the interface as they are.
var (
	_ Runner = (*Runtime)(nil)
	_ Runner = (*CodexRuntime)(nil)
	_ Runner = (*QoderRuntime)(nil)
)
