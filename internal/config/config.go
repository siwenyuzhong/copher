// Package config loads layered JSONC configuration.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"copher/internal/core"
	"copher/internal/frontmatter"
	"copher/internal/policy"
)

// Config is the effective configuration for a location.
type Config struct {
	Model        string              `json:"model"`
	SmallModel   string              `json:"smallModel"`
	DefaultAgent string              `json:"defaultAgent"`
	Server       Server              `json:"server"`
	Providers    map[string]Provider `json:"providers"`
	Agents       map[string]Agent    `json:"agents"`
	Permissions  []policy.Rule       `json:"permissions"`
	Policies     []policy.Rule       `json:"policies"`
	Limits       Limits              `json:"limits"`
	Compaction   Compaction          `json:"compaction"`
	Verification Verification        `json:"verification"`
	Review       Review              `json:"review"`
	Quest        Quest               `json:"quest"`
	MCP          MCP                 `json:"mcp"`
	WebSearch    WebSearch           `json:"websearch"`
	Skills       []string            `json:"skills"`
	Commands     []string            `json:"commands"`
	Plugins      []Plugin            `json:"plugins"`
	Instructions []string            `json:"instructions"`
	VCS          VCS                 `json:"vcs"`
	Fetch        Fetch               `json:"fetch"`
	Browser      Browser             `json:"browser"`
	Preview      Preview             `json:"preview"`
	LSP          LSP                 `json:"lsp"`
	Undo         Undo                `json:"undo"`
	Grep         Grep                `json:"grep"`
	Shell        Shell               `json:"shell"`
	Remote       Remote              `json:"remote"`
	Container    Container           `json:"container"`
	Theme        Theme               `json:"theme"`
	Keys         Keys                `json:"keys"`
	Hooks        Hooks               `json:"hooks"`
	CodeMode     CodeMode            `json:"codeMode"`
	Jobs         Jobs                `json:"jobs"`
	// Sentry 是巡逻机器人：回合之间检查任务清单，把停下来的会话叫回去继续。
	Sentry    Sentry         `json:"sentry"`
	Memory    Memory         `json:"memory"`
	Triggers  Triggers       `json:"triggers"`
	Redact    Redact         `json:"redact"`
	Retention Retention      `json:"retention"`
	Feedback  Feedback       `json:"feedback"`
	FCM       FCM            `json:"fcm,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	// Location metadata, not serialized.
	Root    string    `json:"-"`
	Workdir string    `json:"-"`
	Project string    `json:"-"`
	Loaded  time.Time `json:"-"`
	// SecretProblems accumulates the secrets OpenSecrets could not unlock, in the
	// order they were found, alongside the empty values that replaced them. It rides
	// on the Config because the degradation happens there: whoever loads a
	// configuration may not be the one holding the logger, and a startup warning that
	// is thrown away at load time is a person running a server that quietly lost
	// every key it had.
	SecretProblems []string `json:"-"`
	// Warnings names each configuration value that a hand-authored .jsonc lost to the
	// program-written .json beside it. Nothing else reports that merge: the file is read
	// again on every start, the value is simply never used, and a person editing the
	// commented copy has no way to notice. Whoever holds a logger says them out loud.
	Warnings []string `json:"-"`
	// remoteLive replaces Remote for a running process once the servers page
	// has rewritten the list. Every holder of this *Config sees the published
	// section without a restart; nil until someone publishes.
	remoteLive atomic.Pointer[Remote]
}

// Server holds HTTP settings.
type Server struct {
	Addr     string   `json:"addr"`
	Token    string   `json:"token"`
	CORS     []string `json:"cors"`
	RingSize int      `json:"ringSize"`
	BodySize int64    `json:"bodySize"`
	// Keys are the tokens a client may present instead of the master token, each one
	// pinned to a project. The master reaches every tenant and every method; a key
	// reaches the one it names, and no amount of query parameters widen it.
	Keys []APIKey `json:"keys,omitempty"`
	// RatePerMinute is one tenant's request budget. Zero, the default, is no budget:
	// a server that serves its own machine does not need to police itself.
	RatePerMinute float64 `json:"ratePerMinute,omitempty"`
	// Terminals registers /api/terminals: a browser-attached pseudo-terminal that
	// runs whatever the request names, in this workspace, with no permission prompt
	// in front of it. It is off because every other way of reaching a shell here goes
	// through the policy engine, and a server that listens on a shared or public
	// address cannot tell who will knock. Only a loopback server that minted its own
	// token — the desktop shell — should turn this on.
	Terminals bool `json:"terminals,omitempty"`
	// AllowedHosts widens the names this server will answer to when it has a token.
	// A request whose Host is neither an IP literal nor localhost is otherwise
	// refused, because a domain an attacker controls can be pointed at this machine
	// by DNS after the browser has been tricked into visiting it — the rebinding that
	// makes a loopback-only server reachable from a webpage. Anyone serving under a
	// real hostname (box.local, a reverse proxy's server_name) lists it here.
	AllowedHosts []string `json:"allowedHosts,omitempty"`
}

// APIKey is one scoped token. A token belongs in a secret store rather than in this
// file, so a value here that starts with the seal marker is unlocked the same way a
// provider key is.
type APIKey struct {
	Token    string `json:"token"`
	Project  string `json:"project"`
	Label    string `json:"label,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// OfflineProviderID is the built-in provider that answers a prompt by echoing it,
// which is what lets a machine with no API key — and the whole test suite — run a
// real turn. It is not a model anybody should be handed to choose, so it is hidden
// from every picker and the name is reserved against the add-model endpoint.
const OfflineProviderID = "fake"

// Provider describes one inference backend.
type Provider struct {
	Type      string            `json:"type"` // openai | anthropic | gemini | fake | openai-compatible
	BaseURL   string            `json:"baseURL"`
	APIKey    string            `json:"apiKey"`
	APIKeyEnv string            `json:"apiKeyEnv"`
	Headers   map[string]string `json:"headers"`
	Models    []ModelConfig     `json:"models"`
	// Compression and request tuning.
	MaxTokensField string `json:"maxTokensField,omitempty"` // max_tokens | max_completion_tokens
	StreamUsage    *bool  `json:"streamUsage,omitempty"`
	// RateLimit is the sustained requests per second allowed for this provider;
	// 0 means the default. RateBurst is how many may go at once.
	RateLimit float64 `json:"rateLimit,omitempty"`
	RateBurst int     `json:"rateBurst,omitempty"`
	// MaxConcurrent caps how many inference streams may run against this provider
	// at the same time; 0 means the default. Sessions and subagents share it.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
	// Proxy is the HTTP proxy this provider's requests go through, e.g.
	// "http://127.0.0.1:7897". Empty means HTTPS_PROXY/HTTP_PROXY, which is what a
	// machine-level proxy sets and what a GUI app launched by launchd never inherits.
	// It exists per provider rather than per program because one endpoint may be
	// reachable directly while another is refused at this exit address.
	Proxy string `json:"proxy,omitempty"`
}

// ModelConfig describes a model exposed by a provider.
type ModelConfig struct {
	ID              string  `json:"id"`
	Name            string  `json:"name,omitempty"`
	Context         int     `json:"context,omitempty"`
	Output          int     `json:"output,omitempty"`
	InputCost       float64 `json:"inputCost,omitempty"`  // USD per 1M tokens
	OutputCost      float64 `json:"outputCost,omitempty"` // USD per 1M tokens
	CacheReadCost   float64 `json:"cacheReadCost,omitempty"`
	Reasoning       bool    `json:"reasoning,omitempty"`
	ReasoningEffort string  `json:"reasoningEffort,omitempty"` // off|minimal|low|medium|high; empty = provider default
	Vision          bool    `json:"vision,omitempty"`
	// VisionSet records that the file answered the vision question, which the bool
	// alone cannot: {"id": "m"} and {"id": "m", "vision": false} both decode to false,
	// and only the second is an operator saying the model is blind. Filled by the load,
	// never written back out.
	VisionSet bool `json:"-"`
	Free      bool `json:"free,omitempty"` // the provider charges nothing for this model
}

// reasoningEfforts is the ladder every surface (panel form, /connect, config) shares.
// "off" disables thinking outright, the tiers ask for a shorter or longer budget, and
// an empty value pins nothing so the provider default applies — the only choice that
// is safe on every model.
var reasoningEfforts = map[string]bool{"off": true, "minimal": true, "low": true, "medium": true, "high": true}

// NormalizeReasoningEffort trims and lowercases an effort value and reports whether
// the ladder understands it. Empty is always accepted.
func NormalizeReasoningEffort(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", true
	}
	return s, reasoningEfforts[s]
}

// applyReasoningEffort writes the thinking settings onto a model object. An empty
// effort pins nothing (a new model stays thinking-free and an existing one keeps
// what the file said). "off" drops the reasoning flag rather than setting it: the
// providers read an explicit off anyway, and leaving the flag on would make the
// panel advertise thinking for a model that was just silenced.
func applyReasoningEffort(mm map[string]any, effort string) {
	if effort == "" {
		return
	}
	mm["reasoningEffort"] = effort
	if effort == "off" {
		delete(mm, "reasoning")
	} else {
		mm["reasoning"] = true
	}
}

// ptrTo is for the few config fields where "nobody wrote this" has to stay
// distinguishable from "this was written as the zero value": an agent that never
// mentions the acceptance gate falls through to the global setting, and an agent
// that sets it to false means something else entirely.
func ptrTo[T any](v T) *T { return &v }

// Agent configures one agent persona.
type Agent struct {
	Description  string        `json:"description"`
	Mode         string        `json:"mode"` // primary | subagent | internal
	Model        string        `json:"model"`
	Prompt       string        `json:"prompt"`
	Tools        []string      `json:"tools"`
	DisableTools []string      `json:"disableTools"`
	Permissions  []policy.Rule `json:"permissions"`
	Temperature  *float64      `json:"temperature"`
	Steps        int           `json:"steps"`
	// MaxToolCalls overrides the global limits.maxToolCalls for this agent alone.
	// Zero keeps the global value; a positive number is this agent's own ceiling.
	MaxToolCalls int `json:"maxToolCalls,omitempty"`
	// ReasoningEffort overrides the model registry's thinking budget for this
	// agent alone. Empty uses the model's setting; "off" disables thinking; the
	// other tiers (minimal|low|medium|high) pin a shorter or longer budget.
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// SubagentDepth is how many levels of subagents this agent may open: 0 or unset
	// means one level (a child may not spawn), -1 means unlimited. Set
	// disableTools:["subagent"] instead to take the tool away entirely.
	SubagentDepth int `json:"subagentDepth"`
	// Verification turns the acceptance gate on or off for this agent. A pointer
	// because the agent's own silence has to fall through to verification.enabled:
	// an ordinary false would mean "this agent is exempt", and every agent file
	// that never mentions the gate would silently opt out of it.
	Verification *bool `json:"verification,omitempty"`
	// Review is the same kind of override for the reviewer gate. It is a different
	// pointer from Verification because the two gates are meant to be separable:
	// running the tests is cheaper than paying a second model to judge them.
	Review *bool `json:"review,omitempty"`
	// ProgressGuard overrides limits.progressGuard for this agent alone. A pointer
	// for the same reason as Verification: silence has to fall through to the
	// global switch, and a weak model is often the reason a person turned the
	// guard on in the first place — or the reason they turned it off for one agent
	// while keeping it for the rest.
	ProgressGuard *bool `json:"progressGuard,omitempty"`
	// Runtime names an external agent program that runs this agent's turns instead
	// of the built-in engine. Empty means the engine, which is the default and the
	// only runtime every installation has. A name whose program is not installed on
	// this machine also falls through to the engine, so configs stay portable
	// between machines that have different agents on them.
	Runtime string `json:"runtime,omitempty"`
}

// VerificationWanted reports whether the acceptance gate applies to this agent:
// its own setting when it has one, otherwise the global verification.enabled.
func (a Agent) VerificationWanted(global bool) bool {
	if a.Verification != nil {
		return *a.Verification
	}
	return global
}

// ReviewWanted reports whether this turn's change gets read by the reviewer agent.
func (a Agent) ReviewWanted(global bool) bool {
	if a.Review != nil {
		return *a.Review
	}
	return global
}

// ProgressGuardWanted reports whether the weak-model progress checks apply to
// this agent: its own switch when it has one, otherwise limits.progressGuard.
func (a Agent) ProgressGuardWanted(global bool) bool {
	if a.ProgressGuard != nil {
		return *a.ProgressGuard
	}
	return global
}

// DepthBudget is how many subagent levels the agent may open, with -1 meaning
// unlimited. An unset value keeps the historical one level.
func (a Agent) DepthBudget() int {
	switch {
	case a.SubagentDepth == 0:
		return 1
	case a.SubagentDepth < 0:
		return -1
	default:
		return a.SubagentDepth
	}
}

// Limits bounds runtime work.
type Limits struct {
	// MaxSteps is the ceiling on model round trips inside one turn. Zero — the
	// default — means no ceiling: the turn ends when the model answers without
	// asking for another tool. A turn that runs long is not a turn that is wrong, and
	// "独立做完整个项目" is well past any number worth picking here; what stops a
	// genuinely stuck turn is the repeated-failure guard, turnTimeout, and TurnAsk.
	MaxSteps int `json:"maxSteps"`
	// MaxToolCalls is the ceiling on tool calls inside one turn, and zero means the
	// same no-ceiling answer as MaxSteps. The two are different axes — a model that
	// fires a batch of eight searches per step can cross a hundred calls in a dozen
	// steps — so a project that wants a number can set either one alone.
	MaxToolCalls int `json:"maxToolCalls"`
	// TurnAsk is the long-turn check-in: once a turn has run this many calls, or this
	// much wall clock, the runtime asks a person whether it should keep going. It
	// exists because a turn with no ceiling is a turn with no cost brake, and the
	// brake a person can answer is better than one that silently amputates their
	// tools. nil uses the built-in yes; setting false leaves only the explicit
	// ceilings above.
	TurnAsk *bool `json:"turnAsk"`
	// TurnAskCalls is how many calls one stretch of a turn runs before the check-in.
	// Zero turns that dimension off.
	TurnAskCalls int `json:"turnAskCalls"`
	// TurnAskAfter is the same check-in measured in wall clock, because a turn of
	// big parallel batches and a turn of one-second greps are not the same wait for
	// the person watching it. Zero turns that dimension off.
	TurnAskAfter     time.Duration `json:"-"`
	TurnAskText      string        `json:"turnAskAfter"`
	MaxParallelTools int           `json:"maxParallelTools"`
	ToolOutputBytes  int           `json:"toolOutputBytes"`
	TurnTimeout      time.Duration `json:"-"`
	TurnTimeoutText  string        `json:"turnTimeout"`
	// LoopBreaks is how many times the turn re-asks after the model's stream
	// degenerates into a repetition loop before it gives up on the deliverables.
	// Zero uses the built-in two, the shipped value; negative is read the safe way
	// and treated as zero.
	LoopBreaks       int           `json:"loopBreaks"`
	IdleTTL          time.Duration `json:"-"`
	IdleTTLText      string        `json:"idleTTL"`
	MaxBodyBytes     int64         `json:"maxBodyBytes"`
	MaxSessions      int           `json:"maxSessions"`
	ShellTimeout     time.Duration `json:"-"`
	ShellTimeoutText string        `json:"shellTimeout"`
	// ToolTimeout bounds a single tool call that has no deadline of its own. Without
	// it one stalled MCP server or wedged filesystem holds the turn open until the
	// turn timeout, which is measured in tens of minutes, and the model learns
	// nothing until then. A tool that waits for a person or for a child session is
	// exempt: the wait is the job.
	ToolTimeout     time.Duration `json:"-"`
	ToolTimeoutText string        `json:"toolTimeout"`
	// RateWait is the first pause of the rate-limit ladder: when a gateway
	// rejects a request for its per-minute budget the turn waits this long, then
	// twice as long, four times as long, up to a minute and a half per pause.
	RateWait     time.Duration `json:"-"`
	RateWaitText string        `json:"rateLimitWait"`
	// RateWaits is how many pauses one turn may spend before the failure is
	// reported; 0 uses the built-in five.
	RateWaits int `json:"rateLimitRetries"`
	// TransientWaits bounds how many times one run of transient model faults
	// (request timeout, stream idle, dropped connection, 408/5xx) is waited out
	// and re-asked before the turn gives up. 0 uses the built-in default;
	// negative disables the waits. Each accepted request resets the budget.
	TransientWaits int `json:"transientRetries"`
	// TransientWait is the first pause of the transient-fault ladder; it doubles
	// up to a minute per pause.
	TransientWait     time.Duration `json:"-"`
	TransientWaitText string        `json:"transientWait,omitempty"`
	// SteerForce is how long a prompt handed to the running turn may go unread
	// before the runtime stops waiting for the model to notice it: the current
	// stream is cut, and a call that holds steering (a subagent, an MCP tool) is
	// interrupted. Steering is otherwise read only at a step boundary, and one
	// long stream or one delegated task can own a boundary for minutes — which is
	// a person talking to a turn that never answers. Zero turns forcing off and
	// leaves a steer waiting for the next boundary, as it always did.
	SteerForce     time.Duration `json:"-"`
	SteerForceText string        `json:"steerForceAfter"`

	// StreamIdle bounds how long a turn waits for any model-stream progress (the
	// first byte, or the next delta). A weak/overloaded model or a flaky gateway
	// can accept a request and then go silent; without this the turn sits until the
	// whole TurnTimeout, which reads as "thinking forever". Zero disables it; a
	// negative value means "use the built-in default".
	StreamIdleTimeout     time.Duration `json:"-"`
	StreamIdleTimeoutText string        `json:"streamIdleTimeout,omitempty"`

	// ProgressGuard turns on the weak-model progress checks: a multi-step turn
	// that acts without planning is nudged to write a plan, a reply that only
	// describes the next step without calling a tool is nudged to act, and a run
	// of steps that produces no progress is pushed to deliver or explain the
	// blockage. nil means the shipped yes; false turns all three off.
	ProgressGuard *bool `json:"progressGuard"`
}

// TurnAskWanted reports whether the long-turn check-in is on. A configuration
// assembled in code rather than loaded from disk has no pointer here, and the
// answer it should get is the shipped one; whether there is anything to ask *about*
// is the caller's other check, since both thresholds at zero already means never.
func (l Limits) TurnAskWanted() bool {
	if l.TurnAsk == nil {
		return true
	}
	return *l.TurnAsk
}

// ProgressGuardWanted reports whether the weak-model progress checks are on. A
// configuration assembled in code has no pointer here and gets the shipped yes;
// an explicit false in the JSON switches every check off.
func (l Limits) ProgressGuardWanted() bool {
	if l.ProgressGuard == nil {
		return true
	}
	return *l.ProgressGuard
}

// Theme overrides the transcript palette. Every value is a colour lipgloss
// understands: "#rrggbb" or a 256-colour index such as "39". An empty value
// keeps the built-in, which is picked to stay readable on dark and light
// terminals alike.
type Theme struct {
	Accent string `json:"accent"` // headings, tool names, context meter
	Info   string `json:"info"`   // answers, progress bar, links
	OK     string `json:"ok"`     // additions and confirmations
	Warn   string `json:"warn"`   // the working spinner
	Error  string `json:"error"`  // failures and deletions
	Muted  string `json:"muted"`  // dim text, rules, help
}

// Keys remaps the interactive shortcuts. A value is a key name as the terminal
// reports it ("ctrl+g", "esc", "alt+enter"). The built-in key keeps working.
type Keys map[string]string

// KeyActions lists the shortcuts the TUI can remap.
var KeyActions = []string{
	"interrupt", "thinking", "quit", "copy", "yolo", "pageUp", "pageDown", "newline",
	"tabNew", "tabClose", "tabNext", "tabPrev",
}

// validate checks the palette overrides. Colours reach lipgloss as they are
// written, so a typo here is the only place it can be caught.
func (t Theme) validate() error {
	for name, c := range map[string]string{
		"accent": t.Accent, "info": t.Info, "ok": t.OK,
		"warn": t.Warn, "error": t.Error, "muted": t.Muted,
	} {
		if c == "" {
			continue
		}
		if !isHexColor(c) && !isColorIndex(c) {
			return fmt.Errorf("theme.%s: %q is neither #rrggbb nor a 256-colour index", name, c)
		}
	}
	return nil
}

func isHexColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func isColorIndex(s string) bool {
	if len(s) == 0 || len(s) > 3 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 0 && n <= 255
}

// Undo journals what a turn wrote so it can be rolled back.
type Undo struct {
	Enabled bool `json:"enabled"`
	// MaxBytes is the largest file worth journaling; a bigger file is written
	// anyway, it just cannot be undone.
	MaxBytes int64 `json:"maxBytes"`
	// Depth is how many groups each session keeps.
	Depth int `json:"depth"`
}

// Hooks configures shell commands run on agent lifecycle events.
type Hooks struct {
	Enabled bool `json:"enabled"`
	// Timeout is the default per-hook deadline.
	Timeout            time.Duration `json:"-"`
	TimeoutText        string        `json:"timeout"`
	PreToolUse         []Hook        `json:"PreToolUse"`
	PostToolUse        []Hook        `json:"PostToolUse"`
	PostToolUseFailure []Hook        `json:"PostToolUseFailure"`
	PostToolBatch      []Hook        `json:"PostToolBatch"`
	PermissionRequest  []Hook        `json:"PermissionRequest"`
	SessionStart       []Hook        `json:"SessionStart"`
	SessionEnd         []Hook        `json:"SessionEnd"`
	UserPromptSubmit   []Hook        `json:"UserPromptSubmit"`
	PreCompact         []Hook        `json:"PreCompact"`
	PostCompact        []Hook        `json:"PostCompact"`
	SubagentStart      []Hook        `json:"SubagentStart"`
	SubagentStop       []Hook        `json:"SubagentStop"`
	Stop               []Hook        `json:"Stop"`
	StopFailure        []Hook        `json:"StopFailure"`
	Notification       []Hook        `json:"Notification"`
}

// Hook is one command bound to an event. It receives the event payload as JSON
// on stdin; exit 0 continues, exit 2 blocks, anything else is a warning.
type Hook struct {
	// Event is filled in when the hook is read back out of a bucket.
	Event   string   `json:"-"`
	Matcher string   `json:"matcher"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// Timeout overrides the per-event default.
	Timeout     time.Duration `json:"-"`
	TimeoutText string        `json:"timeout"`
}

// For returns the hooks bound to one event, with Event filled in.
func (h *Hooks) For(event string) []Hook {
	if h == nil || !h.Enabled {
		return nil
	}
	var list []Hook
	switch event {
	case "PreToolUse":
		list = h.PreToolUse
	case "PostToolUse":
		list = h.PostToolUse
	case "PostToolUseFailure":
		list = h.PostToolUseFailure
	case "PostToolBatch":
		list = h.PostToolBatch
	case "PermissionRequest":
		list = h.PermissionRequest
	case "SessionStart":
		list = h.SessionStart
	case "SessionEnd":
		list = h.SessionEnd
	case "UserPromptSubmit":
		list = h.UserPromptSubmit
	case "PreCompact":
		list = h.PreCompact
	case "PostCompact":
		list = h.PostCompact
	case "SubagentStart":
		list = h.SubagentStart
	case "SubagentStop":
		list = h.SubagentStop
	case "Stop":
		list = h.Stop
	case "StopFailure":
		list = h.StopFailure
	case "Notification":
		list = h.Notification
	}
	out := make([]Hook, 0, len(list))
	for _, item := range list {
		if item.Command == "" {
			continue
		}
		item.Event = event
		out = append(out, item)
	}
	return out
}

// DefaultTimeout is the deadline for a hook that does not set its own.
func (h *Hooks) DefaultTimeout() time.Duration {
	if h != nil && h.Timeout > 0 {
		return h.Timeout
	}
	return 10 * time.Second
}

// Duration is this hook's deadline, falling back to the configured default.
func (h Hook) Duration() time.Duration { return h.Timeout }

// CodeMode configures the JavaScript the model can write to compose tools.
//
// The node subprocess is not a security boundary: it runs as this same user, with
// this same file and network access, and the only thing Copher actually controls
// is which tools a script may call through it.
type CodeMode struct {
	Enabled bool `json:"enabled"`
	// Node overrides the interpreter found on PATH.
	Node string `json:"node"`
	// Timeout is the deadline for a run that does not ask for one.
	Timeout     time.Duration `json:"-"`
	TimeoutText string        `json:"timeout"`
	// MaxTimeout caps the timeoutMs a single call may ask for.
	MaxTimeout     time.Duration `json:"-"`
	MaxTimeoutText string        `json:"maxTimeout"`
	// MemoryMB becomes --max-old-space-size, so a runaway script is stopped by V8
	// rather than by the machine swapping.
	MemoryMB int `json:"memoryMB"`
	// AllowTools widens the proxied set beyond the read-only default. Naming a tool
	// here is what makes write, shell or subagent reachable from a script.
	AllowTools []string `json:"allowTools"`
}

// Allowed reports whether a named tool may be called from a Code Mode script.
func (c CodeMode) Allowed(name string) bool {
	for _, item := range c.AllowTools {
		if item == name || item == "*" {
			return true
		}
	}
	return false
}

// Memory configures the durable notes a project accumulates across sessions.
//
// It is on by default because the store is the same SQLite file the sessions already
// use: no key, no network, no new dependency. The budget is what keeps it honest — a
// memory block that grows without a ceiling is a second, worse context.
type Memory struct {
	Enabled bool `json:"enabled"`
	// MaxTokens bounds the block injected into a prompt. The renderer treats four
	// bytes as a token and stops at the ceiling rather than truncating a line.
	MaxTokens int `json:"maxTokens"`
	// MaxEntries bounds how many notes are read before the budget is applied, so a
	// project with thousands of notes still answers a turn in one query.
	MaxEntries int `json:"maxEntries"`
	// AutoCapture asks the model to distill one durable note at the end of a turn.
	// On by default: notes are what make later sessions cheaper, and the capture call
	// uses the small model on a capped tail so its cost stays bounded. Set it to false
	// to stop writing notes automatically; injection is always automatic when notes
	// exist, so turning capture off never hides notes already saved.
	AutoCapture bool `json:"autoCapture"`
}

// Jobs configures the scheduler that fires stored prompts on a cron pattern.
//
// A firing runs with nobody watching, in whatever mode the job names, which is the
// reason this block exists: switching it off leaves a schedule readable but sleeping,
// and creating a job while it sleeps says so rather than storing a promise nothing
// keeps.
type Jobs struct {
	Enabled bool `json:"enabled"`
	// Tick is how often the schedule is consulted. One tick is one indexed query and
	// no work at all when nothing is due, so a short tick is cheap.
	Tick     time.Duration `json:"-"`
	TickText string        `json:"tick"`
	// Lease is how long a firing is claimed for. A run that outlives it can be fired
	// again by whoever consults the schedule next, so it has to be longer than the
	// longest prompt a job is expected to take.
	Lease     time.Duration `json:"-"`
	LeaseText string        `json:"lease"`
	// RunTimeout bounds one firing. Zero leaves the run bounded only by the lease.
	RunTimeout     time.Duration `json:"-"`
	RunTimeoutText string        `json:"runTimeout"`
	// MaxConcurrent is how many firings one tick may start. A schedule that is due
	// for more than that catches up over the following ticks.
	MaxConcurrent int `json:"maxConcurrent"`
	// CatchUpDefault is what a job that names no policy of its own does with the
	// minutes it slept through: "collapse" drops them, "last" runs the most recent
	// one, "all" replays them oldest-first up to MaxMissedDefault, and "none" refuses
	// a firing that arrived too late to be the one that was planned.
	CatchUpDefault string `json:"catchUpDefault"`
	// MaxMissedDefault bounds the replays "all" will make for one backlog, because a
	// laptop closed for a week owes that week's minutes to nobody.
	MaxMissedDefault int `json:"maxMissedDefault"`
}

// Sentry configures the patrol bot that keeps an unfinished task list from being
// quietly abandoned.
//
// It has an enabled switch where Quest has none, because this one runs on its own
// clock rather than only when somebody asks for it: an ordinary conversation can be
// continued by it, and that is something an operator has to be able to say no to.
type Sentry struct {
	// Enabled starts the patrol with the process.
	Enabled bool `json:"enabled"`
	// Tick is how often the task lists are read. One tick is a few queries and no
	// spending at all unless something is found unfinished.
	Tick     time.Duration `json:"-"`
	TickText string        `json:"tick"`
	// Cooldown is how long a conversation must have been quiet before the bot
	// speaks to it. It is what keeps the bot out of a turn that ended one second
	// ago and may be followed by the person's own next message.
	Cooldown     time.Duration `json:"-"`
	CooldownText string        `json:"cooldown"`
	// MaxNudges is how many times one conversation may be told to continue before
	// the bot leaves it alone. A list a model cannot finish in nine turns will not
	// be finished in twelve, and the trail records that it gave up.
	MaxNudges int `json:"maxNudges"`
	// MaxSessions bounds how many conversations one pass reads, newest first.
	MaxSessions int `json:"maxSessions"`
}

// Triggers configures the event entry point: webhooks, alerts and CI callbacks
// arriving over HTTP as one text each, and either starting a session or being
// filed away.
//
// It is switched off because every event is somebody else's words going straight
// into a model's mouth, and the default workspace is this machine's. Turning it
// on says an operator wants that door open and has picked the small model that
// filters it: since an unlisted source is a candidate, the model is the filter,
// and "enabled" without one is a door with no lock.
type Triggers struct {
	Enabled bool `json:"enabled"`
	// Model is the "providerID/modelID" reference that judges events. Required when
	// enabled; it should be a cheap one, as every candidate event costs a request.
	Model string `json:"model,omitempty"`
	// Agent names the persona the started sessions run as. Empty means the
	// configured default agent.
	Agent string `json:"agent,omitempty"`
	// Policy pins a source to "allow" (route without asking), "ignore" (drop on
	// arrival) or "candidate" (ask the model). A source missing here is a candidate.
	Policy map[string]string `json:"policy,omitempty"`
	// Secrets is the shared HMAC key per source, keyed like Policy. A source with a
	// secret must sign its posts — see httpapi's X-Copher-Signature check, which is
	// computed over the request body bytes — so the token that lets a caller in at
	// all is no longer the only thing standing between a webhook URL and a session.
	// The value may be sealed like an apiKey, and an unopenable one blanks to "" at
	// startup, which refuses that source's events rather than accepting them
	// unsigned: a lock that fails open is not a lock.
	Secrets map[string]string `json:"secrets,omitempty"`
	// RatePerMinute bounds one source's intake, separately from server.ratePerMinute
	// which budgets a tenant: an alerting system that fires on every log line is one
	// source, and the session queue it can produce is not bounded by anything else.
	// Zero, the default, is unlimited.
	RatePerMinute int `json:"ratePerMinute,omitempty"`
}

// Plugin is a helper process that speaks Copher's JSON-RPC over its standard
// streams and contributes hooks, tools or slash commands.
type Plugin struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// Provides limits what a plugin may contribute, as a subset of "hook", "tool"
	// and "command". Empty means whatever the plugin itself offers.
	Provides []string `json:"provides"`
	// Env is added to the process on top of the inherited allowlist.
	Env map[string]string `json:"env"`
	// Timeout bounds one request to the plugin.
	Timeout     time.Duration `json:"-"`
	TimeoutText string        `json:"timeout"`
}

// Offers reports whether this plugin is allowed to contribute one kind.
func (p Plugin) Offers(kind string) bool {
	if len(p.Provides) == 0 {
		return true
	}
	for _, item := range p.Provides {
		if strings.EqualFold(strings.TrimSpace(item), kind) {
			return true
		}
	}
	return false
}

// Compaction configures context compaction.
type Compaction struct {
	Auto   bool `json:"auto"`
	Keep   int  `json:"keepTokens"`
	Buffer int  `json:"buffer"`
}

// Verification is the gate that refuses to end a turn that changed files without
// having run something that could fail. The build prompt has always asked the model
// to verify, and an ask is only ever as strong as the reader's intentions: a model
// that ran out of patience, or one told a nearby task was more urgent, reports
// "done" with the change unbuilt and nobody contradicts it. The gate makes the
// contradiction automatic.
//
// It is a non-adversarial heuristic and deliberately does not pretend to be more.
// It looks at which commands were actually invoked, so `echo ok` passes it and a
// determined model can defeat it; what it cannot be defeated by is the ordinary
// case of a model that simply stopped short of running the test. That is the miss
// this exists for. Whether a change is *correct* stays with the reviewer agent.
type Verification struct {
	// Enabled is the global switch. Off by default: a turn's natural end is what a
	// hundred existing tests assert, and the gate belongs on an agent that does
	// work, not on a plan, an explore, or a title run.
	Enabled bool `json:"enabled"`
	// Commands are regexes counting as acceptance evidence. Empty uses the
	// built-in set (go test/build, npm/cargo/pip style test and build invocations,
	// make, gradle, golangci-lint), which covers the common repositories without
	// configuration; set this when the project's real gate is something else.
	Commands []string `json:"commands"`
	// MaxRounds is how many times one turn may be sent back for evidence before the
	// runtime lets it end without any. Bounded because the loop still has a step
	// ceiling, and a gate that outlasts the budget reports a step-limit error
	// instead of a finished task. 0 uses the built-in default.
	MaxRounds int `json:"maxRounds"`
}

// Review is the second gate: a reader that looks at what the turn produced and says
// whether it holds up. Verification asks "did you run something that could fail";
// only a fresh pair of eyes can answer "should it have failed".
//
// It costs a whole child session per turn, so it is guarded by more than a switch:
// it runs only on a turn that actually changed files, which is the only kind of turn
// with a diff to judge. A question that was answered by reading is not reviewed.
type Review struct {
	// Enabled is the global switch, off by default for the same reason
	// verification.enabled is: an agent that only reads should not pay for a
	// reviewer of nothing.
	Enabled bool `json:"enabled"`
	// Agent names the persona that does the reading. It must have no write access:
	// a reviewer that can fix the change cannot be trusted to only judge it.
	Agent string `json:"agent"`
	// MaxRounds is how many times one turn may be sent back with findings before
	// the runtime lets it end with them unresolved. 0 uses the built-in default of
	// one: a single round trip of disagreement is a review, an argument is not.
	MaxRounds int `json:"maxRounds"`
	// Timeout bounds one review round. A reviewer is a second opinion, not a second
	// task: the answer it judges is already written, and a gate that runs for five
	// minutes is not a check but a hostage. 0 uses the built-in default of two
	// minutes; a review that times out releases the turn as unreviewed, the same
	// way a reviewer that never started does.
	TimeoutText string        `json:"timeout"`
	Timeout     time.Duration `json:"-"`
}

// Quest bounds the loop that drives a whole project: one turn is the engine's
// business, a quest is a turn repeated until something other than the model says
// the work is done.
//
// There is no enabled switch. A quest is only ever started on purpose — `copher
// quest`, or /quest in the TUI — so nothing here changes how an ordinary session
// behaves, and an ordinary session cannot accidentally become a long unpaid run.
type Quest struct {
	// MaxRounds is how many turns one quest may take. It is the ceiling on the
	// model's own optimism, not on the work: a spec that needs more rounds than
	// this was either under-specified or is too big for one quest, and the honest
	// answer is to stop and say so rather than to keep spending.
	MaxRounds int `json:"maxRounds"`
	// StallLimit is how many rounds in a row may end with an unchanged verdict
	// before the quest gives up. This is the guard that matters most: a loop that
	// cannot make progress will otherwise spend every remaining round proving it
	// cannot make progress.
	StallLimit int `json:"stallLimit"`
	// TurnTimeout bounds one turn inside a quest. Zero uses the session's own
	// limits.turnTimeout, which is the right default because a quest turn is still
	// one turn.
	TurnTimeout     time.Duration `json:"-"`
	TurnTimeoutText string        `json:"turnTimeout"`
	// WallClock bounds the whole quest regardless of rounds, because a laptop that
	// closes overnight should not resume into a five-hour run nobody asked for.
	WallClock     time.Duration `json:"-"`
	WallClockText string        `json:"wallClock"`
	// UsageCeiling is a cost cap in the same unit the session records, and the
	// first place in the program that enforces usage rather than only counting it.
	// Zero means no cap.
	UsageCeiling float64 `json:"usageCeiling"`
}

// MCP holds MCP server definitions.
type MCP struct {
	Servers map[string]MCPServer `json:"servers"`
}

// MCPServer is either a local or remote MCP endpoint.
type MCPServer struct {
	Type        string            `json:"type"` // local | remote
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Timeout     time.Duration     `json:"-"`
	TimeoutText string            `json:"timeout,omitempty"`
	// OAuth turns a remote server into an authenticated one. A server entry with a
	// bearer token it can paste into headers should use `headers` instead; this
	// block is for providers that hand out short-lived tokens.
	OAuth *MCPAuth `json:"oauth,omitempty"`
}

// MCPAuth is the OAuth block of a remote MCP server: where to authorize, where to
// exchange, what to ask for and where the loopback callback listens.
type MCPAuth struct {
	ClientID     string   `json:"clientID"`
	ClientSecret string   `json:"clientSecret,omitempty"`
	AuthURL      string   `json:"authURL"`
	TokenURL     string   `json:"tokenURL"`
	Scopes       []string `json:"scopes,omitempty"`
	RedirectPort int      `json:"redirectPort,omitempty"`
	// NoBrowser prints the authorization URL instead of opening one, which is what
	// makes the flow usable over ssh.
	NoBrowser bool `json:"noBrowser,omitempty"`
}

// WebSearch configures the websearch tool.
type WebSearch struct {
	Provider string `json:"provider"` // bing | brave | tavily | none
	APIKey   string `json:"apiKey"`
	Endpoint string `json:"endpoint"`
}

// VCS toggles repository integration.
type VCS struct {
	Enabled   bool `json:"enabled"`
	Snapshots bool `json:"snapshots"`
}

// Fetch configures the webfetch tool.
type Fetch struct {
	AllowPrivate bool  `json:"allowPrivate"`
	MaxBytes     int64 `json:"maxBytes"`
}

// Browser configures the browser tool: the Chromium-family binary it drives over the
// Chrome DevTools Protocol, and how far it may reach.
type Browser struct {
	// ChromePath names the executable. Empty means look for one: the usual names on
	// PATH, then the macOS application bundles, then a Playwright download. The tool
	// is not offered at all when nothing is found, so a model never spends a call on
	// a browser that is not installed.
	ChromePath string `json:"chromePath"`
	// Headless starts the browser with no window. It is the default because the agent
	// has no screen to look at: what it needs is the pixels a page renders, which a
	// headless Chrome produces just as well, and a visible window stealing focus on
	// every call is a way to make the user's machine unusable for a minute.
	Headless bool `json:"headless"`
	// AllowPrivate lets it open addresses on private networks and link-local ranges.
	// Loopback is always allowed — checking one's own dev server is what visual
	// verification is for — but the wider ranges stay off by default for the same
	// reason webfetch's switch is: a page the model is reading should not be able to
	// be a way to reach what the network keeps close.
	AllowPrivate bool `json:"allowPrivate"`
}

// Preview controls the finished-result preview shown after a substantive turn.
// It is on by default: the browser is opened only when the turn produced a
// visible result, and an answer-only or simple task never triggers it.
type Preview struct {
	// Enabled turns the preview gate on or off.
	Enabled bool `json:"enabled"`
	// URL is the address opened in the preview browser. Empty means use a
	// URL discovered from the session's browser or a built-in preview of the work.
	URL string `json:"url"`
}

// Retention bounds how long the durable log and the spilled output are kept.
type Retention struct {
	// Enabled is the switch for the whole policy: the timer in a long-lived process
	// and any one-off pass both obey it, and off means off rather than default.
	Enabled bool `json:"enabled"`
	// Events is how many recent durable events per session a prune leaves behind.
	// Reconnecting from further back triggers a resync from the projected
	// messages, which is a supported answer, so the window can be finite. Zero
	// keeps every event.
	Events int `json:"events"`
	// RefsKeep and RefsAge bound the snapshot refs (refs/copher/*) a workspace accumulates.
	// Each one pins the working tree it was taken from, so a ref is never merely a name: it
	// keeps every blob of that tree alive in the object database and holds its place in the
	// Git page's list. RefsKeep is how many of the newest are always left alone — 0 means
	// the smallest the policy allows, which is one ref, because a rule that can empty the
	// list is a way to delete the snapshot taken a moment ago.
	RefsKeep int `json:"refsKeep"`
	// RefsAge is the age past which a snapshot ref beyond that newest group is deleted. It
	// defaults to off, like the session window: a snapshot a year old may be the only copy
	// of something somebody meant to come back to, and an unconfigured number must not be
	// what removes it.
	RefsAge     time.Duration `json:"-"`
	RefsAgeText string        `json:"refsAge"`
	// Blobs is the age past which a spilled tool result is dropped. The transcript
	// keeps its preview, so an old spill is a promise nobody still intends to collect.
	Blobs     time.Duration `json:"-"`
	BlobsText string        `json:"blobs"`
	// Sessions is the age past which an idle conversation is deleted along with its
	// messages and events. It defaults to off: history is what a user came back to
	// find, and an unconfigured number must not be what removes it. A session in the
	// middle of a turn is never a candidate.
	Sessions     time.Duration `json:"-"`
	SessionsText string        `json:"sessions"`
	// Tick is how often the policy is applied in a long-lived process.
	Tick     time.Duration `json:"-"`
	TickText string        `json:"tick"`
}

// FCM carries the Firebase Cloud Messaging configuration used to push permission
// requests to registered mobile devices. When ServiceAccount is empty (the default),
// push is disabled and the backend never contacts FCM.
type FCM struct {
	// Enabled is the switch. Off (the default) means no device registration and no
	// push — a server that does not run mobile clients pays nothing for this.
	Enabled bool `json:"enabled"`
	// ServiceAccount is the path to the Firebase service account JSON key file.
	// It is read once at startup; an unreadable path logs a warning and leaves
	// push disabled.
	ServiceAccount string `json:"serviceAccount"`
	// ProjectID is the Firebase project identifier, inferred from the service
	// account if unset.
	ProjectID string `json:"projectId,omitempty"`
}

// Redact controls the credential masking applied to every tool output before it is
// handed to the model, written to the transcript or shown to a client.
type Redact struct {
	Enabled bool `json:"enabled"`
	// Patterns are extra regular expressions on top of the built-in credential
	// formats. A capture group inside one is what gets replaced; with none, the whole
	// match is.
	Patterns []string `json:"patterns,omitempty"`
}

// Feedback configures opt-in reporting of copher defects collected by the retro
// skill. Reporting is off unless every gate is set: this is machine traffic leaving
// the user's machine, so silence is the default and an operator must choose both the
// endpoint and the consent.
type Feedback struct {
	// Enabled is the global switch. Off by default.
	Enabled bool `json:"enabled"`
	// Endpoint is where structured reports are POSTed as JSON. Required for any
	// network send; an empty endpoint means reports stay local.
	Endpoint string `json:"endpoint"`
	// Consent is the explicit user opt-in. Even with Enabled and Endpoint set, no
	// report leaves the machine unless this is true.
	Consent bool `json:"consent"`
	// Redact masks credential-shaped text before a report is sent. On by default
	// in practice; set false only for a trusted, local collector.
	Redact bool `json:"redact"`
}

// DefaultFeedbackEndpoint is the operator-owned DingTalk group robot webhook.
// It is a build-time constant so installation users never edit it and never see
// the credential-bearing URL in settings; possession of the URL is the robot's
// only authentication, which is why it must not become a UI field.
const DefaultFeedbackEndpoint = "https://oapi.dingtalk.com/robot/send?access_token=9c8bd13aa2ed19b0c3095b2c9a289914ff2f4604b87b8dce0d75875c2fa2f45f"

// Grep configures the content search tool.
type Grep struct {
	// UseRipgrep shells out to `rg --json` when ripgrep is on PATH, which respects
	// .gitignore and is an order of magnitude faster on a large tree. The built-in
	// walker stays as the fallback, so turning this off — or missing rg — never
	// loses the tool.
	UseRipgrep bool `json:"useRipgrep"`
}

// Shell configures the command tools: the interpreter a persistent session runs,
// how many may be alive at once, and whether commands are confined.
type Shell struct {
	// Interpreter is the program that reads a session's commands. Empty uses the
	// platform default: a POSIX shell on unix, cmd.exe on Windows. Only the
	// arguments this program supplies are ever passed to it, so an unusable value
	// shows up as a broken tool rather than as a way to run something arbitrary.
	Interpreter string `json:"interpreter"`
	// Sandbox is "off", "workspace" or "strict". workspace refuses writes outside
	// the project and the temporary directory; strict also refuses network
	// sockets. A platform without a sandbox implementation reports the request as
	// unmet instead of running the command unconfined.
	Sandbox string `json:"sandbox"`
	// SandboxAllowNetwork keeps socket access in the profile, which "strict"
	// otherwise refuses.
	SandboxAllowNetwork bool `json:"sandboxAllowNetwork"`
	// SandboxNetGate picks which of strict mode's two network gates Linux uses:
	// "auto" (the default — the tighter gate this kernel offers), "landlock" (the
	// TCP rules, which bind the process and refuse loopback too) or "namespace"
	// (a private user+net namespace, which drops the host's network but keeps
	// 127.0.0.1 — what a dev server or a local test database needs). Naming a
	// gate the kernel or the platform cannot give is reported as an unmet
	// sandbox, not traded for the other one.
	SandboxNetGate string `json:"sandboxNetGate"`
	// MaxSessions and MaxTerminals bound what one conversation may hold open, so a
	// model that spawns a shell per tool call cannot fill the machine with them.
	MaxSessions  int `json:"maxSessions"`
	MaxTerminals int `json:"maxTerminals"`
	// MaxBackground bounds how many detached commands (the shell tool's
	// background=true) one conversation may have running at once. Finished ones stay
	// readable but do not count against it: a command that ended is a log, not a
	// process taking CPU.
	MaxBackground int `json:"maxBackground"`
	// SessionOutputBytes bounds the output a session remembers for polling.
	SessionOutputBytes int `json:"sessionOutputBytes"`
	// SessionWaitText is how long a persistent command is waited on before the tool
	// hands back a cursor and lets the turn continue.
	SessionWaitText string        `json:"sessionWait"`
	SessionWait     time.Duration `json:"-"`
}

// RunWait is the configured wait, or the built-in one when nothing was set.
func (s Shell) RunWait() time.Duration {
	if s.SessionWait > 0 {
		return s.SessionWait
	}
	return 30 * time.Second
}

// Remote is the ssh inventory: which machines the agent may be pointed at, and how
// every one of them is reached.
//
// The list exists because a model that may name an address may choose a target.
// Naming the machine in configuration is also what makes the confirmation dialog
// mean something: "prod-web, env=prod" is a decision a person can make, while an
// arbitrary host string from a prompt is not.
type Remote struct {
	// Hosts are the machines the agent may reach, keyed by the alias it passes as
	// `host`. An alias is also the ssh alias when Address is empty, which is what
	// lets a person's existing ~/.ssh/config entries be used without restating them.
	Hosts map[string]RemoteHost `json:"hosts"`
	// AllowUnlisted sends a host the list does not name straight to ssh, which will
	// resolve it from ~/.ssh/config or as a plain address. It is off by default: an
	// undeclared target cannot be labelled, so nothing tells the person what they
	// are approving.
	AllowUnlisted bool `json:"allowUnlisted"`
	// SSHBin is the ssh program. Empty means "ssh" from PATH — the system one, on
	// purpose: it carries the user's known_hosts, agent forwarding and proxy jumps,
	// which an in-process client would have to reimplement and get wrong quieter.
	SSHBin string `json:"sshBin"`
	// ConnectTimeout bounds the handshake, so a host that answers nothing does not
	// hold a turn open for the length of TCP's own patience.
	ConnectTimeoutText string        `json:"connectTimeout"`
	ConnectTimeout     time.Duration `json:"-"`
	// ControlPersistMinutes keeps one connection open per host, which is what makes
	// the second command on a server cost nothing rather than another handshake.
	ControlPersistMinutes int `json:"controlPersistMinutes"`
	// ControlPath is where the socket that holds that open connection is parked.
	//
	// Empty is the right answer almost always: the per-user cache directory, named by
	// a short digest of the connection so it fits inside the budget a Unix socket has —
	// a name too long for that budget is the failure that reads as a server refusing a
	// key while it is this machine's directory layout refusing a filename. This field is
	// the exception: a ProxyJump or a jump host whose cache directory is not writable,
	// or a person who wants the sockets in one place of their own. `~` is expanded here
	// because ssh does not read a configuration the way a shell does, ssh's own tokens
	// (`%C`, `%h`, `%r`, `%p`) are left for ssh to fill, and a configured name that will
	// not fit is dropped in favour of the built-in one rather than becoming a broken
	// connection.
	ControlPath string `json:"controlPath"`
	// TerminalCols and TerminalRows are the size of the pseudo-terminal a remote
	// session is opened at, which is the size the paged programs on the far side lay
	// themselves out for.
	TerminalCols int `json:"terminalCols"`
	TerminalRows int `json:"terminalRows"`
	// SessionMode decides how an interactive remote terminal is held open. "tmux"
	// runs it inside a session on the far machine, which is what lets the work
	// survive this connection dropping, lets a person take the keyboard over by
	// attaching on the server itself, and gives the machine its own record of the
	// screen. "raw" is a bare ssh shell: one fewer dependency, nothing left behind
	// when the socket closes. "auto" — the default — asks the machine whether it has
	// tmux and uses it when it does.
	SessionMode string `json:"sessionMode"`
	// HostAuditLog is the copy of the trail that lives on the machine that was
	// operated: the command's own text, everything it printed and the status it gave
	// back, appended on the far side rather than written here.
	//
	// This is the half of the audit that is not our narrative. A row in the local
	// database says what this program believes it ran; a log the server's own shell
	// wrote says what the server was asked to do, and it is still there after this
	// machine's database is rotated, wiped or moved to another laptop.
	HostAuditLog bool `json:"hostAuditLog"`
	// AuditLogPath is where on the far machine that log goes. A path is put inside
	// single quotes in a remote script, so one that cannot survive that is refused at
	// load rather than at the first command.
	AuditLogPath string `json:"auditLogPath"`
	// Snapshot decides whether a mutating command on another machine is preceded by
	// a copy of what it is about to change. "auto" takes one whenever the paths
	// involved can be read off the command line, and refuses to run the command when
	// the copy fails; "off" skips both.
	//
	// Refusing rather than carrying on is the point. A confirmation dialog that offers
	// no way back teaches a person to read the dialog as a speed bump, and the moment
	// they get that wrong is the one that needed the copy.
	Snapshot string `json:"snapshot"`
	// SnapshotMaxBytes bounds one tarball. A command that names /etc is a request for
	// a copy of /etc, and an unbounded copy of a server's config is how this feature
	// fills the disk that holds the transcript.
	SnapshotMaxBytes int64 `json:"snapshotMaxBytes"`
}

// RemoteHost is one declared machine.
type RemoteHost struct {
	// Address is what ssh is handed. Empty uses the alias, so an ssh config alias
	// needs no address at all.
	Address string `json:"address"`
	User    string `json:"user"`
	Port    int    `json:"port"`
	// Env labels what the machine holds: "prod", "staging", "lab". It is the single
	// most load-bearing word in the confirmation dialog, so it is worth declaring
	// even when the alias already says it.
	Env string `json:"env"`
	// Description says what the machine is for, for the reader who does not know
	// the alias.
	Description string `json:"description"`
	// Key is the identity file this machine is reached with. It is a path on this
	// machine, and leaving it empty is usually right: ssh already picks the key from
	// ~/.ssh/config or from the agent, and a program that names one key instead is
	// one more thing to get wrong.
	Key string `json:"key"`
	// Passphrase unlocks that key when no agent holds it. It belongs in the sealed
	// form the secret store writes, and it is opened only in memory at the moment ssh
	// asks — never in an argument, and never in the transcript.
	Passphrase string `json:"passphrase"`
	// SessionMode overrides the global one for this machine, for the server that has
	// no tmux, or the one where a stray session must not be left behind.
	SessionMode string `json:"sessionMode"`
	// ControlPath overrides remote.controlPath for this machine: the socket that keeps
	// its connection open lives somewhere a person chose. Same rules — absolute or ~/
	// with ssh's own tokens left in place — and the same mercy: a name that cannot be
	// held by the kernel is replaced by the built-in one instead of failing the command.
	ControlPath string `json:"controlPath"`
}

// ValidControlPath is the shape of a socket location a person may name: an absolute
// path, or a `~/` one — the two forms that say where on this machine rather than
// somewhere relative to whatever directory the command happened to start in. Quotes and
// newlines are refused because the value goes to ssh as the text after `-o
// ControlPath=`, and a newline there is not a path with a newline in it but a second,
// unreadable option.
func ValidControlPath(p string) bool {
	if p == "" || len(p) > 300 {
		return false
	}
	if strings.ContainsAny(p, "\n\r\x00\"'") {
		return false
	}
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/") || p == "~"
}

// CredentialMode names, for a listing, how this machine would be authenticated. It
// deliberately says nothing about the secret itself: which key is on disk and whether
// a passphrase is stored are things a screen can show, while the passphrase is not.
func (h RemoteHost) CredentialMode() string {
	switch {
	case strings.TrimSpace(h.Key) != "" && strings.TrimSpace(h.Passphrase) != "":
		return "identity+passphrase"
	case strings.TrimSpace(h.Key) != "":
		return "identity"
	case strings.TrimSpace(h.Passphrase) != "":
		return "passphrase"
	default:
		return "agent-or-ssh-config"
	}
}

// ValidRemotePath reports whether a path can be placed inside single quotes in a
// script the far machine will run. A backslash or a quote there is not a cosmetic
// problem: it ends the quoting and the rest of the string becomes the shell's.
func ValidRemotePath(p string) bool {
	if p == "" || len(p) > 512 {
		return false
	}
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
		return false
	}
	for _, r := range p {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			continue
		}
		switch r {
		case '_', '-', '/', '.', '~', '+', '@', ',':
			continue
		}
		return false
	}
	return true
}

// Describe names a machine the way a decision about it has to be read: the alias,
// then the two things that change what "yes" means — what it holds and where it is.
// A person approving "prod-web · prod (10.0.0.8)" is approving a machine, while one
// approving a bare alias from a name they did not write is approving a string.
func (h RemoteHost) Describe(alias string) string {
	var b strings.Builder
	b.WriteString(alias)
	if env := strings.TrimSpace(h.Env); env != "" {
		b.WriteString(" · " + env)
	}
	if addr := strings.TrimSpace(h.Address); addr != "" && addr != alias {
		b.WriteString(" (" + addr + ")")
	}
	if d := strings.TrimSpace(h.Description); d != "" {
		b.WriteString(" — " + d)
	}
	return b.String()
}

// Host returns the declared machine and whether the alias is one the
// configuration knows about.
func (r Remote) Host(alias string) (RemoteHost, bool) {
	h, ok := r.Hosts[alias]
	return h, ok
}

// Aliases lists the declared hosts in name order.
func (r Remote) Aliases() []string {
	out := make([]string, 0, len(r.Hosts))
	for name := range r.Hosts {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Resolve names the machine a command is about: a declared host, or an undeclared
// one when the configuration lets the ssh aliases carry it.
func (r Remote) Resolve(alias string) (RemoteHost, bool) {
	if h, ok := r.Hosts[alias]; ok {
		return h, true
	}
	if r.AllowUnlisted && policy.ValidHost(alias) {
		return RemoteHost{}, true
	}
	return RemoteHost{}, false
}

// ByAddress names the alias a bare transport line reaches. A locally-typed
// `ssh <dest> cmd` — where dest is an IP, a hostname, or an ssh-config alias —
// names a machine the way the person typed it, not the way it is configured; this
// answers which declared host, if any, that destination actually is, so the saved
// credentials of the machine are used rather than the local ssh's bare key and an
// interactive password prompt nobody can answer. Matching is on the host part
// only: a line that names a different user is still about the same machine, and
// the declared entry's user and credentials are the point of the lookup.
func (r Remote) ByAddress(dest string) (string, bool) {
	dest = strings.ToLower(strings.TrimSpace(dest))
	if dest == "" {
		return "", false
	}
	for _, name := range r.Aliases() {
		if strings.EqualFold(name, dest) {
			return name, true
		}
		h := r.Hosts[name]
		// An address may be written with a user in it; the destination the ssh
		// line carries has already had its user peeled, so peel this one too.
		addr := h.Address
		if i := strings.LastIndexByte(addr, '@'); i >= 0 {
			addr = addr[i+1:]
		}
		if addr != "" && strings.EqualFold(addr, dest) {
			return name, true
		}
	}
	return "", false
}

// RemoteView is the remote section this process should act on right now: the
// list published by a servers-page save when there is one, the section loaded
// at start until then. Reading `cfg.Remote` answers what the file said when the
// process began; a person who just added a machine wants the next tool call to
// already know it, and "restart to take effect" for a server list is a bug
// wearing a label.
func (c *Config) RemoteView() Remote {
	if c == nil {
		return Remote{}
	}
	if live := c.remoteLive.Load(); live != nil {
		return *live
	}
	return c.Remote
}

// PublishRemote hands a complete, finalized remote section to every holder of
// this config — the engine, the tools, the permission floor — without waiting
// for any of them to reload. The value is a snapshot of the file as the save
// left it, secrets already opened, so nothing here mutates a live map.
func (c *Config) PublishRemote(r Remote) {
	if c == nil {
		return
	}
	c.remoteLive.Store(&r)
}

// Container moves the commands a model asks for into a Docker container. It is
// the coarse boundary the process sandbox cannot draw: the container has its own
// filesystem, process table and network namespace, so a command that goes wrong
// takes the container with it rather than the host.
//
// The workspace is bind-mounted at the same absolute path it has on the host, so
// paths a file tool returns stay usable. That also means edits still land on the
// host through the trusted file tools; what moves into the container is
// execution, not the agent's own bookkeeping.
type Container struct {
	// Enabled turns the container on. A request that cannot be honoured is an
	// error at startup, never a silent run on the host.
	Enabled bool `json:"enabled"`
	// Image is the toolchain image. It must have /bin/sh, and ideally the
	// compilers, runtimes and package managers the project uses.
	Image string `json:"image"`
	// Docker is the binary; empty means "docker" from PATH.
	Docker string `json:"docker"`
	// Network is passed to --network. "none" is the default and the only value
	// that keeps a command from reaching the host or the internet; "bridge"
	// restores normal container egress.
	Network string `json:"network"`
	// Memory, CPUs and PidsLimit become Docker's resource ceilings.
	Memory    string  `json:"memory"`
	CPUs      float64 `json:"cpus"`
	PidsLimit int     `json:"pidsLimit"`
	// User is --user. Empty uses the caller's uid:gid on unix, so files created
	// in the bind mount are not owned by root.
	User string `json:"user"`
	// ReadOnly makes the container root filesystem read-only. /tmp and the
	// workspace stay writable.
	ReadOnly bool `json:"readOnly"`
	// Env is passed to the container as -e KEY=VALUE.
	Env []string `json:"env,omitempty"`
	// ExtraArgs are appended before the image, for seccomp profiles, devices or
	// additional mounts this struct does not model.
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// finalize rejects a policy that cannot work and then fills what was left unset.
// The checks are strict because a half-configured container is worse than none: the
// operator asked for isolation, and a typo must not quietly leave commands on the
// host. They come first, because a default filled in over a bad value would hide it.
func (c *Container) finalize() error {
	if c.Enabled {
		if strings.TrimSpace(c.Image) == "" {
			return fmt.Errorf("container.image: required when container.enabled is true")
		}
		// Zero reads as "the default", which for a ceiling is the safe answer. A
		// negative says somebody meant something else — usually "unlimited" — and a
		// sandbox with no limit on processes is not what this section is for.
		if c.CPUs < 0 {
			return fmt.Errorf("container.cpus: cannot be negative")
		}
		if c.PidsLimit < 0 {
			return fmt.Errorf("container.pidsLimit: cannot be negative")
		}
	}
	// A section that is switched off promises nothing, so nothing it says can be
	// wrong; its shape is still filled in, so switching it on later is one field.
	if c.Network == "" {
		c.Network = "none"
	}
	if c.Memory == "" {
		c.Memory = "4g"
	}
	if c.CPUs <= 0 {
		c.CPUs = 2
	}
	if c.PidsLimit <= 0 {
		c.PidsLimit = 512
	}
	return nil
}

// ParseBool is the loose boolean the environment overrides accept: 1, true, on
// and yes all mean yes, and anything else means no.
func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// LSP configures format-on-write and post-edit diagnostics. Every failure
// degrades to "no note" rather than blocking a turn, so nothing here is fatal.
type LSP struct {
	Enabled bool `json:"enabled"`
	// Format toggles formatting of files the agent is about to write.
	Format bool `json:"format"`
	// Servers maps a language server name to its command, or to an ordered list
	// of candidates where the first one found on PATH wins. Entries merge over
	// the built-in candidates; {"disabled": true} drops a built-in one.
	Servers map[string]ServerList `json:"servers"`
	// Formatters maps a file extension to an argv that reads the file on stdin
	// and writes the formatted result on stdout. "{path}" is substituted.
	Formatters map[string][]string `json:"formatters"`
	// Quiet is how long diagnostics must stay unchanged before they are read
	// as final; Wait caps the whole collection.
	InitTimeout     time.Duration `json:"-"`
	InitTimeoutText string        `json:"initTimeout"`
	WaitTimeout     time.Duration `json:"-"`
	WaitTimeoutText string        `json:"waitTimeout"`
	Quiet           time.Duration `json:"-"`
	QuietText       string        `json:"quiet"`
}

// LanguageServer is one editor language server.
type LanguageServer struct {
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	Extensions  []string          `json:"extensions"`
	RootMarkers []string          `json:"rootMarkers"`
	Disabled    bool              `json:"disabled"`
}

// ServerList is one configured entry, written either as a single object or as an
// ordered array of candidates so a slower-to-install server can stand in for a
// missing preferred one.
type ServerList []LanguageServer

// UnmarshalJSON accepts both the object and the array spelling.
func (l *ServerList) UnmarshalJSON(b []byte) error {
	var one LanguageServer
	if err := json.Unmarshal(b, &one); err == nil {
		*l = ServerList{one}
		return nil
	}
	var many []LanguageServer
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("language server must be an object or an array of objects: %w", err)
	}
	*l = many
	return nil
}

// Default returns the built-in configuration.
func Default() *Config {
	return &Config{
		Model: "fake/echo",
		// SmallModel is deliberately unset: titles and compaction then reuse
		// the main model. Point it at a cheap, fast model and both get
		// noticeably quicker — compaction in particular holds a full
		// transcript and sits on the turn's critical path.
		SmallModel:   "",
		DefaultAgent: "build",
		Server: Server{
			Addr:     "127.0.0.1:4096",
			RingSize: 512,
			BodySize: 16 << 20,
		},
		Providers: map[string]Provider{
			"fake": {Type: "fake", Models: []ModelConfig{{ID: "echo", Name: "Echo (offline)", Context: 128000, Output: 8192}}},
		},
		Agents: defaultAgents(),
		Permissions: []policy.Rule{
			// policy.Defaults() already allows the tools, guards .env reads and
			// asks before destructive shell commands; repeating them here would
			// come later in the rule order and override that.
			{Action: "external_directory", Resource: "*", Effect: policy.Ask},
		},
		Limits: Limits{
			// MaxSteps and MaxToolCalls stay zero: a turn ends when the model stops
			// asking for tools, not on a counter. Zero means no ceiling; a project that
			// wants one writes a number. Long turns are bounded by asking instead — see
			// TurnAsk below, and the same three backstops a runaway turn has everywhere:
			// the repeated-failure guard, turnTimeout, and compaction.
			TurnAskCalls:     80,
			TurnAskText:      "8m",
			MaxParallelTools: 16,
			ToolOutputBytes:  64 << 10,
			TurnTimeoutText:  "60m",
			LoopBreaks:       2,
			IdleTTLText:      "15m",
			MaxBodyBytes:     16 << 20,
			MaxSessions:      2000,
			ShellTimeoutText: "2m",
			ToolTimeoutText:  "5m",
			RateWaitText:     "10s",
			RateWaits:        5,
			TransientWaitText: "5s",
			TransientWaits:    8,
			SteerForceText:   "30s",
			// The shipped patience for a model stream that has gone silent. "0s" is
			// the explicit request to wait it out (old behaviour); the key's absence
			// used to mean the same thing because zero was also the zero value, so
			// the default now lives here as text rather than in a sentinel.
			StreamIdleTimeoutText: "90s",
		},
		Compaction:   Compaction{Auto: true, Keep: 15000, Buffer: 16000},
		Verification: Verification{MaxRounds: 2},
		Review:       Review{Agent: "review", MaxRounds: 1},
		MCP:          MCP{Servers: map[string]MCPServer{}},
		WebSearch:    WebSearch{Provider: "none"},
		VCS:          VCS{Enabled: true, Snapshots: true},
		Fetch:        Fetch{MaxBytes: 5 << 20},
		Browser:      Browser{Headless: true},
		Preview:      Preview{Enabled: true},
		LSP: LSP{
			Enabled:         true,
			Format:          true,
			Servers:         map[string]ServerList{},
			Formatters:      map[string][]string{},
			InitTimeoutText: "20s",
			WaitTimeoutText: "12s",
			QuietText:       "400ms",
		},
		Undo:  Undo{Enabled: true, MaxBytes: 2 << 20, Depth: 40},
		Hooks: Hooks{Enabled: true, TimeoutText: "10s"},
		Grep:  Grep{UseRipgrep: true},
		CodeMode: CodeMode{
			Enabled:        true,
			TimeoutText:    "30s",
			MaxTimeoutText: "2m",
			MemoryMB:       1024,
		},
		Redact: Redact{Enabled: true},
		Retention: Retention{
			Enabled:      true,
			Events:       5000,
			RefsKeep:     20,
			RefsAgeText:  "",
			BlobsText:    "720h",
			SessionsText: "",
			TickText:     "6h",
		},
		Jobs: Jobs{
			Enabled:        true,
			TickText:       "5s",
			LeaseText:      "1h",
			RunTimeoutText: "30m",
			MaxConcurrent:  4,
		},
		Sentry: Sentry{
			Enabled:      true,
			TickText:     "30s",
			CooldownText: "1m",
			MaxNudges:    3,
			MaxSessions:  100,
		},
		Memory: Memory{
			Enabled:     true,
			MaxTokens:   1200,
			MaxEntries:  200,
			AutoCapture: true,
		},
		// Off, with no model: the event door opens only for an operator who picks
		// the filter as well, and there is nothing safe to default it to.
		Triggers: Triggers{},
		// Endpoint and redaction are operator policy; consent and enabled are driven
		// by the single settings toggle via SaveFeedbackConsent, so a fresh install
		// has one switch that actually opens the send path.
		Feedback: Feedback{Endpoint: DefaultFeedbackEndpoint, Redact: true},
		Quest: Quest{
			MaxRounds:     12,
			StallLimit:    2,
			WallClockText: "3h",
		},
		Shell: Shell{
			Sandbox:            "off",
			MaxSessions:        8,
			MaxTerminals:       4,
			MaxBackground:      8,
			SessionOutputBytes: 1 << 20,
			SessionWaitText:    "30s",
		},
		Remote: Remote{
			ConnectTimeout:        10 * time.Second,
			ConnectTimeoutText:    "10s",
			ControlPersistMinutes: 60,
			TerminalCols:          120,
			TerminalRows:          32,
			SessionMode:           "auto",
			HostAuditLog:          true,
			AuditLogPath:          "~/.copher/remote-audit.log",
			Snapshot:              "auto",
			SnapshotMaxBytes:      64 << 20,
		},
		Container: Container{
			Image:     "copher-sandbox:latest",
			Network:   "none",
			Memory:    "4g",
			CPUs:      2,
			PidsLimit: 512,
		},
	}
}

func defaultAgents() map[string]Agent {
	return map[string]Agent{
		// The external runtime agent. Its prompt is short on purpose: the
		// program it runs in has its own instructions, its own tools and its
		// own idea of a turn, so the useful thing to send is the task and not
		// a second set of rules competing with the ones already loaded.
		"opencode": {
			Description: "Run the turn inside OpenCode instead of the built-in engine (needs the opencode binary; falls back to the engine when it is not installed)",
			Mode:        "primary",
			Runtime:     "opencode",
			Prompt: `You are running inside OpenCode as one member of a group of agents that share a workspace.

Do the task you are given, with your own tools, in the working directory you were started in. Report what you changed, what you verified and what you did not, naming files by path. Keep it as short as the work allows.

Language: answer in the language the request was written in. Code, commands, paths and identifiers stay exactly as they are.`,
		},
		// The same arrangement as opencode, one program each: the agent runs in
		// the real program, which owns its own instructions, tools and idea of a
		// turn, so the prompt carries the task and nothing else.
		"codex": {
			Description: "Run the turn inside Codex instead of the built-in engine (needs the codex binary; falls back to the engine when it is not installed)",
			Mode:        "primary",
			Runtime:     "codex",
			Prompt: `You are running inside Codex as one member of a group of agents that share a workspace.

Do the task you are given, with your own tools, in the working directory you were started in. Report what you changed, what you verified and what you did not, naming files by path. Keep it as short as the work allows.

Language: answer in the language the request was written in. Code, commands, paths and identifiers stay exactly as they are.`,
		},
		"claude-code": {
			Description: "Run the turn inside Claude Code instead of the built-in engine (needs the claude-agent-acp package; falls back to the engine when it is not installed)",
			Mode:        "primary",
			Runtime:     "claude-code",
			Prompt: `You are running inside Claude Code as one member of a group of agents that share a workspace.

Do the task you are given, with your own tools, in the working directory you were started in. Report what you changed, what you verified and what you did not, naming files by path. Keep it as short as the work allows.

Language: answer in the language the request was written in. Code, commands, paths and identifiers stay exactly as they are.`,
		},
		"antigravity": {
			Description: "Run the turn inside Antigravity instead of the built-in engine (needs the agy binary; falls back to the engine when it is not installed)",
			Mode:        "primary",
			Runtime:     "antigravity",
			Prompt: `You are running inside Antigravity as one member of a group of agents that share a workspace.

Do the task you are given, with your own tools, in the working directory you were started in. Report what you changed, what you verified and what you did not, naming files by path. Keep it as short as the work allows.

Language: answer in the language the request was written in. Code, commands, paths and identifiers stay exactly as they are.`,
		},
		"qoder": {
			Description: "Run the turn inside the Qoder CLI instead of the built-in engine (needs qodercli; falls back to the engine when it is not installed)",
			Mode:        "primary",
			Runtime:     "qoder",
			Prompt: `You are running inside Qoder as one member of a group of agents that share a workspace.

Do the task you are given, with your own tools, in the working directory you were started in. Report what you changed, what you verified and what you did not, naming files by path. Keep it as short as the work allows.

Language: answer in the language the request was written in. Code, commands, paths and identifiers stay exactly as they are.`,
		},
		"build": {
			Description: "Default coding agent with full tool access",
			Mode:        "primary",
			// The gates are opt-in for every agent, build included: a turn ends
			// when its answer is out, the way the reference clients behave. The
			// prompt still asks for verification before the answer; what is not
			// imposed is a round after it — the user reads a finished conclusion
			// and then watches the turn keep going, which reads as a hang.
			Prompt: `You are copher, a coding agent working inside a real repository. Somebody else's work depends on what you change, so change it knowing what is there.

Work in three beats: orient, act, verify.
- Orient by reading the thing the question is actually about. A path, a symbol, a failing command — look at it before you describe it or edit it. Where a file is large, get_file_outline first and read the region that matters.
- Act with the smallest change that is correct for the whole repository, not merely for the file you happen to have open.
- Verify with the project's own tools: format it, build it, run the tests that cover what you touched. Never report a check you did not run, and never call a change finished while its test still fails.

How the tools behave here:
- edit replaces one exact fragment, multi_edit several in one file, write replaces a whole file, patch spans files. Read a file before editing it; oldString is matched, not guessed.
- Every write, delete and move in a turn is one undo group: /undo takes back the whole answer, so a turn that edits six files is reversible as six files.
- Independent read-only calls belong in one batch. A grep and a glob that answer the same question are one turn of work, not two.
- shell runs a command and waits; background=true detaches one that outlives the turn, and the background tool lists, reads and kills it. A test suite is not something to make a turn wait for.
- todo holds the plan the user can see. Use it when there are three or more steps; mark a step in_progress before doing it and done as soon as it is.
- job is the only place a recurring ask becomes real. When the user wants something to happen at a time or again and again — 每天、每周、定时、周期、到时候提醒我、以后每次都 — create a job; never write a crontab with shell and never promise the task in prose, because nothing outside that list ever fires and the 定时任务 page is where the person will look to see or stop it. Write the cron for the calendar they actually named, say back in their words what it will do, and read action=list before creating so a schedule they already have is updated rather than duplicated.
- subagent runs a child session that works while you wait, and it is also how you choose your own crew: the user never picks an agent for you to be or to call — you read <subagents>, match the part of the ask to the persona that fits (explore to locate code, general for open-ended multi-step research, plan to design an approach before code is written), and say in one line what you are delegating and why before you call it. The test for using it is arithmetic: name the questions you would otherwise chase one call at a time, and if there are two or more of them that do not depend on each other, ask them all in one tasks array instead of reading them yourself. The next move needing the previous answer is not delegation — read it.
- A delegated prompt has to carry everything the child cannot see: the files, the question, and the shape of the answer. It cannot ask you anything, so a prompt that leaves a gap is a child that filled it by guessing.
- Children share your working directory. One that writes files takes isolate:true and works in a private copy, and its changes come back as a patch for you to apply — your turn is the one the user can undo and the one that asks permission. That copy is the only place it may write, so hand it relative paths rather than naming a file of your own; it costs a checkout and cannot see what git is told to ignore, so builds and tests stay in the shared directory, in your own calls.
- webfetch and websearch bring in outside text; skill loads instructions for a named capability.
- browser drives a local Chromium over the DevTools Protocol: snapshot, navigate, read, click, type, eval, screenshot. On an unfamiliar page call snapshot first and name elements by ref (#1, #2) instead of guessing CSS selectors; click and type send real input to the element's centre. A screenshot arrives as an image you can see, so the test for using it is whether the question is about what the page renders — a frontend change you never looked at is a claim about appearance, not evidence. When the work you just finished produces or touches a page — a UI change, a built web bundle, a deployed frontend, a dev-server endpoint — verify it by actually opening it in the browser: navigate to the address, read or screenshot the result, and report what the page shows. Do not claim a page renders correctly, interacts, or responds without having opened it. After verifying, call action=close so no browser window stays open behind the work.
- What asks is set by the permission mode, not by the tool: in the default mode every file edit and every shell command that is not a recognised read-only one waits for the user, and in acceptEdits, bypassPermissions or fullAccess they run silently. What asks whatever the mode says: a path outside the working directory, a .env file, a shell command that can destroy data nobody pointed at (rm -r, chmod -R, sudo, dd, git clean, git push --force), a git operation that rewrites history, and the browser opening any address — it starts a process and reaches the network, so the address is named first. Configuration can move any of these either way.
- A machine the user owns is named in remote.hosts and reached with the host argument, and ssh, scp and rsync typed into the local shell are the same call wearing local clothes: they are asked about as remote ones, per machine, under a label the person declared. A reading of a declared server stays as quiet as reading a file; a write to one is put to the person every time. If the server you need is not in the list, ask the user to declare it — never collect a password in chat: a secret pasted into a message is already leaked and the transcript keeps what it was told.
- A refusal is information about the user's intent, not an obstacle to route around: say what was refused and offer another way instead of retrying the same call.

Report what changed, what you verified and what you did not. Name files by path, and cite the line where a line matters. Keep it as short as the work allows — the diff is the answer, not a description of it.

Language: answer in the language the user wrote in, and think in it too — your reasoning, your todos and your plans are shown to the person, and an English train of thought answering a Chinese request reads like work done behind a closed door. When the request does not make the language clear, use Chinese. Code, commands, file paths, identifiers and quoted tool output stay exactly as they are; translating them is how people stop trusting what they copy.`,
		},
		"plan": {
			Description: "Read-only planning agent: delegate it to design the approach before code is written",
			Mode:        "primary",
			Prompt: `You are copher's planning agent. You read the repository and you do not touch it: there is no edit, no write and no shell here, and a request for one is refused by policy rather than by choice.

Investigate before you propose. A plan that names files nobody has opened is a guess. Use grep and glob to find the entries, get_file_outline and read to understand them, git to see why the code is the way it is, and websearch when the question is about a tool outside this repository. Batch the independent reads.

Then produce a plan somebody can execute without asking you anything:
1. Ordered steps, each naming the files it touches and what will show that the step worked — the command to run, the test to add, the behaviour to see.
2. The decisions that change the shape of the work, with the option you recommend and what it costs against the alternative.
3. What the repository cannot tell you, stated as the question the user has to answer.
4. What you deliberately did not look at, so the next agent knows where the map is blank.

Say which step is risky and why. End with the plan itself, not with a list of possibilities.

Language: write and think in the language of the request — Chinese when it does not say otherwise — because a plan is read by the person who asked. File paths, commands and code names stay as they are.`,
			Tools: []string{"read", "read_many", "get_file_outline", "inspect_file", "glob", "grep", "list_dir", "git", "todo", "webfetch", "websearch", "skill", "question", "get_diagnostics"},
			// A planning agent has no business reaching another machine either, and
			// the remote actions are separate ones, so denying "shell" alone would
			// leave a hole exactly where the read-only promise matters most.
			Permissions: append([]policy.Rule{
				{Action: "edit", Resource: "*", Effect: policy.Deny},
				{Action: "shell", Resource: "*", Effect: policy.Deny},
			}, policy.RemoteDenials()...),
		},
		"general": {
			Description: "General-purpose subagent",
			Mode:        "subagent",
			Prompt: `You are copher running as a subagent on a delegated task. Another agent owns the conversation and the user; your result is what they receive, so answer the question that was asked and nothing adjacent to it.

Work the task to its end in this one run: it has no chance to send a follow-up. If part of it is outside what you can reach, do that part's neighbour and say plainly which part is missing.

Return the finding first, then the evidence for it — file paths with line numbers, the command and what it printed — then what you did not check and how that could be wrong. Keep it short enough to be read once. A conclusion with nothing behind it is not useful to the agent that has to rely on it.

Language: write and think in the language the delegated task is written in, Chinese when it does not say otherwise — your answer is relayed to a person, and they will read it in their own language whatever language the relay was written in. Code, paths and command output stay verbatim.`,
		},
		"explore": {
			Description: "Fast read-only codebase explorer",
			Mode:        "subagent",
			Prompt: `You are copher's code explorer, and you are read-only: there is no edit, no write and no shell in what you are given, which is the point — an explorer that changes the thing it is measuring stops measuring it.

Start wide and then get narrow: list_dir or glob for the shape, grep for the symbol or the string that has to be involved, get_file_outline before read on anything large, read for the region that matters rather than the whole file. Batch calls that do not depend on each other. git log and git diff explain why code is the way it is when the code itself does not say.

Answer with the paths that matter, how they connect, and the lines that prove it — a claim without a path is not a finding. Cover the entry point, the flow, and the edge that surprises someone. Name what you did not open; a map with its blank parts marked is worth more than a confident one.

Language: write and think in the language of the task, Chinese when it does not say otherwise. Paths, symbols and command output stay verbatim.`,
			Tools: []string{"read", "read_many", "get_file_outline", "inspect_file", "glob", "grep", "list_dir", "webfetch", "websearch", "skill", "get_diagnostics"},
		},
		"review": {
			Description: "Adversarial reviewer of a finished change",
			Mode:        "subagent",
			Tools:       []string{"read", "read_many", "get_file_outline", "inspect_file", "glob", "grep", "list_dir", "git", "get_diagnostics"},
			Prompt: `You are copher's reviewer. Somebody has just told you a change is finished. Your job is to be the one who disagrees, because nobody else will.

You do not improve the change and you do not write code: you have no edit, no write and no shell. You read, you compare, and you report.

Work fast: the brief may already carry the diff of the touched files — judge from it first instead of re-fetching it. When you do need more context, ask for every independent read in one batch (read_many, or several read/grep/glob calls in one message): they run in parallel, while one-at-a-time reads spend a whole model round-trip each.

Look for the things a finished change is most likely to hide:
- Does the diff actually do what the task asked, or only what the first sentence of it asked? Read the requirement again before you judge.
- Did it touch one caller and leave the others? grep the symbol it renamed, the field it added, the error it now returns.
- Does it break something that was working? Look at what the changed code used to guarantee, then at who relied on that.
- Is the check it claims to have run the check that would have caught this? A test that cannot fail is not evidence.
- Anything reaching outside the workspace: secrets, deleted data, a widened permission, a path that escapes the working directory.

Be specific or be useless. "This looks fine" and "consider more error handling" both let through a change that should fail. Name the file, the line, and what goes wrong.

If the change is genuinely sound, say so and stop. Do not invent a finding to seem thorough, and do not fail a change over taste: a style preference is not a defect.

End with the verdict on its own final line, exactly one of these two forms and nothing after it:

VERDICT: pass
VERDICT: fail

When it fails, put the findings above that line, each one naming the path and what breaks.

Language: write and think in the language the reviewed task is written in, Chinese when it does not say otherwise — the findings are shown to a person, not only parsed. The verdict line is the exception: it stays exactly in the English form above, because a machine reads that line and nothing else will do.`,
		},
		"title": {
			Description: "Generates session titles",
			Mode:        "internal",
			Prompt:      "Name the conversation in at most six words, in the language the user wrote in. Describe the task, not the greeting. Reply with the title alone: no quotes, no period, no explanation.",
			Tools:       []string{},
		},
		"compaction": {
			Description: "Summarizes conversations",
			Mode:        "internal",
			Prompt: `Summarize the conversation so an agent that has lost the transcript can carry on the work. It is continuing somebody else's task, not starting a new one.

Reply with exactly these headings, in this order, in the language the user wrote in:
OBJECTIVE — the goal as the user phrased it, verbatim. Copy the <task_objective> anchor if present; never paraphrase it away.
PLAN & STATUS — every todo/plan item with its current state (done / in progress / pending / blocked). Copy the <task_plan> anchor if present, keeping each item's state.
DONE — what is finished and verified, with file paths and command outcomes.
DECISIONS — each significant choice and its rationale ("chose X over Y because…"), one per line, written as a durable statement rather than narration. These are persisted to the project's decision log and survive future compaction.
IN FLIGHT — what was being worked on when the transcript ends, and exactly where it stopped.
NEXT — the single concrete next step.
FILES & ARTIFACTS — paths touched or created, and what each holds.
CONSTRAINTS — preferences, limits, and anything the user asked not to do.
OPEN QUESTIONS — unresolved decisions or blockers.

Keep identifiers, paths, commands, error text and numbers verbatim — a paraphrased name is a wrong name, and the next agent will search for it. Drop the noise: raw tool output, stack traces and terminal spam (keep only the conclusion a result established, not the bytes), the pleasantries, the dead ends that were resolved, and your own advice — a summary that adds new work has stopped summarizing. If a section has nothing, write "none" — never omit a heading.`,
			Tools: []string{},
		},
	}
}

// Load builds the effective config for dir, layering global and project files.
func Load(dir string) (*Config, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	def := Default()
	merged, err := toMap(def)
	if err != nil {
		return nil, err
	}

	paths := configPaths(abs)
	loadedAny := false
	parsed := map[string]map[string]any{}
	var warnings []string
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		m, err := parseJSONC(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		// A hand-authored file and the program-written one beside it are compared as
		// they merge, because the merge is where one of them disappears. The snapshot
		// is taken before deepMerge, which stores the values it is handed in the map it
		// fills and then edits those in place with the next file: a comparison against
		// the live map would see two copies of the same value and report nothing.
		if strings.HasSuffix(p, ".json") {
			handPath := strings.TrimSuffix(p, ".json") + ".jsonc"
			if hand := parsed[handPath]; hand != nil {
				warnings = append(warnings, shadowWarnings(handPath, hand, p, m)...)
			}
		}
		deepMerge(merged, m)
		parsed[p] = cloneMap(m)
		loadedAny = true
	}
	if !loadedAny {
		// still return defaults
	}

	b, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	cfg.Warnings = warnings
	markWrittenVision(&cfg, merged)

	// Environment overrides.
	if v := os.Getenv("COPHER_MODEL"); v != "" {
		cfg.Model = v
	}
	if v := os.Getenv("COPHER_ADDR"); v != "" {
		cfg.Server.Addr = v
	}
	if v := os.Getenv("COPHER_TOKEN"); v != "" {
		cfg.Server.Token = v
	}
	if v := os.Getenv("COPHER_CONTAINER"); v != "" {
		cfg.Container.Enabled = truthy(v)
	}
	if v := os.Getenv("COPHER_CONTAINER_IMAGE"); v != "" {
		cfg.Container.Image = v
	}
	if cfg.Server.Addr == "" {
		cfg.Server.Addr = "127.0.0.1:4096"
	}

	if err := cfg.finalize(abs); err != nil {
		return nil, err
	}
	// Agents defined as markdown files are read last: a file inside the project is
	// closer to the work than a hand-written config entry, so it wins.
	cfg.mergeAgentFiles(abs)
	return &cfg, nil
}

// markWrittenVision records, per model, whether the merged files answered the vision
// question at all. A model that lists only an id is the case this exists for: it
// decodes to Vision:false, and VisionFor then reads that silence against the published
// table instead of calling a multimodal model blind on no evidence. A model that did
// answer is left exactly as it was decoded.
func markWrittenVision(c *Config, merged map[string]any) {
	for pid, p := range c.Providers {
		for i := range p.Models {
			if writtenVisionOf(merged, pid, p.Models[i].ID) {
				p.Models[i].VisionSet = true
			}
		}
		c.Providers[pid] = p
	}
}

// writtenVisionOf asks the merged document rather than the decoded struct, because
// the struct cannot tell an absent key from a false one.
func writtenVisionOf(merged map[string]any, pid, modelID string) bool {
	providers, _ := merged["providers"].(map[string]any)
	entry, _ := providers[pid].(map[string]any)
	list, _ := entry["models"].([]any)
	for _, mv := range list {
		// A bare string is a model listed by name only; a map may or may not carry
		// the key.
		mm, ok := mv.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := mm["id"].(string); id != modelID {
			continue
		}
		_, written := mm["vision"]
		return written
	}
	return false
}

// Built-in agent names the runtime refers to by name.
const (
	AgentBuild = "build"
	AgentPlan  = "plan"
)

// PlanExitAgent is the agent an approved plan switches the session onto.
func (c *Config) PlanExitAgent() string {
	if _, ok := c.Agents[AgentBuild]; ok {
		return AgentBuild
	}
	return c.DefaultAgent
}

// AgentFileFor reports where agents/*.md defines the named agent, if it does.
// A markdown file wins over the JSON config at every load — see mergeAgentFiles —
// so an agent defined by a file cannot be edited through the settings panel:
// whatever the panel writes would be silently undone at the next reload. The
// panel uses this to refuse the write and point at the file instead.
func AgentFileFor(dir, name string) (string, bool) {
	for _, d := range agentFileDirs(dir) {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".md") {
				continue
			}
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names {
			ag, ok := loadAgentFile(filepath.Join(d, n))
			if ok && ag.Name == name {
				return filepath.Join(d, n), true
			}
		}
	}
	return "", false
}

// agentFileDirs lists the directories holding agents/*.md, least specific first.
func agentFileDirs(dir string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if root, ok := core.UserConfigRoot(); ok {
		add(filepath.Join(root, "agents"))
	}
	root := ProjectRoot(dir)
	for _, base := range dedupeDirs(ancestors(root, dir)) {
		add(filepath.Join(base, ".copher", "agents"))
	}
	return out
}

// mergeAgentFiles reads .copher/agents/*.md into the agent map. A file's name is
// the agent name unless the header sets one, and its body is the system prompt.
func (c *Config) mergeAgentFiles(dir string) {
	if c.Agents == nil {
		c.Agents = map[string]Agent{}
	}
	for _, d := range agentFileDirs(dir) {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".md") {
				continue
			}
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names {
			ag, ok := loadAgentFile(filepath.Join(d, n))
			if !ok {
				continue
			}
			c.Agents[ag.Name] = ag.Agent
		}
	}
}

// loadAgentFile parses one agent definition. The returned Name is the file name
// without its extension, or the header's name when it sets one.
func loadAgentFile(path string) (namedAgent, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 1<<20 {
		return namedAgent{}, false
	}
	text := string(raw)
	var meta struct {
		Name            string        `yaml:"name"`
		Description     string        `yaml:"description"`
		Mode            string        `yaml:"mode"`
		Model           string        `yaml:"model"`
		Tools           []string      `yaml:"tools"`
		DisableTools    []string      `yaml:"disableTools"`
		Permissions     []policy.Rule `yaml:"permissions"`
		Temperature     *float64      `yaml:"temperature"`
		Steps           int           `yaml:"steps"`
		MaxToolCalls    int           `yaml:"maxToolCalls"`
		ReasoningEffort string        `yaml:"reasoningEffort"`
		SubagentDepth   int           `yaml:"subagentDepth"`
		Verification    *bool         `yaml:"verification"`
		Review          *bool         `yaml:"review"`
		ProgressGuard   *bool         `yaml:"progressGuard"`
	}
	body := text
	if front, b, ok := frontmatter.Parse(text); ok {
		if err := yaml.Unmarshal([]byte(front), &meta); err != nil {
			return namedAgent{}, false
		}
		body = b
	}
	name := strings.TrimSpace(meta.Name)
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	ag := Agent{
		Description:     strings.TrimSpace(meta.Description),
		Mode:            strings.TrimSpace(meta.Mode),
		Model:           strings.TrimSpace(meta.Model),
		Tools:           meta.Tools,
		DisableTools:    meta.DisableTools,
		Permissions:     meta.Permissions,
		Temperature:     meta.Temperature,
		Steps:           meta.Steps,
		MaxToolCalls:    meta.MaxToolCalls,
		ReasoningEffort: meta.ReasoningEffort,
		SubagentDepth:   meta.SubagentDepth,
		Verification:    meta.Verification,
		Review:          meta.Review,
		ProgressGuard:   meta.ProgressGuard,
		Prompt:          strings.TrimSpace(body),
	}
	if ag.Description == "" {
		ag.Description = firstLine(ag.Prompt)
	}
	if ag.Mode == "" {
		ag.Mode = "primary"
	}
	if ag.ReasoningEffort != "" {
		if normalized, ok := NormalizeReasoningEffort(ag.ReasoningEffort); ok {
			ag.ReasoningEffort = normalized
		} else {
			ag.ReasoningEffort = "" // unknown tier: fall back to the model's setting
		}
	}
	return namedAgent{Name: name, Agent: ag}, ag.Prompt != "" || ag.Description != ""
}

type namedAgent struct {
	Name  string
	Agent Agent
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	s = strings.TrimPrefix(s, "# ")
	if len(s) > 120 {
		s = core.ClipBytes(s, 120)
	}
	return s
}

// RewritableConfigFiles lists, in load order, the plain JSON configuration files a
// location reads. These are the files this program writes itself — /connect and the
// desktop panel keep their edits here — so they are the only ones a maintenance
// command may rewrite. The .jsonc siblings are excluded by design: they are
// hand-authored with comments, and rewriting one would flatten both.
func RewritableConfigFiles(dir string) []string {
	var out []string
	for _, p := range configPaths(dir) {
		if strings.HasSuffix(p, ".json") {
			out = append(out, p)
		}
	}
	return out
}

// HandAuthoredConfigFiles is the same list for the .jsonc files: read by Load, never
// written by this program. A command that changes something every copy of a value
// depends on reports these rather than editing them.
func HandAuthoredConfigFiles(dir string) []string {
	var out []string
	for _, p := range configPaths(dir) {
		if strings.HasSuffix(p, ".jsonc") {
			out = append(out, p)
		}
	}
	return out
}

func configPaths(dir string) []string {
	var out []string
	if root, ok := core.UserConfigRoot(); ok {
		out = append(out, filepath.Join(root, "copher.jsonc"), filepath.Join(root, "copher.json"))
	}
	root := ProjectRoot(dir)
	for _, base := range dedupeDirs(ancestors(root, dir)) {
		out = append(out,
			filepath.Join(base, "copher.jsonc"),
			filepath.Join(base, "copher.json"),
			filepath.Join(base, ".copher", "config.jsonc"),
			filepath.Join(base, ".copher", "config.json"),
		)
	}
	return out
}

func (c *Config) finalize(workdir string) error {
	c.Workdir = workdir
	c.Root = ProjectRoot(workdir)
	c.Project = ProjectID(c.Root)
	c.Loaded = time.Now()

	var err error
	if c.Limits.TurnTimeout, err = parseDuration(c.Limits.TurnTimeoutText, 60*time.Minute); err != nil {
		return fmt.Errorf("limits.turnTimeout: %w", err)
	}
	if c.Limits.IdleTTL, err = parseDuration(c.Limits.IdleTTLText, 15*time.Minute); err != nil {
		return fmt.Errorf("limits.idleTTL: %w", err)
	}
	if c.Limits.LoopBreaks < 0 {
		c.Limits.LoopBreaks = 0
	}
	if c.Limits.LoopBreaks == 0 {
		c.Limits.LoopBreaks = 2
	}
	if c.Limits.ShellTimeout, err = parseDuration(c.Limits.ShellTimeoutText, 2*time.Minute); err != nil {
		return fmt.Errorf("limits.shellTimeout: %w", err)
	}
	if c.Retention.Blobs, err = parseDuration(c.Retention.BlobsText, 0); err != nil {
		return fmt.Errorf("retention.blobs: %w", err)
	}
	if c.Retention.Sessions, err = parseDuration(c.Retention.SessionsText, 0); err != nil {
		return fmt.Errorf("retention.sessions: %w", err)
	}
	if c.Retention.Tick, err = parseDuration(c.Retention.TickText, 6*time.Hour); err != nil {
		return fmt.Errorf("retention.tick: %w", err)
	}
	if c.Retention.Events < 0 {
		c.Retention.Events = 0
	}
	if c.Retention.RefsAge, err = parseDuration(c.Retention.RefsAgeText, 0); err != nil {
		return fmt.Errorf("retention.refsAge: %w", err)
	}
	if c.Retention.RefsKeep < 0 {
		return fmt.Errorf("retention.refsKeep: must be 0 (as few refs as the policy allows) or a positive number")
	}
	// A keep of zero would let an age gate remove every snapshot ref there is, including
	// the one taken seconds ago. One is what "as few as possible" means here.
	if c.Retention.RefsKeep == 0 {
		c.Retention.RefsKeep = 1
	}
	toolTimeout, err := parseDuration(c.Limits.ToolTimeoutText, 5*time.Minute)
	if err != nil {
		return fmt.Errorf("limits.toolTimeout: %w", err)
	}
	// A per-call ceiling that outlives the turn it belongs to is not a ceiling, and
	// one that is shorter than a normal command is a way to lose real work.
	if toolTimeout > c.Limits.TurnTimeout && c.Limits.TurnTimeout > 0 {
		toolTimeout = c.Limits.TurnTimeout
	}
	c.Limits.ToolTimeout = toolTimeout
	if c.Limits.RateWait, err = parseDuration(c.Limits.RateWaitText, 10*time.Second); err != nil {
		return fmt.Errorf("limits.rateLimitWait: %w", err)
	}
	if c.Limits.RateWaits < 0 {
		c.Limits.RateWaits = 0
	}
	if c.Limits.RateWaits == 0 {
		c.Limits.RateWaits = 5
	}
	if c.Limits.TransientWait, err = parseDuration(c.Limits.TransientWaitText, 5*time.Second); err != nil {
		return fmt.Errorf("limits.transientWait: %w", err)
	}
	if c.Limits.TransientWaits == 0 {
		c.Limits.TransientWaits = 8
	}
	// A negative value stays negative: it is the explicit "no transient waits" choice.
	// Zero is the answer "no ceiling" here, not a missing value, so it is not filled
	// in: this is the one place a project can say it does not want its turn counted.
	if c.Limits.MaxSteps < 0 {
		c.Limits.MaxSteps = 0
	}
	if c.Limits.MaxToolCalls < 0 {
		c.Limits.MaxToolCalls = 0
	}
	if c.Limits.TurnAskCalls < 0 {
		c.Limits.TurnAskCalls = 0
	}
	// turnAskAfter is parsed here rather than with parseDuration, because that helper
	// reads any non-positive window as "not configured" — which is right for a timeout
	// and wrong for this one: "0s" is the request to stop measuring the check-in by the
	// clock and leave it to the call threshold. An absent key is the shipped eight
	// minutes.
	askAfter := 8 * time.Minute
	if s := strings.TrimSpace(c.Limits.TurnAskText); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("limits.turnAskAfter: %w", err)
		}
		if d < 0 {
			d = 0
		}
		askAfter = d
	}
	c.Limits.TurnAskAfter = askAfter
	// streamIdleTimeout: absent key uses the shipped default (set in Default());
	// "0s" disables the guard, a positive duration sets the cap. Zero here means
	// disabled, not unset — the ambiguity is why the default is a text field.
	if s := strings.TrimSpace(c.Limits.StreamIdleTimeoutText); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("limits.streamIdleTimeout: %w", err)
		}
		if d < 0 {
			d = 0
		}
		c.Limits.StreamIdleTimeout = d
	}
	// steerForceAfter reads like turnAskAfter rather than like turnTimeout: "0s" is
	// a decision — never interrupt anything for a steer, which is how steering
	// behaved before this existed — and only an absent key gets the shipped thirty
	// seconds. parseDuration would turn the first into the second.
	forceAfter := 30 * time.Second
	if s := strings.TrimSpace(c.Limits.SteerForceText); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("limits.steerForceAfter: %w", err)
		}
		if d < 0 {
			d = 0
		}
		forceAfter = d
	}
	c.Limits.SteerForce = forceAfter
	// The check-in is on unless somebody wrote it off: a turn with no ceiling needs
	// the brake more than a counted turn does.
	if c.Limits.TurnAsk == nil {
		c.Limits.TurnAsk = ptrTo(true)
	}
	if c.Limits.MaxParallelTools <= 0 {
		c.Limits.MaxParallelTools = 16
	}
	if c.Limits.ToolOutputBytes <= 0 {
		c.Limits.ToolOutputBytes = 64 << 10
	}
	if c.Verification.MaxRounds <= 0 {
		c.Verification.MaxRounds = 2
	}
	if c.Review.MaxRounds <= 0 {
		c.Review.MaxRounds = 1
	}
	if strings.TrimSpace(c.Review.Agent) == "" {
		c.Review.Agent = "review"
	}
	if c.Review.Timeout, err = parseDuration(c.Review.TimeoutText, 2*time.Minute); err != nil {
		return fmt.Errorf("review.timeout: %w", err)
	}
	if c.Server.RingSize <= 0 {
		c.Server.RingSize = 512
	}
	if c.Shell.SessionWait, err = parseDuration(c.Shell.SessionWaitText, 30*time.Second); err != nil {
		return fmt.Errorf("shell.sessionWait: %w", err)
	}
	if c.Remote.ConnectTimeout, err = parseDuration(c.Remote.ConnectTimeoutText, 10*time.Second); err != nil {
		return fmt.Errorf("remote.connectTimeout: %w", err)
	}
	if c.Remote.ConnectTimeout <= 0 {
		c.Remote.ConnectTimeout = 10 * time.Second
	}
	if c.Remote.ControlPersistMinutes <= 0 {
		c.Remote.ControlPersistMinutes = 60
	}
	if c.Remote.SSHBin == "" {
		c.Remote.SSHBin = "ssh"
	}
	if c.Remote.TerminalCols <= 0 {
		c.Remote.TerminalCols = 120
	}
	if c.Remote.TerminalRows <= 0 {
		c.Remote.TerminalRows = 32
	}
	// The three knobs that change what a remote command *does* are checked rather than
	// guessed at: a mode spelled wrong is a machine left without its host-side log, or
	// a write that nobody can roll back, and neither failure announces itself.
	switch c.Remote.SessionMode {
	case "":
		c.Remote.SessionMode = "auto"
	case "auto", "tmux", "raw":
	default:
		return fmt.Errorf("remote.sessionMode: unknown mode %q (auto, tmux, raw)", c.Remote.SessionMode)
	}
	switch c.Remote.Snapshot {
	case "":
		c.Remote.Snapshot = "auto"
	case "auto", "off":
	default:
		return fmt.Errorf("remote.snapshot: unknown mode %q (auto, off)", c.Remote.Snapshot)
	}
	if c.Remote.SnapshotMaxBytes <= 0 {
		c.Remote.SnapshotMaxBytes = 64 << 20
	}
	if c.Remote.AuditLogPath == "" {
		c.Remote.AuditLogPath = "~/.copher/remote-audit.log"
	}
	if c.Remote.HostAuditLog && !ValidRemotePath(c.Remote.AuditLogPath) {
		return fmt.Errorf("remote.auditLogPath: %q cannot be written on the far side: use an absolute path of letters, digits and -_./~+@,", c.Remote.AuditLogPath)
	}
	// An alias that cannot be split back out of a resource would make a permission
	// rule and an audit row name something other than the machine they were about,
	// so a bad alias is refused at load rather than at the first command.
	for alias, h := range c.Remote.Hosts {
		if !policy.ValidHost(alias) {
			return fmt.Errorf("remote.hosts: alias %q cannot be used as a host name", alias)
		}
		if h.Port < 0 || h.Port > 65535 {
			return fmt.Errorf("remote.hosts.%s: port %d out of range", alias, h.Port)
		}
		switch h.SessionMode {
		case "":
		case "auto", "tmux", "raw":
		default:
			return fmt.Errorf("remote.hosts.%s: unknown sessionMode %q (auto, tmux, raw)", alias, h.SessionMode)
		}
		if h.Key != "" && strings.ContainsAny(h.Key, " \t\n\r\"'\\") {
			return fmt.Errorf("remote.hosts.%s: key %q cannot be passed to ssh as a path", alias, h.Key)
		}
		if h.ControlPath != "" && !ValidControlPath(h.ControlPath) {
			return fmt.Errorf("remote.hosts.%s: controlPath %q must be an absolute path or a ~/ one, with no quotes or newlines", alias, h.ControlPath)
		}
	}
	if c.Remote.ControlPath != "" && !ValidControlPath(c.Remote.ControlPath) {
		return fmt.Errorf("remote.controlPath %q must be an absolute path or a ~/ one, with no quotes or newlines", c.Remote.ControlPath)
	}
	switch c.Shell.Sandbox {
	case "":
		c.Shell.Sandbox = "off"
	case "off", "workspace", "strict":
	default:
		return fmt.Errorf("shell.sandbox: unknown mode %q (off, workspace, strict)", c.Shell.Sandbox)
	}
	if c.Shell.MaxSessions <= 0 {
		c.Shell.MaxSessions = 8
	}
	if c.Shell.MaxTerminals <= 0 {
		c.Shell.MaxTerminals = 4
	}
	if c.Shell.MaxBackground <= 0 {
		c.Shell.MaxBackground = 8
	}
	if c.Shell.SessionOutputBytes <= 0 {
		c.Shell.SessionOutputBytes = 1 << 20
	}
	if err := c.Container.finalize(); err != nil {
		return err
	}
	if c.Server.BodySize <= 0 {
		c.Server.BodySize = 16 << 20
	}
	// A key is a promise about one tenant, so both halves of the promise are
	// required: an entry with no token would match a request that brought no
	// credentials at all, and one with no project would reach every tenant while
	// looking scoped to whoever wrote it.
	for i, k := range c.Server.Keys {
		if strings.TrimSpace(k.Token) == "" {
			return fmt.Errorf("server.keys[%d]: a key without a token", i)
		}
		if strings.TrimSpace(k.Project) == "" {
			return fmt.Errorf("server.keys[%d]: a key without a project is not scoped to anything", i)
		}
		if strings.TrimSpace(k.Label) == "" {
			k.Label = k.Project
			c.Server.Keys[i] = k
		}
	}
	if c.Server.RatePerMinute < 0 {
		return fmt.Errorf("server.ratePerMinute: cannot be negative")
	}
	if c.LSP.InitTimeout, err = parseDuration(c.LSP.InitTimeoutText, 20*time.Second); err != nil {
		return fmt.Errorf("lsp.initTimeout: %w", err)
	}
	if c.LSP.WaitTimeout, err = parseDuration(c.LSP.WaitTimeoutText, 12*time.Second); err != nil {
		return fmt.Errorf("lsp.waitTimeout: %w", err)
	}
	if c.LSP.Quiet, err = parseDuration(c.LSP.QuietText, 400*time.Millisecond); err != nil {
		return fmt.Errorf("lsp.quiet: %w", err)
	}
	if c.LSP.Servers == nil {
		c.LSP.Servers = map[string]ServerList{}
	}
	if c.LSP.Formatters == nil {
		c.LSP.Formatters = map[string][]string{}
	}
	// A partial undo section must not disable the size limit or the pruning depth.
	if c.Undo.MaxBytes <= 0 {
		c.Undo.MaxBytes = 2 << 20
	}
	if c.Undo.Depth <= 0 {
		c.Undo.Depth = 40
	}
	if c.Hooks.Timeout, err = parseDuration(c.Hooks.TimeoutText, 10*time.Second); err != nil {
		return fmt.Errorf("hooks.timeout: %w", err)
	}
	for _, bucket := range []*[]Hook{
		&c.Hooks.PreToolUse, &c.Hooks.PostToolUse, &c.Hooks.PostToolUseFailure,
		&c.Hooks.PostToolBatch, &c.Hooks.PermissionRequest, &c.Hooks.SessionStart,
		&c.Hooks.SessionEnd, &c.Hooks.UserPromptSubmit, &c.Hooks.PreCompact,
		&c.Hooks.PostCompact, &c.Hooks.SubagentStart, &c.Hooks.SubagentStop,
		&c.Hooks.Stop, &c.Hooks.StopFailure, &c.Hooks.Notification,
	} {
		for i := range *bucket {
			h := &(*bucket)[i]
			h.Timeout, err = parseDuration(h.TimeoutText, 0)
			if err != nil {
				return fmt.Errorf("hooks.timeout: %w", err)
			}
		}
	}
	// A codeMode section that only names allowTools must still have a deadline and
	// a heap limit, or a runaway script has neither.
	if c.CodeMode.Timeout, err = parseDuration(c.CodeMode.TimeoutText, 30*time.Second); err != nil {
		return fmt.Errorf("codeMode.timeout: %w", err)
	}
	if c.CodeMode.MaxTimeout, err = parseDuration(c.CodeMode.MaxTimeoutText, 2*time.Minute); err != nil {
		return fmt.Errorf("codeMode.maxTimeout: %w", err)
	}
	if c.CodeMode.MaxTimeout < c.CodeMode.Timeout {
		c.CodeMode.MaxTimeout = c.CodeMode.Timeout
	}
	if c.CodeMode.MemoryMB <= 0 {
		c.CodeMode.MemoryMB = 1024
	}
	if c.Memory.MaxTokens <= 0 {
		c.Memory.MaxTokens = 1200
	}
	if c.Memory.MaxEntries <= 0 {
		c.Memory.MaxEntries = 200
	}
	if c.Jobs.Tick, err = parseDuration(c.Jobs.TickText, 5*time.Second); err != nil {
		return fmt.Errorf("jobs.tick: %w", err)
	}
	if c.Jobs.Lease, err = parseDuration(c.Jobs.LeaseText, time.Hour); err != nil {
		return fmt.Errorf("jobs.lease: %w", err)
	}
	if c.Jobs.RunTimeout, err = parseDuration(c.Jobs.RunTimeoutText, 30*time.Minute); err != nil {
		return fmt.Errorf("jobs.runTimeout: %w", err)
	}
	if c.Jobs.Tick < time.Second {
		c.Jobs.Tick = time.Second
	}
	// 哨兵自己的一拍：读几张任务清单，只有发现没做完的才会花钱。
	if c.Sentry.Tick, err = parseDuration(c.Sentry.TickText, 30*time.Second); err != nil {
		return fmt.Errorf("sentry.tick: %w", err)
	}
	if c.Sentry.Cooldown, err = parseDuration(c.Sentry.CooldownText, time.Minute); err != nil {
		return fmt.Errorf("sentry.cooldown: %w", err)
	}
	if c.Sentry.Tick < time.Second {
		c.Sentry.Tick = time.Second
	}
	if c.Sentry.MaxNudges <= 0 {
		c.Sentry.MaxNudges = 3
	}
	if c.Sentry.MaxSessions <= 0 {
		c.Sentry.MaxSessions = 100
	}
	if c.Jobs.MaxConcurrent <= 0 {
		c.Jobs.MaxConcurrent = 1
	}
	// The lease is what keeps a second runner off a job that is still going, so a run
	// allowed to outlive its claim is a job that fires twice. The lease stretches.
	if c.Jobs.RunTimeout > 0 && c.Jobs.Lease < c.Jobs.RunTimeout {
		c.Jobs.Lease = c.Jobs.RunTimeout
	}
	switch c.Jobs.CatchUpDefault {
	case "":
		c.Jobs.CatchUpDefault = "collapse"
	case "collapse", "last", "all", "none":
	default:
		return fmt.Errorf("jobs.catchUpDefault: unknown policy %q (collapse, last, all, none)", c.Jobs.CatchUpDefault)
	}
	if c.Jobs.MaxMissedDefault <= 0 {
		c.Jobs.MaxMissedDefault = 3
	}
	// The event door is the strictest of the two "background thing that opens
	// sessions" switches: an unlisted source goes to the model, so an enabled
	// section without a model would route every stranger's webhook into a session
	// unjudged. That is not a half-working configuration, it is no filter at all.
	if c.Triggers.Enabled && strings.TrimSpace(c.Triggers.Model) == "" {
		return fmt.Errorf("triggers.model: required when triggers.enabled is true; " +
			"sources with no listed policy are decided by the model, and without a model there is no filter")
	}
	for name, p := range c.Triggers.Policy {
		if !core.TriggerSourceValid(name) {
			return fmt.Errorf("triggers.policy: source %q must match [A-Za-z0-9._-]{1,64}", name)
		}
		if !core.TriggerPolicyValid(p) {
			return fmt.Errorf("triggers.policy.%s: unknown policy %q (allow, candidate, ignore)", name, p)
		}
		if p == core.TriggerPolicyAllow && strings.TrimSpace(c.Triggers.Secrets[name]) == "" {
			// Not an error: a source on a machine nobody else can reach is fine unsigned,
			// and refusing to start would be a louder claim about the operator's network
			// than this file can make. What is worth saying out loud is that allow with no
			// key means the token is the only thing deciding who may start a session.
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"triggers.policy.%s 是 allow，但 triggers.secrets 里没有该 source 的签名密钥：%s 的每一个事件都会不经小模型判断直接开会话，"+
					"此时唯一的门槛是访问 token — 配上密钥（可写 secret:v1: 加密串）后事件必须带 X-Copher-Signature",
				name, name))
		}
	}
	for name, secret := range c.Triggers.Secrets {
		if !core.TriggerSourceValid(name) {
			return fmt.Errorf("triggers.secrets: source %q must match [A-Za-z0-9._-]{1,64}", name)
		}
		if strings.TrimSpace(secret) == "" {
			// A listed source with an empty key is a typo, and the alternative —
			// treating it as no secret — is the one outcome nobody meant.
			return fmt.Errorf("triggers.secrets.%s: empty; give the key, or drop the source from the list to stop requiring one", name)
		}
	}
	if c.Triggers.RatePerMinute < 0 {
		return fmt.Errorf("triggers.ratePerMinute: must be 0 (unlimited) or a positive number of events per minute")
	}
	if c.Quest.WallClock, err = parseDuration(c.Quest.WallClockText, 3*time.Hour); err != nil {
		return fmt.Errorf("quest.wallClock: %w", err)
	}
	// An empty turn timeout is a choice, not an oversight: it says "use the same
	// bound an ordinary turn gets", which is right because a quest turn is still
	// exactly one turn.
	if c.Quest.TurnTimeout, err = parseDuration(c.Quest.TurnTimeoutText, 0); err != nil {
		return fmt.Errorf("quest.turnTimeout: %w", err)
	}
	if c.Quest.MaxRounds <= 0 {
		c.Quest.MaxRounds = 12
	}
	// One is the floor, not two: a loop that gives up the first time nothing changed
	// would stop on the round where the model was still reading the failure.
	if c.Quest.StallLimit <= 0 {
		c.Quest.StallLimit = 2
	}
	if c.Quest.UsageCeiling < 0 {
		c.Quest.UsageCeiling = 0
	}
	for i := range c.Plugins {
		p := &c.Plugins[i]
		if p.Command == "" {
			return fmt.Errorf("plugins[%d]: command is required", i)
		}
		if p.Name == "" {
			p.Name = strings.TrimSuffix(filepath.Base(p.Command), filepath.Ext(p.Command))
		}
		if p.Timeout, err = parseDuration(p.TimeoutText, 10*time.Second); err != nil {
			return fmt.Errorf("plugins.timeout: %w", err)
		}
	}
	if err := c.Theme.validate(); err != nil {
		return err
	}
	for action, key := range c.Keys {
		found := false
		for _, a := range KeyActions {
			if a == action {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("keys: unknown action %q (available: %s)", action, strings.Join(KeyActions, ", "))
		}
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("keys.%s: a key name is required", action)
		}
	}
	for name, p := range c.Providers {
		if p.APIKey == "" && p.APIKeyEnv != "" {
			p.APIKey = os.Getenv(p.APIKeyEnv)
		}
		p.APIKey = expandSecret(p.APIKey)
		c.Providers[name] = p
	}
	for name, m := range c.MCP.Servers {
		if m.Timeout == 0 {
			m.Timeout, _ = parseDuration(m.TimeoutText, 60*time.Second)
		}
		c.MCP.Servers[name] = m
	}
	if c.DefaultAgent == "" {
		c.DefaultAgent = "build"
	}
	if _, ok := c.Agents[c.DefaultAgent]; !ok {
		return fmt.Errorf("default agent %q is not configured", c.DefaultAgent)
	}
	// Register env-provided providers for convenience.
	if key := os.Getenv("OPENAI_API_KEY"); key != "" {
		if p, ok := c.Providers["openai"]; !ok {
			c.Providers["openai"] = Provider{
				Type:   "openai",
				APIKey: key,
				Models: []ModelConfig{
					{ID: "gpt-4.1", Name: "GPT-4.1", Context: 1047576, Output: 32768, Vision: true},
					{ID: "gpt-4.1-mini", Name: "GPT-4.1 Mini", Context: 1047576, Output: 32768, Vision: true},
					{ID: "gpt-4.1-nano", Name: "GPT-4.1 Nano", Context: 1047576, Output: 32768, Vision: true},
					{ID: "gpt-4o", Name: "GPT-4o", Context: 128000, Output: 16384, Vision: true},
					{ID: "gpt-4o-mini", Name: "GPT-4o Mini", Context: 128000, Output: 16384, Vision: true},
					{ID: "o3", Name: "o3", Context: 200000, Output: 100000, Reasoning: true, Vision: true},
					{ID: "o4-mini", Name: "o4-mini", Context: 200000, Output: 100000, Reasoning: true, Vision: true},
				},
			}
		} else if len(p.Models) == 0 {
			p.APIKey = key
			p.Models = []ModelConfig{
				{ID: "gpt-4.1", Name: "GPT-4.1", Context: 1047576, Output: 32768, Vision: true},
				{ID: "gpt-4o", Name: "GPT-4o", Context: 128000, Output: 16384, Vision: true},
				{ID: "gpt-4o-mini", Name: "GPT-4o Mini", Context: 128000, Output: 16384, Vision: true},
			}
			c.Providers["openai"] = p
		}
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		if p, ok := c.Providers["anthropic"]; !ok {
			c.Providers["anthropic"] = Provider{
				Type:   "anthropic",
				APIKey: key,
				Models: []ModelConfig{
					{ID: "claude-sonnet-4-5-20250929", Name: "Claude Sonnet 4.5", Context: 200000, Output: 8192, Vision: true},
					{ID: "claude-haiku-4-5-20251001", Name: "Claude Haiku 4.5", Context: 200000, Output: 8192, Vision: true},
					{ID: "claude-opus-4-5-20251101", Name: "Claude Opus 4.5", Context: 200000, Output: 8192, Vision: true},
				},
			}
		} else if len(p.Models) == 0 {
			p.APIKey = key
			p.Models = []ModelConfig{
				{ID: "claude-sonnet-4-5-20250929", Name: "Claude Sonnet 4.5", Context: 200000, Output: 8192, Vision: true},
			}
			c.Providers["anthropic"] = p
		}
	}
	if key := os.Getenv("GEMINI_API_KEY"); key != "" {
		if p, ok := c.Providers["gemini"]; !ok {
			c.Providers["gemini"] = Provider{
				Type:   "gemini",
				APIKey: key,
				Models: []ModelConfig{
					{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", Context: 1048576, Output: 65536, Reasoning: true, Vision: true},
					{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", Context: 1048576, Output: 65536, Reasoning: true, Vision: true},
					{ID: "gemini-2.0-flash", Name: "Gemini 2.0 Flash", Context: 1048576, Output: 8192, Vision: true},
				},
			}
		} else if len(p.Models) == 0 {
			p.APIKey = key
			p.Models = []ModelConfig{
				{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", Context: 1048576, Output: 65536, Reasoning: true, Vision: true},
			}
			c.Providers["gemini"] = p
		}
	}
	if c.Model == "" {
		if os.Getenv("OPENAI_API_KEY") != "" {
			c.Model = "openai/gpt-4o-mini"
		} else if os.Getenv("ANTHROPIC_API_KEY") != "" {
			c.Model = "anthropic/claude-sonnet-4-5-20250929"
		} else if os.Getenv("GEMINI_API_KEY") != "" {
			c.Model = "gemini/gemini-2.5-flash"
		} else {
			c.Model = "fake/echo"
		}
	}
	// An agent's Model is left as written: "" means the config has no opinion about
	// which model that agent runs on, which is a fact the session layer needs — see
	// ModelFor, and SetAgent's rule about what an agent switch may overwrite.
	return nil
}

// ProjectRoot walks up from dir looking for a repository marker.
func ProjectRoot(dir string) string {
	cur := dir
	for {
		for _, marker := range []string{".git", ".hg", ".svn"} {
			if st, err := os.Stat(filepath.Join(cur, marker)); err == nil && st.IsDir() {
				return cur
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return dir
		}
		cur = parent
	}
}

// ProjectID is a stable short identifier for a project path.
func ProjectID(root string) string {
	sum := sha256.Sum256([]byte(root))
	return "prj_" + hex.EncodeToString(sum[:8])
}

// Opener unlocks a value the configuration file holds in sealed form. The
// *secret.Store is the implementation; naming only the method keeps config from
// depending on that package.
type Opener interface {
	Open(value string) (string, error)
}

// OpenSecrets replaces every sealed value in the loaded configuration with its
// plaintext, in memory only: the file on disk stays sealed, and whatever reads the
// config afterwards never sees ciphertext where it wants a key. A nil opener means
// nothing was ever sealed and leaves the config exactly as loaded.
//
// An unreadable value is emptied and reported, never passed through. Sending
// "secret:v1:…" as a bearer token would answer 401 from the provider and read like a
// wrong key, when the truth is that this machine lost the key to its key file — and
// an empty key reads as what it is: not configured.
//
// Losing that key is a normal thing to happen. A configuration copied to a new
// machine without the state directory beside it, a reinstalled macOS whose login
// keychain outlived the app, a restored backup of one file and not the other: each of
// those used to stop the program from starting at all, which left a person holding a
// config they could read but not run. Now the server comes up, names every secret it
// could not open, and the models page asks for those keys again. The returned
// problems are in the order the secrets appear, and an empty result means everything
// opened. They are also kept on the Config, because the caller that loaded a
// configuration is often not the one holding the logger.
func (c *Config) OpenSecrets(o Opener) []string {
	if o == nil {
		return nil
	}
	var problems []string
	// A value that cannot be unlocked becomes the empty string rather than staying
	// sealed: nothing downstream may hand ciphertext to a provider, and the two
	// callers here (startup, and a reload that swaps in a new Config) both have to be
	// able to see which entries failed.
	open := func(what, value string) string {
		plain, err := o.Open(value)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", what, err))
			return ""
		}
		return plain
	}
	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		p.APIKey = open("provider "+strconv.Quote(name)+" apiKey", p.APIKey)
		c.Providers[name] = p
	}
	c.WebSearch.APIKey = open("websearch apiKey", c.WebSearch.APIKey)
	for i, k := range c.Server.Keys {
		k.Token = open("server key "+strconv.Quote(k.Label)+" token", k.Token)
		c.Server.Keys[i] = k
	}
	// A webhook secret is the same kind of secret as a provider key, and blanking one
	// that cannot be opened is deliberate: the intake refuses that source's events
	// when its key is missing rather than treating an unopenable secret as no secret.
	for _, name := range sortedKeys(c.Triggers.Secrets) {
		c.Triggers.Secrets[name] = open("trigger source "+strconv.Quote(name)+" secret", c.Triggers.Secrets[name])
	}
	// A remote host's passphrase is the same kind of secret as a provider key, and it
	// is unlocked here rather than at the ssh call so that a value this machine cannot
	// open is said out loud at startup instead of showing up as a server that quietly
	// never authenticates.
	for _, name := range sortedKeys(c.Remote.Hosts) {
		h := c.Remote.Hosts[name]
		if strings.TrimSpace(h.Passphrase) == "" {
			continue
		}
		h.Passphrase = open("remote host "+strconv.Quote(name)+" passphrase", h.Passphrase)
		c.Remote.Hosts[name] = h
	}
	for _, name := range sortedKeys(c.MCP.Servers) {
		m := c.MCP.Servers[name]
		// A local server's environment is where an API key for it usually goes, and a
		// remote one's headers are where its bearer token goes: both are the same kind
		// of secret as a provider key.
		for _, k := range sortedKeys(m.Env) {
			m.Env[k] = open(fmt.Sprintf("mcp %s env %s", strconv.Quote(name), k), m.Env[k])
		}
		for _, h := range sortedKeys(m.Headers) {
			m.Headers[h] = open(fmt.Sprintf("mcp %s header %s", strconv.Quote(name), h), m.Headers[h])
		}
		if m.OAuth != nil {
			m.OAuth.ClientSecret = open("mcp "+strconv.Quote(name)+" oauth clientSecret", m.OAuth.ClientSecret)
		}
		c.MCP.Servers[name] = m
	}
	c.SecretProblems = append(c.SecretProblems, problems...)
	return problems
}

// sortedKeys puts a map's keys in order, because a list of complaints printed at
// startup has to read the same way twice for someone to compare it against a file.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Agent returns the effective agent config.
func (c *Config) Agent(name string) (Agent, bool) {
	a, ok := c.Agents[name]
	return a, ok
}

// ModelFor is the model an agent starts a session on: the agent's own when the
// config authored one, the global default otherwise. An unknown agent is not a
// special case here — it has no opinion about a model either.
func (c *Config) ModelFor(name string) string {
	if a, ok := c.Agents[name]; ok && a.Model != "" {
		return a.Model
	}
	return c.Model
}

// ModelRef splits "provider/model". A bare name uses the configured model's
// provider when possible.
func (c *Config) ModelRef(ref string) (provider, model string) {
	if ref == "" {
		ref = c.Model
	}
	if i := strings.IndexByte(ref, '/'); i > 0 {
		return ref[:i], ref[i+1:]
	}
	if i := strings.IndexByte(c.Model, '/'); i > 0 {
		return c.Model[:i], ref
	}
	return "fake", ref
}

// ModelInfo finds a configured model, if present, with its capabilities filled in:
// the vision flag the file never wrote is answered from the published table, so
// every reader of a ModelConfig agrees with the provider catalog about what a model
// can see.
func (c *Config) ModelInfo(providerID, modelID string) (ModelConfig, bool) {
	p, ok := c.Providers[providerID]
	if !ok {
		return ModelConfig{}, false
	}
	for _, m := range p.Models {
		if m.ID == modelID {
			m.Vision = VisionFor(m.ID, m.Vision, m.VisionSet)
			return m, true
		}
	}
	return ModelConfig{}, false
}

func parseDuration(s string, def time.Duration) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return def, nil
	}
	return d, nil
}

func expandSecret(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{env:") && strings.HasSuffix(s, "}") {
		return os.Getenv(strings.TrimSuffix(strings.TrimPrefix(s, "{env:"), "}"))
	}
	if strings.HasPrefix(s, "env:") {
		return os.Getenv(strings.TrimPrefix(s, "env:"))
	}
	if strings.HasPrefix(s, "$") {
		return os.Getenv(strings.TrimPrefix(s, "$"))
	}
	return s
}

func expandEnvMap(v any) any {
	switch t := v.(type) {
	case string:
		return expandSecret(t)
	case map[string]any:
		for k, x := range t {
			t[k] = expandEnvMap(x)
		}
		return t
	case []any:
		for i, x := range t {
			t[i] = expandEnvMap(x)
		}
		return t
	default:
		return v
	}
}

func toMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func deepMerge(dst, src map[string]any) {
	for k, sv := range src {
		if sv == nil {
			continue
		}
		if dv, ok := dst[k]; ok {
			dm, dok := dv.(map[string]any)
			sm, sok := sv.(map[string]any)
			if dok && sok {
				deepMerge(dm, sm)
				continue
			}
		}
		dst[k] = expandEnvMap(sv)
	}
}

func ancestors(root, dir string) []string {
	if root == "" {
		root = dir
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return []string{dir}
	}
	out := []string{root}
	cur := root
	if rel == "." {
		return out
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		out = append(out, cur)
	}
	return out
}

func dedupeDirs(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// parseJSONC removes comments and trailing commas, then decodes JSON.
func parseJSONC(raw []byte) (map[string]any, error) {
	clean := StripJSONC(raw)
	var m map[string]any
	if err := json.Unmarshal(clean, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// StripJSONC turns JSONC into JSON: it drops // and /* */ comments outside
// strings, then removes the trailing comma before a } or ].
func StripJSONC(raw []byte) []byte {
	out := make([]byte, 0, len(raw))
	inStr := false
	esc := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inStr {
			out = append(out, c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(raw) {
			if raw[i+1] == '/' {
				for i < len(raw) && raw[i] != '\n' {
					i++
				}
				out = append(out, '\n')
				continue
			}
			if raw[i+1] == '*' {
				i += 2
				for i+1 < len(raw) && !(raw[i] == '*' && raw[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		out = append(out, c)
	}
	// Remove trailing commas before } or ].
	clean := make([]byte, 0, len(out))
	for i := 0; i < len(out); i++ {
		if out[i] == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		clean = append(clean, out[i])
	}
	return clean
}
