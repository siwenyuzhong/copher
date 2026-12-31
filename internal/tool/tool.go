// Package tool implements the built-in tool catalog.
package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"copher/internal/blob"
	"copher/internal/codemode"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/lsp"
	"copher/internal/provider"
	"copher/internal/sandbox"
	"copher/internal/shell"
	"copher/internal/workflow"
)

// MCPResources is the slice of MCP capability a tool needs to read remote
// resources. It is an interface rather than a *mcp.Manager because the mcp
// package already depends on tool; defining the surface here keeps that
// one-way and lets the engine inject the real manager without a cycle.
type MCPResources interface {
	AllResources(ctx context.Context) map[string][]MCPResourceInfo
	ReadResource(ctx context.Context, server, uri string) (text string, blob []byte, mimeType string, err error)
}

// MCPResourceInfo is one readable resource a connected MCP server offers.
type MCPResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// Env is the execution environment handed to every tool.
type Env struct {
	SessionID string
	Workdir   string
	Root      string
	Config    *config.Config
	Ask       func(ctx context.Context, check core.PermissionCheck) (core.Decision, error)
	AskForm   func(ctx context.Context, f *core.Form) (map[string]any, error)
	Spawn     func(ctx context.Context, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error)
	SpawnAll  func(ctx context.Context, tasks []core.SubagentTask, opts core.SpawnOptions) ([]core.SpawnOutcome, error)
	// CallID is the parent's tool call being executed, which tags the progress a
	// subagent streams back. The engine copies Env per call to fill it.
	CallID string
	Notify func(typ string, data any)
	// BackgroundDone runs once when a detached command or background wait has
	// stopped being running — finished, failed, timed out or killed. The notice a
	// person sees is already filed by then; this hook is what lets the host turn
	// "it ended" into the next turn that reads the output and reports a conclusion.
	// nil leaves the notice as the only thing that happens.
	BackgroundDone func(info shell.BackgroundInfo)
	LoadSkill      func(name string) (string, bool)
	// Tasks is the session todo list store, nil when the session cannot persist one.
	Tasks TaskStore
	// Jobs is the schedule a turn can add work to. nil when the runtime has no
	// scheduler.
	Jobs JobStore
	// Memory is the durable note store that outlives this session. nil when the
	// runtime has nowhere to keep notes, which the memory tool reports.
	Memory MemoryStore
	// ProjectID is the tenant a note belongs to. It is the project the session was
	// started in, not the working directory at the moment of the call.
	ProjectID string
	// Workflows is the store of named recipes. nil means the session can run a file
	// but cannot list, import or remember one.
	Workflows WorkflowStore
	// RunWorkflow executes a recipe in this session's environment: agent steps spawn
	// children of this conversation, shell steps run as the user. nil means no
	// workflow can run here.
	RunWorkflow func(ctx context.Context, spec *workflow.Spec) workflow.Run
	// Agent, Mode and Model are this session's own run settings. A tool that creates
	// something which outlives the turn has to stamp them from the conversation the
	// person is in: the config default is another machine's answer, and a job that
	// inherits it silently runs on a model nobody chose.
	Agent string
	Mode  string
	Model string
	// Spill saves text that is too long for the model to read and returns the path
	// it landed on, or "" when it could not write. Every truncation goes through
	// it, so no tool invents its own wording for the bytes it dropped.
	Spill func(s string) string
	// SpillFile is Spill for bytes that were never held in memory: a command that
	// outgrew its preview still has everything on the file it was written to, and
	// only that file can be offered back to the model. "" when it could not write.
	SpillFile func(path string) string
	// Snapshots holds the copies taken of what a remote write was about to change. It
	// is a store of its own rather than the spill store because the two have different
	// lifetimes: a spilled tool result is dead once the transcript has scrolled past
	// it, and a snapshot is the only way back to the state before a command ran.
	// nil when this runtime has nowhere to put one, which is reported as such rather
	// than silently skipping the copy.
	Snapshots *blob.Store
	// Shells and Terminals hold the command shells and pseudo-terminals that outlive
	// a turn. They are nil when the runtime has no place to keep them.
	Shells    *shell.Sessions
	Terminals *shell.Terminals
	// Background holds the detached commands the shell tool started with
	// background=true. Without it a background command is a process the model can
	// neither read nor stop, so the tool says so instead of firing it into the dark.
	Background *shell.Backgrounds
	// Subagents holds the background children the subagent tool started, so their
	// results can be waited for and read instead of only arriving as a notice. nil
	// falls back to notice-only delivery.
	Subagents *SubagentRuns
	// LSP is the language-server manager. It is nil when the runtime has none, and
	// every question then answers with that instead of pretending the code has no
	// symbols.
	LSP *lsp.Manager
	// MCP is the MCP resource surface. nil means no MCP servers are configured
	// or connected, and the MCP tools report that instead of pretending to work.
	MCP MCPResources
	// Providers is the model catalog. nil means no providers are configured, and
	// the models tool reports that rather than returning an empty list.
	Providers *provider.Registry
	// Save records a durable event on the session bus. Anything the client has to
	// see again after a reload uses this instead of Notify.
	Save func(typ string, data any)
	// Format runs the language-server/formatter chain over bytes that are about
	// to land on disk. It returns the content to write plus a note for the tool
	// output; a formatter that rejects the buffer keeps the original bytes and
	// the reason comes back as the note.
	Format func(ctx context.Context, path string, content []byte) ([]byte, string)
	// Run executes another tool by name through the full gate: validation, the
	// PreToolUse hook, the permission layer and the undo journal. Code Mode scripts
	// call tools through it, which is what keeps a script from being a wider door
	// than the turn that started it.
	Run func(ctx context.Context, name string, input json.RawMessage) (Result, error)
	// Allowed lists the tools the current agent and mode may run. It is what the
	// script is offered, so a plan session cannot be talked into writing files by a
	// JavaScript loop.
	Allowed func() []Tool
	// Sandbox is the container manager. nil, or disabled, means every command runs
	// on the host as it always has. It is a manager rather than a machine because
	// the container a session needs depends on where the command is to stand, and
	// that is only known when the tool runs.
	Sandbox *sandbox.Manager
	// SteerWake is the running turn's ear for user steering, nil when the host has
	// nothing to interrupt. Each steer closes the channel a previous call returned
	// and hands out a fresh one, so a watcher that wants to keep listening must
	// call it again after every wake — which is also why a wake a tool missed while
	// it was dispatching cannot fire the next call out of turn.
	SteerWake func() <-chan struct{}
	// SteerForceNow is the 「立即」 door: a channel closed while the user has asked
	// the running turn to adopt its waiting steers at once, nil when the host has
	// no such door. A held call's watchdog cuts on it without waiting out the
	// force window. Unlike SteerWake it stays closed until the steers are taken.
	SteerForceNow func() <-chan struct{}
	// SteerWaiting says whether a prompt handed to the running turn is still
	// unread, and since when. SteerWake alone cannot say: the channel names the
	// arrival, not the wait, and a steer that arrived before this call started
	// has already closed the generation this call would be handed. A tool that
	// holds steering needs both, because at some point holding stops being
	// patience and becomes ignoring.
	SteerWaiting func() (time.Time, bool)
	// SteerForced announces to the session that this step's work was cut short
	// because it would not read the interjection. Only the turn knows the
	// difference between a call that finished and a call that was ended to make
	// room for a message, and the interface has to say which happened. It is nil
	// where there is no turn to announce to.
	SteerForced func()
}

// Result is a tool execution result.
type Result struct {
	Output string
	Data   map[string]any
}

// AuditArtifact is the key a tool uses in Data to say what its call did, once the
// permission layer has already said whether it was allowed to. The engine reads it and
// completes the trail row the gate wrote.
//
// It travels this way rather than through a hook on Env because the engine already
// holds the one fact the row is keyed by — which call it is finishing — so a tool
// cannot stamp its outcome onto somebody else's entry, and a tool with nothing to
// report says nothing instead of being asked to.
const AuditArtifact = "copher:audit"

// AuditOf reads that key. A tool that ran nothing worth reporting leaves it out, and
// the row keeps the decision as the whole of what is known.
func AuditOf(data map[string]any) (core.AuditOutcome, bool) {
	switch o := data[AuditArtifact].(type) {
	case core.AuditOutcome:
		return o, true
	case *core.AuditOutcome:
		if o == nil {
			return core.AuditOutcome{}, false
		}
		return *o, true
	}
	return core.AuditOutcome{}, false
}

// exitCode is the pointer an audit row wants: a status that never came back is not
// the same statement as a status of zero, and the column keeps them apart.
func exitCode(code int, reported bool) *int {
	if !reported {
		return nil
	}
	return &code
}

// TerminalArtifact is the key a tool uses in Data to name the live session its call
// moved bytes on, or looked at. A terminal is not a string: the output the model reads
// is a projection of a screen, and the screen itself is on the page a person watches.
// The engine reads this key and puts the pointer on the tool part, which is how a turn
// that worked on a server leaves behind the tab and the byte range to go and see it.
const TerminalArtifact = "copher:terminal"

// TerminalOf reads that key. A call that touched no live session leaves it out, and a
// local command with its own stdout has nothing worth pointing at.
func TerminalOf(data map[string]any) (*core.TerminalRef, bool) {
	switch r := data[TerminalArtifact].(type) {
	case core.TerminalRef:
		return &r, true
	case *core.TerminalRef:
		if r == nil {
			return nil, false
		}
		return r, true
	}
	return nil, false
}

// SubagentArtifact is the key a subagent call uses in Data to name the child
// sessions it opened. A session id is not useful to the model — the child's text is
// already in the output — but it is what a person needs to open the child's own
// transcript, so the engine copies it onto the durable tool part rather than
// leaving it in the live-only feed that a restart throws away.
const SubagentArtifact = "copher:subagents"

// SubagentOf reads the child-session pointers from a tool result. A value may be
// one core.SubagentRef or a slice; unknown shapes are ignored, so a caller that
// puts something else under the key cannot smuggle a bad pointer onto a card.
func SubagentOf(data map[string]any) []core.SubagentRef {
	switch v := data[SubagentArtifact].(type) {
	case core.SubagentRef:
		return []core.SubagentRef{v}
	case *core.SubagentRef:
		if v != nil {
			return []core.SubagentRef{*v}
		}
	case []core.SubagentRef:
		return v
	}
	return nil
}

// ImageArtifact is the key a tool uses in Data to name picture files the model is
// meant to look at. Tool output is a string and a tool answer is sent to a provider as
// text, so this is the only way a screenshot or a returned image can reach the model
// that asked for it: the engine reads the key and attaches the files to a message.
const ImageArtifact = "copher:image"

// ImagesOf reads that key, accepting one path or a list, so a tool with a single
// picture and a tool with a page of them write the same field.
func ImagesOf(data map[string]any) []string {
	if len(data) == 0 {
		return nil
	}
	switch v := data[ImageArtifact].(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []string{v}
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		var out []string
		for _, s := range v {
			if strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Tool is one model-callable capability.
type Tool interface {
	Name() string
	Description() string
	Schema() json.RawMessage
	Mutating() bool
	// Authorize returns the permission action and resources for this call.
	Authorize(input json.RawMessage) (action string, resources []string, err error)
	Execute(ctx context.Context, env *Env, input json.RawMessage) (Result, error)
}

// Executer is implemented by a tool that can run a program, or hand the call to
// something that can. Mutating is not the test: a persistent shell that only
// polls changes nothing by itself and can still delete the workspace, and a
// subagent runs the whole catalog behind it. A front door with no human on the
// other end needs both answers, not one.
type Executer interface{ Executes() bool }

// CanExecute reports how far a tool reaches.
func CanExecute(t Tool) bool {
	e, ok := t.(Executer)
	return ok && e.Executes()
}

// Proxied is implemented by a tool that forwards to somebody else's schema: an MCP
// server or a plugin. The properties it advertises are that upstream's own
// self-description, so a field missing from the list is not proof the call is
// wrong, and refusing it would break a server that genuinely accepts it.
type Proxied interface{ Proxied() bool }

// IsProxied reports whether the advertised argument schema belongs upstream.
func IsProxied(t Tool) bool {
	p, ok := t.(Proxied)
	return ok && p.Proxied()
}

// Origin is implemented by a tool whose bytes were written somewhere else. The label
// names that place — the search engine, the MCP server, the plugin — and it is the
// difference between a page that says "run this" and a repository file that says it:
// only the first arrives from a place the session has no reason to trust.
//
// Reads, greps and shells are not tagged. Their content is untrusted in the same
// abstract sense, but wrapping every source file would spend a third of the context
// window on markup, and the workspace is the thing the user asked to work on.
type Origin interface{ Origin() string }

// OriginOf returns where a tool's output came from, or "" for a tool that speaks for
// this workspace.
func OriginOf(t Tool) string {
	o, ok := t.(Origin)
	if !ok {
		return ""
	}
	return strings.TrimSpace(o.Origin())
}

// Untimed is implemented by a tool whose call is a wait rather than a piece of work:
// asking a person, or running a child session with its own budget. Bounding those with
// the per-tool ceiling would refuse the only thing that can make them finish, so they
// answer to the turn timeout instead.
type Untimed interface{ Untimed() bool }

// IsUntimed reports whether a call is allowed to take as long as it needs to.
func IsUntimed(t Tool) bool {
	u, ok := t.(Untimed)
	return ok && u.Untimed()
}

// Steerable is implemented by a tool whose in-flight call reacts to a steer,
// and the value it returns is how much. "soft" interrupts the work without
// ending the call: a running command receives SIGINT, the way ctrl-C would, and
// the model still reads whatever the program chose to print before stopping.
// "cancel" ends the call outright, because a page still being fetched or a
// question nobody is about to answer has no partial result worth waiting for.
// Anything else — an explicit "hold" or no method at all — holds: the steer
// waits for the step boundary, exactly as steering worked before it reached the
// tools. A subagent is a hold by that rule and by intent: a minute of a child's
// thinking cancelled to obey an interjection costs more than the interjection
// waits, and the child's own turn will read the steer at its next boundary.
// The value is a string and not a bool pair because the modes are the
// vocabulary a reader should see in the tool's source: no mode is a future
// mode's alias.
type Steerable interface{ Steerable() string }

const (
	SteerSoft   = "soft"
	SteerCancel = "cancel"
	SteerHold   = "hold"
)

// SteerModeOf reports what a steer should do to this tool's running call.
func SteerModeOf(t Tool) string {
	s, ok := t.(Steerable)
	if !ok {
		return SteerHold
	}
	switch m := s.Steerable(); m {
	case SteerSoft, SteerCancel:
		return m
	}
	return SteerHold
}

// Registry holds the available tools.
type Registry struct {
	mu       sync.RWMutex
	tools    map[string]Tool
	order    []string
	watchers []func()
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{tools: map[string]Tool{}}
}

// Add registers a tool, replacing an existing one with the same name.
func (r *Registry) Add(t Tool) {
	r.mu.Lock()
	if _, exists := r.tools[t.Name()]; !exists {
		r.order = append(r.order, t.Name())
	}
	r.tools[t.Name()] = t
	watchers := r.watchers
	r.mu.Unlock()
	// Watchers run outside the lock: a watcher that reads the registry back would
	// otherwise deadlock on itself.
	for _, fn := range watchers {
		fn()
	}
}

// OnChange registers a callback fired whenever the tool set changes. The MCP
// server uses it to push list_changed, so a client re-reads the list instead of
// calling a tool that has since appeared or vanished.
func (r *Registry) OnChange(fn func()) {
	r.mu.Lock()
	r.watchers = append(r.watchers, fn)
	r.mu.Unlock()
}

// Get returns a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// ReplacePrefix swaps every tool whose name starts with prefix for set. Names
// that are gone are removed, so a server that drops a tool cannot keep offering
// it. Order is kept for everything outside the prefix.
func (r *Registry) ReplacePrefix(prefix string, set []Tool) {
	r.mu.Lock()
	next := map[string]bool{}
	for _, t := range set {
		next[t.Name()] = true
	}
	for name := range r.tools {
		if strings.HasPrefix(name, prefix) && !next[name] {
			delete(r.tools, name)
		}
	}
	order := make([]string, 0, len(r.order)+len(set))
	seen := map[string]bool{}
	for _, name := range r.order {
		if seen[name] {
			continue
		}
		if strings.HasPrefix(name, prefix) && !next[name] {
			continue
		}
		seen[name] = true
		order = append(order, name)
	}
	for _, t := range set {
		if seen[t.Name()] {
			continue
		}
		seen[t.Name()] = true
		order = append(order, t.Name())
	}
	r.order = order
	for _, t := range set {
		r.tools[t.Name()] = t
	}
	watchers := r.watchers
	r.mu.Unlock()
	for _, fn := range watchers {
		fn()
	}
}

// List returns tools in registration order, filtered by allow/deny names.
func (r *Registry) List(allow, deny []string) []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	allowSet := toSet(allow)
	denySet := toSet(deny)
	var out []Tool
	for _, name := range r.order {
		if len(allowSet) > 0 && !allowSet[name] {
			continue
		}
		if denySet[name] {
			continue
		}
		out = append(out, r.tools[name])
	}
	return out
}

// Names returns registered tool names.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

func toSet(in []string) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	m := make(map[string]bool, len(in))
	for _, s := range in {
		m[s] = true
	}
	return m
}

// Catalog builds the standard tool set. cfg may be nil, which is the shape a test
// or an embedding that has no configuration wants: everything then depends on
// what is installed here, as it has always been.
func Catalog(cfg *config.Config) *Registry {
	r := NewRegistry()
	r.Add(Read{})
	r.Add(Glob{})
	r.Add(Grep{})
	r.Add(ListDir{})
	r.Add(ReadMany{})
	r.Add(GetFileOutline{})
	// The reader for files whose bytes are not text. It is offered whether or not
	// this machine has a PDF renderer: the half of it that pulls a document's own
	// text out needs nothing, and a model that cannot see a picture still learns
	// that plainly instead of guessing from a file name.
	r.Add(InspectFile{})
	r.Add(Edit{})
	r.Add(Write{})
	r.Add(Patch{})
	r.Add(MultiEdit{})
	r.Add(DeleteFile{})
	r.Add(MoveFile{})
	r.Add(Git{})
	r.Add(Todo{})
	r.Add(Job{})
	r.Add(Memory{})
	r.Add(Workflow{})
	r.Add(Shell{})
	r.Add(ShellSession{})
	r.Add(Terminal{})
	r.Add(Background{})
	r.Add(Lsp{})
	r.Add(LspRename{})
	r.Add(GetDiagnostics{})
	r.Add(Webfetch{})
	r.Add(Websearch{})
	r.Add(Question{})
	r.Add(Skill{})
	r.Add(Subagent{})
	// MCP resource tools are always registered; they report "not configured"
	// at call time when no servers are connected. This keeps the model's
	// tool list stable across configuration changes.
	r.Add(ListMCPResources{})
	r.Add(ReadMCPResource{})
	r.Add(Models{})
	r.Add(CurrTime{})
	r.Add(Sleep{})
	r.Add(Worktree{})
	// Code Mode needs an interpreter. Offering the tool when node is missing would
	// hand the model a door that only ever answers "not installed" — unless the
	// configuration moved execution into a container, where the image is the thing
	// that has node and the host having none is beside the point.
	if _, ok := codemode.Available(); ok || (cfg != nil && cfg.Container.Enabled) {
		r.Add(Execute{})
	}
	// A browser the machine does not have would answer every call the same way, so
	// the tool appears only when a Chromium-family binary was found.
	if BrowserAvailable(cfg) {
		r.Add(Browser{})
	}
	// The ego-lite verification browser is a separate tool: it drives ego-lite's
	// own browser through its CLI rather than the nearest installed Chromium, so it
	// is offered only when that CLI is present.
	if EgoBrowserAvailable(cfg) {
		r.Add(EgoBrowser{})
	}
	return r
}

func resolve(env *Env, p string) (string, error) {
	if p == "" {
		return env.Workdir, nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(env.Workdir, p)
	}
	return filepath.Clean(p), nil
}

func relPath(env *Env, p string) string {
	if r, err := filepath.Rel(env.Workdir, p); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return p
}

func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// checkExternal asks for an external_directory decision when p (or a symlink
// on its path) leaves the workspace. A nil Ask hook keeps direct library use
// permissive; the runtime always wires Ask.
func checkExternal(ctx context.Context, env *Env, p string) error {
	if env.Ask == nil || p == "" {
		return nil
	}
	roots := make([]string, 0, 4)
	seen := map[string]bool{}
	addRoot := func(root string) {
		if root == "" {
			return
		}
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
		}
		root = filepath.Clean(root)
		if !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
		// macOS /var is a symlink to /private/var; compare resolved roots too.
		if real, err := filepath.EvalSymlinks(root); err == nil {
			real = filepath.Clean(real)
			if !seen[real] {
				seen[real] = true
				roots = append(roots, real)
			}
		}
	}
	addRoot(env.Root)
	addRoot(env.Workdir)
	inside := func(path string) bool {
		for _, root := range roots {
			if within(root, path) {
				return true
			}
		}
		return false
	}

	lexical := inside(p)
	resolved := ""
	if real, err := filepath.EvalSymlinks(p); err == nil {
		resolved = real
	} else if real, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		resolved = filepath.Join(real, filepath.Base(p))
	}
	if lexical {
		if resolved == "" || inside(resolved) {
			return nil
		}
	} else if resolved != "" && inside(resolved) {
		return nil
	}

	d, err := env.Ask(ctx, core.PermissionCheck{
		Action:    "external_directory",
		Resources: []string{p},
		Title:     "access outside workspace",
		CallID:    env.CallID,
	})
	if err != nil {
		return err
	}
	if d == core.DecisionReject {
		return fmt.Errorf("access outside workspace was rejected")
	}
	return nil
}

func decode(input json.RawMessage, v any) error {
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	if err := json.Unmarshal(input, v); err != nil {
		return fmt.Errorf("invalid tool input: %w", err)
	}
	return nil
}

func clamp(env *Env, s string, max int) string {
	var spill func(string) string
	if env != nil {
		spill = env.Spill
	}
	return Truncate(s, max, spill)
}

// sandbox builds the confinement profile this configuration asks for, or nil when
// it asks for none. The profile is built here rather than in config because the
// profile belongs to the shell package and config must not depend on it.
//
// A session whose commands run in a container gets nil from here even when
// shell.sandbox names a mode. The two are alternatives, not layers: the process
// profile would be applied to the docker client on this side, where it blocks the
// unix socket the daemon is reached through, and inside the container the boundary
// that matters is the one the container draws.
func (env *Env) sandbox() *shell.Sandbox {
	if env == nil || env.Config == nil || env.inContainer() {
		return nil
	}
	switch mode := env.Config.Shell.Sandbox; mode {
	case "", "off":
		return nil
	default:
		return shell.NewSandbox(mode, env.Root, env.Config.Shell.SandboxAllowNetwork).
			WithNetGate(env.Config.Shell.SandboxNetGate)
	}
}

// inContainer is whether this session's commands belong in a container.
func (env *Env) inContainer() bool {
	return env != nil && env.Sandbox.Enabled()
}

// containerMachine is the machine this session's commands run in, checked against
// the directory a command is to stand in. It is nil when commands stay on the
// host — which is the answer a caller with no launcher to hand needs too, because
// a terminal is one program rather than a shell being driven command by command,
// and Code Mode is a process whose streams the caller owns.
//
// dir has to be a directory the container can see. The workspace is mounted at its
// own path and nothing else of the host's filesystem is in there, so a path
// outside the mount is not one the command would find rather than one it is
// forbidden to reach. Refusing is the only honest answer, because running such a
// command on the host instead is exactly the fallback this configuration exists to
// prevent.
func (env *Env) containerMachine(ctx context.Context, dir string) (sandbox.Machine, error) {
	if !env.inContainer() {
		return nil, nil
	}
	m, err := env.Sandbox.Machine(ctx, env.SessionID, env.containerWorkspace())
	if err != nil {
		return nil, err
	}
	if !m.Contains(dir) {
		return nil, fmt.Errorf(
			"%s is outside the container's workspace %s, so a command cannot run there inside it",
			dir, m.Workspace())
	}
	return m, nil
}

// container returns a launcher whose interpreter runs inside this session's
// container, or the launcher it was given when commands stay on the host.
//
// timeout bounds the command inside the container as well as out here. A caller
// that keeps a process alive past one command — a persistent shell, a terminal —
// passes zero and takes its deadline from where it is actually asked for.
func (env *Env) container(ctx context.Context, l *shell.Launcher, dir string, timeout time.Duration) (*shell.Launcher, error) {
	m, err := env.containerMachine(ctx, dir)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return l, nil
	}
	return l.WithContainer(m, dir, env.SessionID, timeout), nil
}

// containerWorkspace is the directory a session's container mounts, which is its
// writable root rather than its working directory: a delegated session works in a
// private checkout and must not have the tree that checkout was copied from
// reachable from inside its own commands.
func (env *Env) containerWorkspace() string {
	if env.Root != "" {
		return env.Root
	}
	if env.Config != nil && env.Config.Workdir != "" {
		return env.Config.Workdir
	}
	return env.Workdir
}

// containerOf is the machine this session's commands run in, for the paths that
// need it directly rather than through a launcher: Code Mode, which writes files
// before it runs them. Nil when commands stay on the host.
func (env *Env) containerOf(ctx context.Context) (sandbox.Machine, error) {
	if !env.inContainer() {
		return nil, nil
	}
	return env.Sandbox.Machine(ctx, env.SessionID, env.containerWorkspace())
}

// spillFile hands a file the tool cannot hold in memory to the blob store.
func spillFile(env *Env, path string) string {
	if env == nil || env.SpillFile == nil {
		return ""
	}
	return env.SpillFile(path)
}

// previewBudget is how many bytes of output a tool may keep in memory when it
// knows the result is going to be truncated anyway: the notice naming the spilled
// file shares the tool output budget with the preview, so the preview leaves room
// for it and the whole result fits without a second truncation.
func previewBudget(max int) int {
	if max <= 0 {
		max = 64 << 10
	}
	n := max - 512
	if half := max / 2; n < half {
		n = half
	}
	if n < 1 {
		n = 1
	}
	return n
}

// Truncate cuts s down to max bytes, keeping the head and the tail. When spill
// can save the full text somewhere reachable, the notice names that path instead
// of just counting the lost bytes, so a truncated result stays readable in full
// without ever entering the context window. spill returning "" means it could not
// write, and the plain byte count is used.
//
// The result comes back inside max. A tool clamps its own output and the engine
// clamps that result plus any notes appended to it, so an over-long first pass
// would be cut again with its own notice chopped in half.
func Truncate(s string, max int, spill func(string) string) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	path := ""
	// A string that already carries a notice is a preview of something longer:
	// spilling it would promise bytes nobody still holds.
	if spill != nil && !strings.Contains(s, truncatedMark) {
		path = spill(s)
	}
	note := noteFor(len(s)-max, path)
	keep := max - len(note)
	if keep < 16 && path != "" {
		// A state path this long does not fit the budget: keep the byte count.
		path = ""
		note = noteFor(len(s)-max, "")
		keep = max - len(note)
	}
	// The dropped count moves with the split and its digits move the note, so
	// settling it takes a second pass.
	for i := 0; i < 4; i++ {
		n := noteFor(len(s)-keep, path)
		if len(n) == len(note) {
			note = n
			break
		}
		note = n
		if keep = max - len(note); keep < 16 {
			return s[:max]
		}
	}
	if keep < 16 {
		return s[:max]
	}
	head := keep * 3 / 4
	return s[:head] + note + s[len(s)-(keep-head):]
}

// truncatedMark is the phrase every notice carries, which is how an already
// truncated result is recognised without parsing it.
const truncatedMark = "bytes truncated"

func noteFor(dropped int, path string) string {
	if path == "" {
		return fmt.Sprintf("\n\n... (%d bytes truncated) ...\n\n", dropped)
	}
	return fmt.Sprintf("\n\n... %d bytes truncated; full output: %s ...\n\n", dropped, path)
}

func schema(s string) json.RawMessage { return json.RawMessage(s) }

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return in
	}
	sort.Strings(in)
	out := in[:0]
	for _, s := range in {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}
