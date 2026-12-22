package agentruntime

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	"copher/internal/core"
	"copher/internal/undo"
)

// MCPServer is one MCP endpoint a session should start. It is the slice of
// config.MCPServer an external protocol needs; the app builds it so this package
// does not have to know every configuration field.
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Headers map[string]string
	// Type is "local" or "remote"; empty is inferred from Command/URL.
	Type string
}

// acp renders the server in the shape session/new takes.
//
// The protocol distinguishes the transports by shape rather than by a single
// kind field: a stdio server has a command, an HTTP/SSE server has a url. Env
// and headers are arrays of name/value pairs, not maps, and they are sorted so
// a config diff does not read as a protocol change.
func (s MCPServer) acp() map[string]any {
	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "mcp"
	}
	kind := strings.ToLower(strings.TrimSpace(s.Type))
	if kind == "remote" || (s.Command == "" && s.URL != "") {
		out := map[string]any{
			"name":    name,
			"type":    "http",
			"url":     s.URL,
			"headers": headerList(s.Headers),
		}
		return out
	}
	args := append([]string{}, s.Args...)
	return map[string]any{
		"name":    name,
		"command": s.Command,
		"args":    args,
		"env":     envList(s.Env),
	}
}

func envList(env map[string]string) []map[string]string {
	out := make([]map[string]string, 0, len(env))
	for _, k := range sortedKeys(env) {
		out = append(out, map[string]string{"name": k, "value": env[k]})
	}
	return out
}

func headerList(headers map[string]string) []map[string]string {
	out := make([]map[string]string, 0, len(headers))
	for _, k := range sortedKeys(headers) {
		out = append(out, map[string]string{"name": k, "value": headers[k]})
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mcpList renders the configured servers for session/new. A nil slice is sent as
// an empty array so a server that reads the field without checking gets the
// same answer as a session with no MCP servers configured.
func mcpList(servers []MCPServer) []map[string]any {
	out := make([]map[string]any, 0, len(servers))
	for _, s := range servers {
		out = append(out, s.acp())
	}
	return out
}

// undoState keeps the undo group of every live turn. It is embedded by each
// runtime rather than duplicated: the group is keyed by the copher session, and
// the journal belongs to the app, not to one process.
type undoState struct {
	mu      sync.Mutex
	batches map[string]*undo.Batch
}

// begin starts the turn's undo group. An external agent writes files itself, so
// the only moment this side sees the target before the write is the permission
// request; the group is what /undo reverts afterwards.
func (u *undoState) begin(j *undo.Journal, sessionID, workdir, label string) *undo.Batch {
	if j == nil {
		return nil
	}
	b := j.Begin(sessionID, workdir, "external: "+label)
	u.mu.Lock()
	if u.batches == nil {
		u.batches = map[string]*undo.Batch{}
	}
	u.batches[sessionID] = b
	u.mu.Unlock()
	return b
}

func (u *undoState) end(sessionID string, ctx context.Context, b *undo.Batch) {
	u.mu.Lock()
	delete(u.batches, sessionID)
	u.mu.Unlock()
	if b != nil {
		// Cancellation ended the turn, not the record of what it wrote.
		_ = b.Commit(context.WithoutCancel(ctx))
	}
}

// snapshot records the pre-write state of the paths an approved edit names. It
// must run before the agent is told yes; the request that triggers it is the
// last moment this process sees the file untouched.
func (u *undoState) snapshot(sessionID string, paths []string) {
	if len(paths) == 0 {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if b := u.batches[sessionID]; b != nil {
		b.Before(paths)
	}
}

// hostIdentity is the part of core.Host the undo group needs. Using an interface
// keeps the helper testable without a full host.
type hostIdentity interface {
	ID() string
	Workdir() string
}

// maskText applies the configured credential mask to text that came from an
// external agent. An external process is a tool result this side did not build,
// so it takes the same path the built-in engine's output does.
func maskText(mask func(string) string, s string) string {
	if mask == nil || s == "" {
		return s
	}
	return mask(s)
}

// maskInput rewrites the string values of a tool-input map. The map is what the
// tool card draws; leaving it unmasked would show the credential the RawInput
// and Output already hide.
func maskInput(mask func(string) string, in map[string]any) map[string]any {
	if mask == nil || len(in) == 0 {
		return in
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if s, ok := v.(string); ok {
			out[k] = mask(s)
			continue
		}
		out[k] = v
	}
	return out
}

// editPaths are the files a permission request is about to change. A read or a
// fetch has locations too, and those must not become undo entries.
func editPaths(tc toolCallUpdate) []string {
	switch strings.ToLower(strings.TrimSpace(tc.Kind)) {
	case "edit", "delete", "move":
	default:
		return nil
	}
	out := make([]string, 0, len(tc.Locations))
	for _, l := range tc.Locations {
		if l.Path != "" {
			out = append(out, l.Path)
		}
	}
	return out
}

func codexChangePaths(changes []struct {
	Path string `json:"path"`
}) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		if c.Path != "" {
			out = append(out, c.Path)
		}
	}
	return out
}

func maskAll(mask func(string) string, items []string) []string {
	if mask == nil || len(items) == 0 {
		return items
	}
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = mask(s)
	}
	return out
}

// qoderMCPConfig renders the configured servers as the JSON --mcp-config takes.
// Qoder's CLI follows the Claude Code shape: a map keyed by server name.
func qoderMCPConfig(servers []MCPServer) string {
	if len(servers) == 0 {
		return ""
	}
	out := make(map[string]any, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = "mcp"
		}
		kind := strings.ToLower(strings.TrimSpace(s.Type))
		if kind == "remote" || (s.Command == "" && s.URL != "") {
			out[name] = map[string]any{
				"type":    "http",
				"url":     s.URL,
				"headers": s.Headers,
			}
			continue
		}
		out[name] = map[string]any{
			"command": s.Command,
			"args":    append([]string{}, s.Args...),
			"env":     s.Env,
		}
	}
	raw, err := json.Marshal(map[string]any{"mcpServers": out})
	if err != nil {
		return ""
	}
	return string(raw)
}

// codexMCPConfig renders the configured servers as the mcp_servers table Codex
// takes through thread/start's config override.
func codexMCPConfig(servers []MCPServer) map[string]any {
	if len(servers) == 0 {
		return nil
	}
	out := make(map[string]any, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = "mcp"
		}
		kind := strings.ToLower(strings.TrimSpace(s.Type))
		if kind == "remote" || (s.Command == "" && s.URL != "") {
			entry := map[string]any{"url": s.URL}
			if len(s.Headers) > 0 {
				entry["http_headers"] = s.Headers
			}
			out[name] = entry
			continue
		}
		out[name] = map[string]any{
			"command": s.Command,
			"args":    append([]string{}, s.Args...),
			"env":     s.Env,
		}
	}
	return out
}

// qoderEditPaths names the files a Qoder write tool is about to change. The
// print-mode stream reports the tool call before its result, which is the only
// pre-write moment this client gets.
func qoderEditPaths(name string, input json.RawMessage) []string {
	if qoderToolName(name) != "edit" || len(input) == 0 {
		return nil
	}
	var in struct {
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	for _, p := range []string{in.FilePath, in.NotebookPath, in.Path} {
		if strings.TrimSpace(p) != "" {
			return []string{p}
		}
	}
	return nil
}

// recordToolOutcome completes the audit row a permission decision opened. A
// host without a trail ignores it; a closed store has no row to find.
func recordToolOutcome(h core.Host, callID string, o core.AuditOutcome) {
	if callID == "" {
		return
	}
	if rec, ok := h.(core.OutcomeRecorder); ok {
		rec.RecordAuditOutcome(context.Background(), callID, o)
	}
}
