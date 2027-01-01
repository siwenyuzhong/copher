// Package mcpsrv exposes Copher itself as a Model Context Protocol server:
// another agent can call the tool registry, read the workspace and use the custom
// commands over stdio or HTTP without driving a model turn.
package mcpsrv

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"copher/internal/agent"
	"copher/internal/commands"
	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/session"
	"copher/internal/tool"
	"copher/internal/version"
)

// ProtocolVersion is what this server announces when a client does not name a
// version it wants.
const ProtocolVersion = "2024-11-05"

// knownProtocolVersions are the revisions this server answers with when a client
// asks for one. Everything it implements — tools, resources, prompts, completion —
// is in all three, so agreeing on an older number costs nothing and a client that
// is told "2024-11-05" when it asked for its own version is allowed to hang up.
var knownProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// Deps is everything the server fronts.
type Deps struct {
	Cfg      *config.Config
	Engine   *agent.Engine
	Tools    *tool.Registry
	Sessions *session.Manager
	Commands *commands.Catalog
	Log      *slog.Logger
	// Allow lists the tool names an outside caller may invoke. "*" allows every
	// tool; an empty list allows the ones that neither change the workspace nor run
	// a program, which is the default because nobody is watching an MCP socket to
	// approve a write — or to answer for a shell.
	Allow []string
	// Mode is the permission mode the calls run under, so a client can be given a
	// read-only front door even when the tools it asks for can write.
	Mode string
	// Name is what the server announces itself as.
	Name string
}

// Server answers MCP requests against one session of one application.
type Server struct {
	deps  Deps
	log   *slog.Logger
	allow map[string]bool
	any   bool
	host  *host
	tools *tool.Registry
	cwd   string

	// sessions is only used by the HTTP transport; stdio has one client and needs
	// no id to tell connections apart.
	sessions sessionSet

	// push is the stdio session's outbound notification sink, nil when nobody is
	// serving stdio. It is behind a mutex because a tool list can change on a
	// goroutine that has nothing to do with the request loop.
	mu   sync.Mutex
	push chan rpcNotify
}

// setPush installs (or with nil, removes) the stdio notification sink.
func (s *Server) setPush(ch chan rpcNotify) {
	s.mu.Lock()
	s.push = ch
	s.mu.Unlock()
}

// pushSinkOpen reports whether a stdio session is reading pushes right now.
func (s *Server) pushSinkOpen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.push != nil
}

// New wires a server. The backing session is created lazily, so a process that
// only ever serves tools/list does not leave a session behind in the database.
func New(deps Deps) (*Server, error) {
	if deps.Tools == nil {
		return nil, errors.New("mcpsrv: no tool registry")
	}
	if deps.Engine == nil {
		return nil, errors.New("mcpsrv: no engine")
	}
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	s := &Server{
		deps:  deps,
		log:   log,
		tools: deps.Tools,
		allow: map[string]bool{},
		cwd:   deps.Cfg.Workdir,
	}
	for _, name := range deps.Allow {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if name == "*" {
			s.any = true
			continue
		}
		s.allow[name] = true
	}
	// Another MCP server joining or leaving changes the tools this one advertises,
	// and a client that is not polling can only learn that if it is told.
	deps.Tools.OnChange(func() {
		s.Announce("notifications/tools/list_changed", nil)
	})
	return s, nil
}

// Info returns the serverInfo block.
func (s *Server) Info() map[string]any {
	name := s.deps.Name
	if name == "" {
		name = "copher"
	}
	return map[string]any{"name": name, "version": version.Version}
}

// Handle answers a single JSON-RPC request and returns the result. A nil error
// with a nil result means the method was a notification: nothing goes back.
func (s *Server) Handle(ctx context.Context, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		return s.initialize(params)
	case "notifications/initialized", "initialized":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return s.toolsList(ctx, params)
	case "tools/call":
		return s.toolsCall(ctx, params)
	case "resources/list":
		return s.resourcesList(ctx, params)
	case "resources/templates/list":
		return s.resourceTemplates()
	case "resources/read":
		return s.resourcesRead(ctx, params)
	case "prompts/list":
		return s.promptsList(ctx, params)
	case "prompts/get":
		return s.promptsGet(ctx, params)
	case "logging/setLevel":
		return map[string]any{}, nil
	case "completion/complete":
		return s.complete(params)
	default:
		return nil, newError(codeMethodNotFound, "unknown method "+method)
	}
}

func (s *Server) initialize(params json.RawMessage) (any, *rpcError) {
	var asked struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	// A malformed initialize is still an initialize: the version stays ours rather
	// than refusing a client that sent the handshake slightly differently.
	_ = json.Unmarshal(params, &asked)
	announced := ProtocolVersion
	if knownProtocolVersions[asked.ProtocolVersion] {
		announced = asked.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": announced,
		"capabilities": map[string]any{
			// Both transports push this notification: HTTP on its event stream,
			// stdio on the pipe it is already reading. Advertising it false while
			// sending it is how a client ends up ignoring the one thing that tells
			// it a tool appeared or disappeared.
			"tools":     map[string]any{"listChanged": true},
			"resources": map[string]any{"subscribe": false, "listChanged": false},
			"prompts":   map[string]any{"listChanged": false},
		},
		"serverInfo": s.Info(),
		"instructions": "Copher runs file, shell, git and code-navigation tools in a workspace. " +
			"Tools that change the workspace or run programs are refused unless the operator allowed them.",
	}, nil
}

// ------------------------------------------------------------ tools

func (s *Server) toolsList(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	tools := s.visible()
	var list []map[string]any
	for _, t := range tools {
		schema := t.Schema()
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		list = append(list, map[string]any{
			"name":        t.Name(),
			"description": t.Description(),
			"inputSchema": json.RawMessage(schema),
		})
	}
	return map[string]any{"tools": list}, nil
}

// visible is the registry filtered to what this front door is willing to name.
// An MCP client only gets told about tools it could actually call.
func (s *Server) visible() []tool.Tool {
	all := s.tools.List(nil, nil)
	if s.any {
		return all
	}
	out := make([]tool.Tool, 0, len(all))
	for _, t := range all {
		if s.allowed(t) {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) allowed(t tool.Tool) bool {
	if s.any || s.allow[t.Name()] {
		return true
	}
	// Anything that changes the workspace, runs a program, or hands the call to
	// something that can stays off the socket: an MCP client has no way to answer
	// for it, and a child session's approval request has nobody to answer it
	// either. Naming a tool in the allow list is the widening.
	return !t.Mutating() && !tool.CanExecute(t)
}

func (s *Server) toolsCall(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, newError(codeInvalidParams, "bad params: "+err.Error())
	}
	t, ok := s.tools.Get(p.Name)
	if !ok {
		return nil, newError(codeInvalidParams, "unknown tool "+p.Name)
	}
	if !s.allowed(t) {
		return nil, newError(codeInvalidParams, fmt.Sprintf(
			"tool %q is not offered over MCP: it changes the workspace or runs programs, and nobody is"+
				" watching this socket (start with \"copher mcp -allow %s\", or \"-allow *\" to allow everything)",
			p.Name, p.Name))
	}
	raw := p.Arguments
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if !json.Valid(raw) {
		return nil, newError(codeInvalidParams, "arguments must be a JSON object")
	}
	h, err := s.sessionHost(ctx)
	if err != nil {
		return nil, newError(codeInternal, err.Error())
	}
	res, err := s.deps.Engine.RunTool(ctx, h, t, raw)
	if err != nil {
		out := res.Output
		if out == "" {
			out = err.Error()
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": s.clamp(out)}},
			"isError": true,
		}, nil
	}
	text := s.clamp(res.Output)
	if text == "" {
		text = "(no output)"
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}, nil
}

func (s *Server) clamp(out string) string {
	max := s.deps.Cfg.Limits.ToolOutputBytes
	if max <= 0 {
		max = 64 << 10
	}
	return tool.Truncate(out, max, func(string) string { return "" })
}

// ------------------------------------------------------- the backing session

// host is a core.Host whose permission answers come from a policy nobody can
// approve out of band. It wraps a real session actor, so the tools see the same
// workspace, todo list, shells and undo journal an agent turn would, and the calls
// land in the session log an operator can read afterwards.
type host struct {
	*session.Actor
	pol *policy.Engine
}

// Ask decides without a client: the policy layer has the last word, and anything
// that would have been asked is refused instead, because an MCP socket has no
// way to answer. The error text names the policy as the one saying no — nobody
// turned this down, and a client deserves to know which.
//
// What a turn records in the trail is recorded here too, because the promise is about
// the command reaching another machine rather than about which front door it came
// through — and a call that reaches a server with no row behind it is the one thing a
// trail is supposed to make impossible.
func (h *host) Ask(_ context.Context, check core.PermissionCheck) (core.Decision, error) {
	if h.pol.CheckIn(check.Action, check.Resources, h.Workdir()) == policy.Deny {
		h.RecordAudit(core.DecisionReject, "policy", check)
		return core.DecisionReject, fmt.Errorf("permission denied by policy: %s %s", check.Action, strings.Join(check.Resources, ", "))
	}
	if policy.IsRemoteAction(check.Action) {
		h.RecordAudit(core.DecisionOnce, "policy", check)
	}
	return core.DecisionOnce, nil
}

// Form is refused rather than left to time out: a tool that needs a human answer
// cannot get one here.
func (h *host) Form(_ context.Context, _ *core.Form) (map[string]any, error) {
	return nil, errors.New("the MCP server cannot answer a question: no client is attached")
}

func (s *Server) sessionHost(ctx context.Context) (*host, error) {
	if s.host != nil {
		return s.host, nil
	}
	if s.deps.Sessions == nil {
		return nil, errors.New("no session manager: the MCP server cannot run tools")
	}
	meta, err := s.deps.Sessions.Create(ctx, session.CreateInput{
		Title: "mcp", Mode: s.deps.Mode, Location: s.cwd,
	})
	if err != nil {
		return nil, err
	}
	act, err := s.deps.Sessions.Get(ctx, meta.ID)
	if err != nil {
		return nil, err
	}
	s.host = &host{Actor: act, pol: s.policies()}
	s.log.Info("mcp session opened", "session", meta.ID, "mode", s.deps.Mode)
	return s.host, nil
}

// policies is the part of the permission picture an MCP client cannot widen.
//
// The allow list decides *which tools* may be named; these rules decide what no
// call may do regardless: destroy data, escape the workspace, read a secret file,
// or write while planning. Order matters — the deny layer is evaluated after
// every other rule, which is exactly why the destructive commands live here and
// not in the allow list.
func (s *Server) policies() *policy.Engine {
	rules := []policy.Rule{{Action: "*", Resource: "*", Effect: policy.Allow}}
	rules = append(rules, policy.Preset(s.deps.Mode)...)
	denies := append(policy.DangerousShellRules(), policy.DangerousGitRules()...)
	for i := range denies {
		denies[i].Effect = policy.Deny
	}
	policies := denies
	policies = append(policies,
		policy.Rule{Action: "external_directory", Resource: "*", Effect: policy.Deny},
		policy.Rule{Action: "read", Resource: "*.env", Effect: policy.Deny},
		policy.Rule{Action: "read", Resource: "*.env.*", Effect: policy.Deny},
	)
	policies = append(policies, policy.PresetPolicies(s.deps.Mode)...)
	return policy.New(rules, policies)
}

// -------------------------------------------------------- resources

const (
	fileURIPrefix     = "copher://file/"
	sessionURIPrefix  = "copher://session/"
	maxResourceList   = 500
	maxResourceBytes  = 2 << 20
	resourceScanLimit = 20000
)

// walkExcluded are the trees nobody wants as MCP resources: they are either
// generated, enormous, or somebody else's history.
var walkExcluded = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "dist": true,
	"build": true, "target": true, "__pycache__": true, ".venv": true,
}

func (s *Server) resourcesList(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var list []map[string]any
	count := 0
	root := s.cwd
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (walkExcluded[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if count >= resourceScanLimit {
			return fs.SkipAll
		}
		// A dotted file is configuration or a credential: .env, .npmrc, .aws. The
		// directories they hide in are already skipped, and a peer that can list
		// resources can read them, so they are not resources.
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		count++
		info, err := d.Info()
		if err != nil || info.Size() > maxResourceBytes {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		list = append(list, map[string]any{
			"uri":      fileURIPrefix + rel,
			"name":     rel,
			"mimeType": mimeTypeFor(p),
		})
		return nil
	})
	if s.deps.Sessions != nil {
		// MCP 与 quest 是系统侧调用：看全部会话（与 master token 同口径）。
		sessions, _, err := s.deps.Sessions.List(ctx, s.deps.Cfg.Project, "", 50, "")
		if err == nil {
			for _, sess := range sessions {
				list = append(list, map[string]any{
					"uri":      sessionURIPrefix + sess.ID,
					"name":     sessionName(sess),
					"mimeType": "application/json",
				})
			}
		}
	}
	if len(list) > maxResourceList {
		list = list[:maxResourceList]
	}
	return map[string]any{"resources": list}, nil
}

func (s *Server) resourceTemplates() (any, *rpcError) {
	return map[string]any{"resourceTemplates": []map[string]any{
		{"uriTemplate": fileURIPrefix + "{path}", "name": "workspace file", "mimeType": "text/plain"},
		{"uriTemplate": sessionURIPrefix + "{id}", "name": "copher session", "mimeType": "application/json"},
	}}, nil
}

func (s *Server) resourcesRead(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, newError(codeInvalidParams, "bad params: "+err.Error())
	}
	switch {
	case strings.HasPrefix(p.URI, fileURIPrefix):
		rel := strings.TrimPrefix(p.URI, fileURIPrefix)
		p2 := filepath.Join(s.cwd, filepath.FromSlash(rel))
		// Join can leave the root through ".."; the check is what keeps a client
		// from turning this front door into a file reader for the whole machine.
		if !inside(s.cwd, p2) {
			return nil, newError(codeInvalidParams, "resource escapes the workspace")
		}
		// The same rule the listing uses, so hiding a credential is not the only
		// thing standing between a peer and reading it. Checked on the relative
		// path: a workspace that itself lives under a dotted directory would
		// otherwise refuse everything.
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if strings.HasPrefix(seg, ".") {
				return nil, newError(codeInvalidParams, "hidden files are not resources: "+rel)
			}
		}
		data, err := os.ReadFile(p2)
		if err != nil {
			return nil, newError(codeInternal, err.Error())
		}
		if len(data) > maxResourceBytes {
			return nil, newError(codeInvalidParams, "resource is larger than the MCP read limit")
		}
		mt := mimeTypeFor(p2)
		if isText(data) {
			return map[string]any{"contents": []map[string]any{{
				"uri": p.URI, "mimeType": mt, "text": string(data),
			}}}, nil
		}
		return map[string]any{"contents": []map[string]any{{
			"uri": p.URI, "mimeType": mt, "blob": base64.StdEncoding.EncodeToString(data),
		}}}, nil
	case strings.HasPrefix(p.URI, sessionURIPrefix):
		if s.deps.Sessions == nil {
			return nil, newError(codeInternal, "no session manager")
		}
		id := strings.TrimPrefix(p.URI, sessionURIPrefix)
		act, err := s.deps.Sessions.Get(ctx, id)
		if err != nil {
			return nil, newError(codeInvalidParams, err.Error())
		}
		data, err := json.MarshalIndent(map[string]any{
			"session":  act.Meta(),
			"messages": act.Messages(),
		}, "", "  ")
		if err != nil {
			return nil, newError(codeInternal, err.Error())
		}
		return map[string]any{"contents": []map[string]any{{
			"uri": p.URI, "mimeType": "application/json", "text": string(data),
		}}}, nil
	default:
		return nil, newError(codeInvalidParams, "unknown resource uri "+p.URI)
	}
}

// ----------------------------------------------------------- prompts

func (s *Server) promptsList(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var list []map[string]any
	for _, cmd := range s.deps.Commands.List() {
		list = append(list, map[string]any{
			"name":        cmd.Name,
			"description": cmd.Description,
			"arguments":   promptArguments(cmd.Argument),
		})
	}
	sort.Slice(list, func(i, j int) bool {
		return fmt.Sprint(list[i]["name"]) < fmt.Sprint(list[j]["name"])
	})
	return map[string]any{"prompts": list}, nil
}

func (s *Server) promptsGet(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, newError(codeInvalidParams, "bad params: "+err.Error())
	}
	cmd, ok := s.deps.Commands.Get(p.Name)
	if !ok {
		return nil, newError(codeInvalidParams, "unknown prompt "+p.Name)
	}
	var vals []string
	for _, arg := range promptArguments(cmd.Argument) {
		name, _ := arg["name"].(string)
		if v, ok := p.Arguments[name]; ok {
			s, _ := v.(string)
			vals = append(vals, s)
		}
	}
	text, _, ok, err := s.deps.Commands.Text(ctx, p.Name, strings.Join(vals, " "))
	if err != nil {
		return nil, newError(codeInternal, err.Error())
	}
	if !ok {
		return nil, newError(codeInternal, "prompt disappeared")
	}
	return map[string]any{
		"description": cmd.Description,
		"messages": []map[string]any{{
			"role":    "user",
			"content": map[string]any{"type": "text", "text": text},
		}},
	}, nil
}

// promptArguments turns a command's argument hint into the list an MCP client
// fills in. Both spellings the command files use are read — "<path>" and
// "[path]" — and a hint with several of them yields several arguments. A hint
// with none of them is one free-form argument, which is what the template's
// $ARGUMENTS expands to.
func promptArguments(hint string) []map[string]any {
	var out []map[string]any
	for i := 0; i < len(hint); i++ {
		if hint[i] != '<' && hint[i] != '[' {
			continue
		}
		closer := byte('>')
		if hint[i] == '[' {
			closer = ']'
		}
		end := strings.IndexByte(hint[i:], closer)
		if end < 0 {
			break
		}
		name := strings.TrimSpace(hint[i+1 : i+end])
		i += end
		if name == "" {
			continue
		}
		name = strings.ReplaceAll(name, " ", "_")
		out = append(out, map[string]any{"name": name, "required": false})
	}
	if len(out) == 0 {
		out = append(out, map[string]any{"name": "args", "required": false})
	}
	return out
}

// ------------------------------------------------------- completion

// complete backs argument autocompletion. A client asking for suggestions after
// the user typed part of a tool name or a path gets the real list rather than an
// empty one, which is the difference between this front door being discoverable
// or not.
func (s *Server) complete(params json.RawMessage) (any, *rpcError) {
	var p struct {
		Ref struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"ref"`
		Argument struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"argument"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, newError(codeInvalidParams, "bad params: "+err.Error())
	}
	needles := []string{p.Argument.Value}
	switch {
	case p.Ref.Type == "ref/prompts" || p.Argument.Name == "name":
		for _, cmd := range s.deps.Commands.List() {
			needles = append(needles, cmd.Name)
		}
	case p.Argument.Name == "path":
		entries, err := os.ReadDir(s.cwd)
		if err == nil {
			for _, e := range entries {
				// The same rule resources use: a suggestion is an invitation to
				// read the file.
				if strings.HasPrefix(e.Name(), ".") {
					continue
				}
				needles = append(needles, e.Name())
			}
		}
	}
	value := strings.TrimSpace(p.Argument.Value)
	var out []string
	for _, n := range needles {
		if value == "" || strings.HasPrefix(strings.ToLower(n), strings.ToLower(value)) {
			out = append(out, n)
		}
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return map[string]any{"completion": map[string]any{"values": out, "total": len(out)}}, nil
}

// ------------------------------------------------------------ utils

func mimeTypeFor(p string) string {
	if mt := mime.TypeByExtension(filepath.Ext(p)); mt != "" {
		return mt
	}
	return "application/octet-stream"
}

func isText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	limit := len(data)
	if limit > 8000 {
		limit = 8000
	}
	for i := 0; i < limit; i++ {
		c := data[i]
		if c == 0 {
			return false
		}
	}
	return true
}

func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func sessionName(sess core.Session) string {
	title := strings.TrimSpace(sess.Title)
	if title == "" {
		return sess.ID
	}
	r := []rune(title)
	if len(r) > 60 {
		title = string(r[:60]) + "…"
	}
	return title + " (" + sess.ID + ")"
}
