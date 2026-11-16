package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"copher/internal/commands"
	"copher/internal/hooks"
	"copher/internal/tool"
)

// ------------------------------------------------------------- tools

// safety is how a plugin declares what its tool can do, and the wording matters
// because the default has to be the most restricted reading: a plugin that says
// nothing about a tool is treated as able to run programs.
const (
	safetyRead    = "read"
	safetyWrite   = "write"
	safetyExecute = "execute"
)

type toolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"inputSchema"`
	Safety      string          `json:"safety"`
}

func (s toolSpec) level() string {
	switch strings.ToLower(strings.TrimSpace(s.Safety)) {
	case safetyRead:
		return safetyRead
	case safetyWrite:
		return safetyWrite
	default:
		return safetyExecute
	}
}

// availableTools asks the plugin for its tools and wraps each one. A plugin that
// lists nothing contributes nothing, which is the same outcome as a plugin that
// is not running and is reported as such by the status command.
func (p *Peer) availableTools(ctx context.Context) []tool.Tool {
	raw, err := p.Request(ctx, "tools/list", map[string]any{})
	if err != nil {
		p.log.Debug("plugin tools/list failed", "plugin", p.name, "err", err)
		return nil
	}
	var res struct {
		Tools []toolSpec `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		p.log.Warn("plugin sent an unreadable tools/list", "plugin", p.name, "err", err)
		return nil
	}
	out := make([]tool.Tool, 0, len(res.Tools))
	for _, spec := range res.Tools {
		if spec.Name == "" {
			continue
		}
		out = append(out, &pluginTool{peer: p, spec: spec})
	}
	return out
}

// pluginTool is one tool served by a plugin process. Its name carries the plugin
// prefix, so a rule can address a single plugin tool and a plugin that shadows a
// built-in name cannot collide with it.
type pluginTool struct {
	peer *Peer
	spec toolSpec
}

func (t *pluginTool) Name() string { return t.peer.name + "_" + t.spec.Name }

func (t *pluginTool) Description() string {
	desc := strings.TrimSpace(t.spec.Description)
	if desc == "" {
		return fmt.Sprintf("provided by the %s plugin", t.peer.name)
	}
	return desc + fmt.Sprintf(" (from the %s plugin)", t.peer.name)
}

func (t *pluginTool) Schema() json.RawMessage {
	if len(t.spec.Schema) == 0 || !json.Valid(t.spec.Schema) {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return t.spec.Schema
}

// Origin names the plugin: whatever it returns was written by that process, not here.
func (t *pluginTool) Origin() string { return "plugin:" + t.peer.name }

// Proxied: the schema came over the wire from the plugin, so it is not a contract
// this process may enforce by refusing fields it does not mention.
func (t *pluginTool) Proxied() bool { return true }

func (t *pluginTool) Mutating() bool { return t.spec.level() != safetyRead }

func (t *pluginTool) Executes() bool { return t.spec.level() == safetyExecute }

func (t *pluginTool) Authorize(in json.RawMessage) (string, []string, error) {
	var args map[string]any
	if len(in) > 0 {
		if err := json.Unmarshal(in, &args); err != nil {
			return "", nil, fmt.Errorf("plugin tool arguments must be a JSON object: %w", err)
		}
	}
	return "plugin", []string{t.peer.name + "/" + t.spec.Name}, nil
}

func (t *pluginTool) Execute(ctx context.Context, env *tool.Env, in json.RawMessage) (tool.Result, error) {
	var args map[string]any
	if len(in) > 0 {
		if err := json.Unmarshal(in, &args); err != nil {
			return tool.Result{}, err
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := t.peer.Request(ctx, "tools/call", map[string]any{
		"name":      t.spec.Name,
		"arguments": args,
		"sessionID": env.SessionID,
		"workdir":   env.Workdir,
	})
	if err != nil {
		return tool.Result{}, err
	}
	var res struct {
		Text    string `json:"text"`
		IsError bool   `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return tool.Result{}, fmt.Errorf("plugin %q sent an unreadable tool result: %w", t.peer.name, err)
	}
	if res.IsError {
		return tool.Result{Output: res.Text}, fmt.Errorf("plugin %q: %s", t.peer.name, res.Text)
	}
	return tool.Result{Output: res.Text}, nil
}

// ------------------------------------------------------------- hooks

// Events lists the lifecycle events this plugin handles, which is what lets the
// runner skip the round trip for a plugin that wants nothing.
func (p *Peer) Events() []string {
	if specs := p.hookSpecs(); len(specs) > 0 {
		out := make([]string, 0, len(specs))
		seen := map[string]bool{}
		for _, s := range specs {
			if s.Event != "" && !seen[s.Event] {
				seen[s.Event] = true
				out = append(out, s.Event)
			}
		}
		return out
	}
	return p.handshk.Hooks
}

// Matches reports whether this plugin cares about one event/tool pair. A plugin
// that declares its events without matchers sees all of them.
func (p *Peer) Matches(event, toolName string) bool {
	for _, item := range p.hookSpecs() {
		if !strings.EqualFold(item.Event, event) {
			continue
		}
		if item.Matcher == "" || item.Matcher == "*" || strings.EqualFold(item.Matcher, toolName) {
			return true
		}
	}
	return false
}

type hookSpec struct {
	Event   string `json:"event"`
	Matcher string `json:"matcher"`
}

// hookSpecs is what the plugin answered to hooks/list; Matches reads it, and an
// empty answer means the plugin only named its events during initialize.
func (p *Peer) hookSpecs() []hookSpec {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cached
}

func (p *Peer) setHookSpecs(list []hookSpec) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cached = list
}

// hooksFrom asks the plugin which events it wants, falling back to what it said
// during initialize. The answer is cached because Matches is consulted on every
// tool call and a plugin round trip per call is not what a matcher is for.
func (p *Peer) hooksFrom(ctx context.Context) []hookSpec {
	out := []hookSpec{}
	raw, err := p.Request(ctx, "hooks/list", map[string]any{})
	if err != nil {
		for _, event := range p.handshk.Hooks {
			out = append(out, hookSpec{Event: event})
		}
		p.setHookSpecs(out)
		return out
	}
	var res struct {
		Hooks []hookSpec `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		p.log.Warn("plugin sent an unreadable hooks/list", "plugin", p.name, "err", err)
		p.setHookSpecs(out)
		return nil
	}
	p.setHookSpecs(res.Hooks)
	return res.Hooks
}

// Invoke runs one lifecycle event through the plugin.
func (p *Peer) Invoke(ctx context.Context, event string, payload hooks.Payload) (hooks.Verdict, error) {
	raw, err := p.Request(ctx, "hooks/invoke", map[string]any{"event": event, "payload": payload})
	if err != nil {
		return hooks.Verdict{}, err
	}
	var res struct {
		Block   bool     `json:"block"`
		Reason  string   `json:"reason"`
		Message string   `json:"message"`
		Notes   []string `json:"notes"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return hooks.Verdict{}, fmt.Errorf("plugin %q sent an unreadable hook verdict: %w", p.name, err)
	}
	v := hooks.Verdict{Block: res.Block, Reason: res.Reason, Notes: res.Notes}
	if v.Block && v.Reason == "" {
		v.Reason = "blocked by plugin " + p.name
	}
	if !v.Block && res.Message != "" {
		v.Notes = append(v.Notes, res.Message)
	}
	return v, nil
}

// ------------------------------------------------------------- commands

type commandSpec struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ArgumentHint string `json:"argumentHint"`
}

func (p *Peer) availableCommands(ctx context.Context) []commands.Command {
	raw, err := p.Request(ctx, "commands/list", map[string]any{})
	if err != nil {
		p.log.Debug("plugin commands/list failed", "plugin", p.name, "err", err)
		return nil
	}
	var res struct {
		Commands []commandSpec `json:"commands"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		p.log.Warn("plugin sent an unreadable commands/list", "plugin", p.name, "err", err)
		return nil
	}
	out := make([]commands.Command, 0, len(res.Commands))
	for _, spec := range res.Commands {
		if spec.Name == "" {
			continue
		}
		out = append(out, commands.Command{
			Name:        spec.Name,
			Description: spec.Description + fmt.Sprintf(" (from the %s plugin)", p.name),
			Argument:    spec.ArgumentHint,
			Plugin:      p.name,
		})
	}
	return out
}

// runCommand asks the plugin to expand one of its slash commands into the text
// the model should see.
func (p *Peer) runCommand(ctx context.Context, name, args string) (string, bool, error) {
	raw, err := p.Request(ctx, "commands/run", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", false, err
	}
	var res struct {
		Text    string `json:"text"`
		Handled bool   `json:"handled"`
		IsError bool   `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", false, fmt.Errorf("plugin %q sent an unreadable command result: %w", p.name, err)
	}
	if res.IsError {
		return "", false, fmt.Errorf("plugin %q: %s", p.name, res.Text)
	}
	if !res.Handled {
		return "", false, nil
	}
	return res.Text, true, nil
}
