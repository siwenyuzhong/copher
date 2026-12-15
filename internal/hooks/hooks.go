// Package hooks runs user-configured shell hooks on agent lifecycle events.
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"

	"copher/internal/config"
	"copher/internal/core"
)

// Event names the config can bind to. Names follow Claude Code's hook surface
// so skills and hook scripts can be reused across both runtimes.
const (
	PreToolUse         = "PreToolUse"
	PostToolUse        = "PostToolUse"
	PostToolUseFailure = "PostToolUseFailure"
	PostToolBatch      = "PostToolBatch"
	PermissionRequest  = "PermissionRequest"
	SessionStart       = "SessionStart"
	SessionEnd         = "SessionEnd"
	UserPromptSubmit   = "UserPromptSubmit"
	PreCompact         = "PreCompact"
	PostCompact        = "PostCompact"
	SubagentStart      = "SubagentStart"
	SubagentStop       = "SubagentStop"
	Stop               = "Stop"
	StopFailure        = "StopFailure"
	Notification       = "Notification"
)

// Events lists every lifecycle event a hook can bind to.
var Events = []string{
	PreToolUse, PostToolUse, PostToolUseFailure, PostToolBatch,
	PermissionRequest, SessionStart, SessionEnd, UserPromptSubmit,
	PreCompact, PostCompact, SubagentStart, SubagentStop, Stop,
	StopFailure, Notification,
}

// Payload is what a hook receives on stdin.
type Payload struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionID,omitempty"`
	Workdir   string `json:"workdir"`
	Tool      string `json:"tool,omitempty"`
	// Resources are the targets Authorize reported: file paths for the writing
	// tools, a command line for the shell, and so on.
	Resources []string `json:"resources,omitempty"`
	Input     string   `json:"input,omitempty"`
	Output    string   `json:"output,omitempty"`
	Error     string   `json:"error,omitempty"`
	Prompt    string   `json:"prompt,omitempty"`
}

// Verdict is the aggregate decision of every matching hook.
type Verdict struct {
	// Block is set when a hook refused the action with exit code 2.
	Block bool
	// Reason is the stderr of the hook that refused.
	Reason string
	// Notes collects stdout from the hooks that only had something to say.
	Notes []string
}

// Runner executes the configured hooks.
type Runner struct {
	cfg *config.Config
	log *slog.Logger

	// mu guards peers only: the configured hooks are read-only after loading.
	mu    sync.RWMutex
	peers []Peer
}

// Peer is a hook provider that lives outside this process, answered over the same
// Payload and Verdict shapes a command hook produces with its exit code. A
// plugin contributes one of these instead of a shell line per event.
type Peer interface {
	Name() string
	// Events lists the event names the peer wants; an empty list is ignored so a
	// peer that has not answered hooks/list costs nothing.
	Events() []string
	// Matches is consulted before Invoke, because a plugin that only watches one
	// tool should not be woken for every file read.
	Matches(event, tool string) bool
	Invoke(ctx context.Context, event string, p Payload) (Verdict, error)
}

// New builds a runner.
func New(cfg *config.Config, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	return &Runner{cfg: cfg, log: log}
}

// RegisterJSON adds a peer. Re-registering a name replaces it.
func (r *Runner) RegisterJSON(p Peer) {
	if r == nil || p == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, existing := range r.peers {
		if existing.Name() == p.Name() {
			r.peers[i] = p
			return
		}
	}
	r.peers = append(r.peers, p)
}

// UnregisterJSON removes the peer with that name.
func (r *Runner) UnregisterJSON(name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.peers[:0]
	for _, p := range r.peers {
		if p.Name() != name {
			out = append(out, p)
		}
	}
	r.peers = out
}

// Enabled reports whether any hook is configured or any peer is registered.
func (r *Runner) Enabled() bool {
	if r == nil || r.cfg == nil {
		return false
	}
	if r.hasPeers() {
		return true
	}
	for _, e := range Events {
		if len(r.cfg.Hooks.For(e)) > 0 {
			return true
		}
	}
	return false
}

func (r *Runner) hasPeers() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.peers) > 0
}

// Run fires every hook bound to the event. A missing or failing binary is
// reported as a warning and never blocks the agent: only exit code 2 does that.
func (r *Runner) Run(ctx context.Context, event string, p Payload) Verdict {
	var v Verdict
	if r == nil || !r.Enabled() {
		return v
	}
	p.Event = event
	raw, err := json.Marshal(p)
	if err != nil {
		return v
	}
	for _, h := range r.cfg.Hooks.For(event) {
		if !matches(h.Matcher, p.Tool) {
			continue
		}
		out, stderr, code, err := r.exec(ctx, h, raw)
		switch {
		case err != nil:
			// The hook itself never ran; treat it as a broken configuration.
			r.log.Warn("hook failed", "event", event, "command", h.Command, "err", err)
			continue
		case code == 2:
			v.Block = true
			v.Reason = strings.TrimSpace(stderr)
			if v.Reason == "" {
				v.Reason = "blocked by hook " + h.Command
			}
			return v
		case code != 0:
			r.log.Warn("hook exited nonzero", "event", event, "command", h.Command, "code", code, "stderr", stderr)
			v.Notes = append(v.Notes, "hook "+h.Command+" exited "+fmt.Sprint(code)+": "+strings.TrimSpace(stderr))
		default:
			if s := strings.TrimSpace(out); s != "" {
				v.Notes = append(v.Notes, s)
			}
		}
	}
	// A plugin peer is consulted after the command hooks, and it blocks the same
	// way: a helper can tighten what a call may do but never grant anything.
	for _, peer := range r.peerList() {
		if !wantsEvent(peer, event) || !peer.Matches(event, p.Tool) {
			continue
		}
		res, err := peer.Invoke(ctx, event, p)
		if err != nil {
			r.log.Warn("plugin hook failed", "event", event, "plugin", peer.Name(), "err", err)
			continue
		}
		if res.Block {
			return Verdict{Block: true, Reason: res.Reason}
		}
		v.Notes = append(v.Notes, res.Notes...)
	}
	return v
}

func (r *Runner) peerList() []Peer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]Peer(nil), r.peers...)
}

// wantsEvent keeps a plugin that only watches PreToolUse out of the round trip on
// every file read. A peer that has declared no events is asked for none.
func wantsEvent(p Peer, event string) bool {
	for _, name := range p.Events() {
		if strings.EqualFold(strings.TrimSpace(name), event) {
			return true
		}
	}
	return false
}

func (r *Runner) exec(ctx context.Context, h config.Hook, stdin []byte) (stdout, stderr string, code int, err error) {
	timeout := h.Duration()
	if timeout <= 0 {
		timeout = r.cfg.Hooks.DefaultTimeout()
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, h.Command, h.Args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var so, se bytes.Buffer
	cmd.Stdout = &so
	cmd.Stderr = &se
	// An allowlist keeps the API keys and proxy credentials out of whatever the
	// user configured a hook to run.
	cmd.Dir = r.cfg.Workdir
	cmd.Env = hookEnv(r.cfg, h)
	err = cmd.Run()
	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s", timeout)
	}
	if ee := new(exec.ExitError); errors.As(err, &ee) {
		return so.String(), se.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return so.String(), se.String(), -1, err
	}
	return so.String(), se.String(), 0, nil
}

var allowEnv = core.EnvAllowList()

func hookEnv(cfg *config.Config, h config.Hook) []string {
	env := make([]string, 0, len(allowEnv)+2)
	for _, k := range allowEnv {
		if val, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+val)
		}
	}
	return append(env, "COPHER_HOOK_EVENT="+h.Event, "COPHER_WORKDIR="+cfg.Workdir)
}

// PostToolUse and PreToolUse match a hook against the tool name: an empty
// matcher applies to everything, and the value is either a literal name, a
// comma separated list, or a regular expression.
func matches(pattern, tool string) bool {
	m := strings.TrimSpace(pattern)
	if m == "" {
		return true
	}
	if tool == "" {
		// Events without a tool only fire for a hook that asked for everything.
		return false
	}
	if list := strings.Split(m, ","); len(list) > 1 {
		for _, item := range list {
			if strings.EqualFold(strings.TrimSpace(item), tool) {
				return true
			}
		}
		return false
	}
	if strings.EqualFold(m, tool) {
		return true
	}
	re, err := regexp.Compile(m)
	if err != nil {
		return false
	}
	return re.MatchString(tool)
}
