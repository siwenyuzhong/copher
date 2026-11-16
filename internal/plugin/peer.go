// Package plugin runs helper processes that contribute hooks, tools and slash
// commands to Copher over a JSON-RPC conversation on their standard streams.
//
// A plugin is the server and Copher is the client, which is the opposite
// direction from Code Mode, so the two share the framing convention — one
// JSON-RPC message per line — rather than the code.
package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"copher/internal/commands"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/hooks"
	"copher/internal/tool"
	"copher/internal/version"
)

// Peer is one live plugin process.
type Peer struct {
	// Target is what the plugin may contribute to. It is a pointer to keep the
	// wiring call short; a nil field simply means that kind is not wired here.
	*Target
	name     string
	cfg      config.Plugin
	log      *slog.Logger
	cmd      *exec.Cmd
	w        io.WriteCloser
	handshk  handshake
	provides []string

	mu      sync.Mutex
	nextID  int
	pending map[string]chan reply
	closed  bool
	// cached is what the plugin answered to hooks/list, consulted per tool call.
	cached []hookSpec
}

// handshake is what a plugin answered initialize with.
type handshake struct {
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Provides []string `json:"provides"`
	// Hooks lists the event names the plugin wants. A plugin may also leave this
	// empty and answer hooks/list instead.
	Hooks []string `json:"hooks"`
	// Tools and Commands are names only; their schemas come from tools/list.
	Tools    []string `json:"tools"`
	Commands []string `json:"commands"`
}

// Target is the set of registries a plugin can contribute to.
type Target struct {
	Registry *tool.Registry
	Runner   *hooks.Runner
	Catalog  *commands.Catalog
}

type reply struct {
	Result json.RawMessage
	Err    error
}

var allowEnv = core.EnvAllowList()

func childEnv(cfg *config.Config, p config.Plugin) []string {
	out := make([]string, 0, len(allowEnv)+len(p.Env)+4)
	for _, k := range allowEnv {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	out = append(out, "COPHER_PLUGIN="+p.Name, "COPHER_WORKDIR="+cfg.Workdir, "COPHER_VERSION="+version.Version)
	keys := make([]string, 0, len(p.Env))
	for k := range p.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+p.Env[k])
	}
	return out
}

// Start launches one configured plugin and completes the handshake. A plugin that
// does not answer initialize is a configuration error, reported as one rather
// than retried in the background.
func Start(ctx context.Context, cfg *config.Config, p config.Plugin, log *slog.Logger, target Target) (*Peer, error) {
	if log == nil {
		log = slog.Default()
	}
	if p.Command == "" {
		return nil, fmt.Errorf("plugin %q: no command", p.Name)
	}
	// A helper that contributes tools has no business reading the API keys out of
	// the process that hired it, so it gets an allowlist of the environment.
	cmd := exec.Command(p.Command, p.Args...)
	cmd.Dir = cfg.Workdir
	cmd.Env = childEnv(cfg, p)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("plugin %q: %w", p.Name, err)
	}
	peer := &Peer{
		Target:  &target,
		name:    p.Name,
		cfg:     p,
		log:     log,
		cmd:     cmd,
		w:       stdin,
		pending: map[string]chan reply{},
	}
	go peer.read(stdout)
	go peer.drain(stderr)

	raw, err := peer.Request(ctx, "initialize", map[string]any{
		"client":  "copher/" + version.Version,
		"workdir": cfg.Workdir,
		"root":    cfg.Root,
	})
	if err != nil {
		_ = peer.Close()
		return nil, fmt.Errorf("plugin %q failed to initialize: %w", p.Name, err)
	}
	if err := json.Unmarshal(raw, &peer.handshk); err != nil {
		_ = peer.Close()
		return nil, fmt.Errorf("plugin %q sent an unreadable initialize result: %w", p.Name, err)
	}
	peer.provides = peer.handshk.Provides
	peer.register(ctx)
	return peer, nil
}

// register publishes everything the plugin offers. It runs again on refresh, so
// the three kinds are published from one place and cannot half-update.
func (p *Peer) register(ctx context.Context) {
	if p.Offers("hook") && p.Runner != nil {
		p.hooksFrom(ctx)
		p.Runner.RegisterJSON(p)
	}
	if p.Offers("tool") && p.Registry != nil {
		p.Registry.ReplacePrefix(p.name+"_", p.availableTools(ctx))
	}
	if p.Offers("command") && p.Catalog != nil {
		p.Catalog.AddPluginCommands(p.name, p.availableCommands(ctx))
		p.Catalog.SetPluginRunner(p.name, p.runCommand)
	}
}

// Refresh republishes what the plugin contributes. A plugin that changes its own
// tool list at runtime is rare; a plugin that failed to start its helpers is not.
func (p *Peer) Refresh(ctx context.Context) { p.register(ctx) }

// Offers reports whether the plugin contributes one kind of thing: the
// intersection of what it said it does and what the config allowed it to name.
func (p *Peer) Offers(kind string) bool {
	if !p.cfg.Offers(kind) {
		return false
	}
	if len(p.provides) == 0 {
		// A plugin that never listed anything still gets what the config allows.
		return true
	}
	for _, item := range p.provides {
		if strings.EqualFold(strings.TrimSpace(item), kind) {
			return true
		}
	}
	return false
}

// Name is the configured plugin name.
func (p *Peer) Name() string { return p.name }

// Provides is what the plugin said it contributes during initialize.
func (p *Peer) Provides() []string { return p.provides }

func (p *Peer) read(stdout io.Reader) {
	peer := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := peer.ReadBytes('\n')
		if len(line) > 0 {
			p.dispatch(line)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				p.log.Debug("plugin stdout read failed", "plugin", p.name, "err", err)
			}
			p.failAll(fmt.Errorf("plugin %q exited", p.name))
			return
		}
	}
}

// drain keeps a chatty plugin from deadlocking on a full stderr pipe. Whatever it
// says is logged rather than shown: a plugin's own noise is not the model's
// problem, and a tool result is the channel for anything it wants reported.
func (p *Peer) drain(stderr io.Reader) {
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 0, 16*1024), 1<<20)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			p.log.Debug("plugin stderr", "plugin", p.name, "line", line)
		}
	}
}

func (p *Peer) dispatch(line []byte) {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" || trimmed[0] != '{' {
		return
	}
	// A plugin that handles requests concurrently answers out of order, so a reply
	// is matched by its id rather than by arrival.
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &msg); err != nil {
		p.log.Debug("plugin sent a line we cannot parse", "plugin", p.name, "line", trimmed)
		return
	}
	if len(msg.ID) == 0 {
		return
	}
	key := string(msg.ID)
	p.mu.Lock()
	waiter, ok := p.pending[key]
	if ok {
		delete(p.pending, key)
	}
	p.mu.Unlock()
	if !ok {
		p.log.Debug("plugin answered a request nobody asked", "plugin", p.name, "id", key)
		return
	}
	switch {
	case msg.Error != nil:
		waiter <- reply{Err: errors.New(msg.Error.Message)}
	default:
		waiter <- reply{Result: msg.Result}
	}
}

func (p *Peer) failAll(cause error) {
	p.mu.Lock()
	pending := p.pending
	p.pending = map[string]chan reply{}
	p.mu.Unlock()
	for _, waiter := range pending {
		waiter <- reply{Err: cause}
	}
}

func (p *Peer) write(b []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return fmt.Errorf("plugin %q is not running", p.name)
	}
	if _, err := p.w.Write(b); err != nil {
		return fmt.Errorf("plugin %q write failed: %w", p.name, err)
	}
	return nil
}

// Request sends one call and waits for its answer. The per-plugin deadline is
// applied here rather than by the caller, because a stuck helper would otherwise
// hold a tool call, a hook or a slash command open for as long as the turn likes.
func (p *Peer) Request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	timeout := p.cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("plugin %q is not running", p.name)
	}
	p.nextID++
	key, _ := json.Marshal(p.nextID)
	waiter := make(chan reply, 1)
	p.pending[string(key)] = waiter
	p.mu.Unlock()

	drop := func() {
		p.mu.Lock()
		delete(p.pending, string(key))
		p.mu.Unlock()
	}

	frame, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": json.RawMessage(key), "method": method, "params": params,
	})
	if err != nil {
		drop()
		return nil, err
	}
	if err := p.write(append(frame, '\n')); err != nil {
		drop()
		return nil, err
	}
	select {
	case got := <-waiter:
		return got.Result, got.Err
	case <-rctx.Done():
		drop()
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("plugin %q did not answer %s within %s", p.name, method, timeout)
		}
		return nil, rctx.Err()
	}
}

// Close asks the plugin to shut down and reaps it. One that ignores the request
// is killed: a stuck helper must not keep the parent alive.
func (p *Peer) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()

	p.failAll(fmt.Errorf("plugin %q is shutting down", p.name))
	if p.Target != nil {
		if p.Runner != nil {
			p.Runner.UnregisterJSON(p.name)
		}
		if p.Registry != nil {
			p.Registry.ReplacePrefix(p.name+"_", nil)
		}
		if p.Catalog != nil {
			p.Catalog.RemovePluginCommands(p.name)
		}
	}
	if p.w != nil {
		// The goodbye frame goes out under the write lock rather than through
		// write() itself: closed is already set, and a request still in flight must
		// not have its line interleaved with this one.
		p.mu.Lock()
		_, _ = io.WriteString(p.w, "{\"jsonrpc\":\"2.0\",\"method\":\"shutdown\"}\n")
		p.mu.Unlock()
		_ = p.w.Close()
	}
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			p.log.Debug("plugin exited badly", "plugin", p.name, "err", err)
		}
		return nil
	case <-time.After(3 * time.Second):
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		<-done
		return errors.New("plugin " + p.name + " had to be killed")
	}
}
