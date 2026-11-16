// Code navigation over LSP: the questions a model asks when it wants to know
// where a symbol is defined, what refers to it, or what it is called.
package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Query is one navigation question. Line and Col are 1-based because that is how
// a model counts a source position; the conversion to the protocol's zero-based
// line and UTF-16 character happens here.
type Query struct {
	Path    string
	Line    int
	Col     int
	NewName string // rename
	Query   string // workspace symbol search
	// IncludeDeclaration says whether a reference search counts the definition itself.
	IncludeDeclaration bool
}

// Location is one place in the code, with the text that is there when it could be
// read: an address a model cannot interpret is not much use.
type Location struct {
	Path    string
	Line    int
	Col     int
	EndLine int
	EndCol  int
	Text    string
}

// Symbol is one named thing, with where it lives.
type Symbol struct {
	Name     string
	Kind     string
	Path     string
	Line     int
	Children []Symbol
}

// Edits is a set of replacements grouped by the file they belong to, which is the
// shape a workspace edit arrives in and the shape a caller wants to apply.
type Edits map[string][]TextEdit

// errNoServer is turned into a sentence by the tool layer, so it is a value and
// not a panic.
var errDisabled = errors.New("language servers are disabled (set lsp.enabled)")

// Definition returns where the symbol at the position is defined.
func (m *Manager) Definition(ctx context.Context, q Query) ([]Location, error) {
	raw, err := m.at(ctx, q, "textDocument/definition", nil)
	if err != nil {
		return nil, err
	}
	locs, err := parseLocations(raw)
	if err != nil {
		return nil, err
	}
	m.fill(locs)
	return locs, nil
}

// References returns every place the symbol at the position is used.
func (m *Manager) References(ctx context.Context, q Query) ([]Location, error) {
	raw, err := m.at(ctx, q, "textDocument/references", map[string]any{
		"context": map[string]any{"includeDeclaration": q.IncludeDeclaration},
	})
	if err != nil {
		return nil, err
	}
	locs, err := parseLocations(raw)
	if err != nil {
		return nil, err
	}
	m.fill(locs)
	return locs, nil
}

// Hover returns the documentation a server holds for the symbol at the position.
func (m *Manager) Hover(ctx context.Context, q Query) (string, error) {
	raw, err := m.at(ctx, q, "textDocument/hover", nil)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var h struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return "", fmt.Errorf("the hover result is not readable: %w", err)
	}
	return markedToString(h.Contents), nil
}

// Symbols lists the named things in one document, or the ones a workspace
// recognises by name when no path is given.
func (m *Manager) Symbols(ctx context.Context, q Query) ([]Symbol, error) {
	if q.Path == "" {
		if strings.TrimSpace(q.Query) == "" {
			return nil, errors.New("a workspace symbol search needs a query")
		}
		s, err := m.workspaceServer()
		if err != nil {
			return nil, err
		}
		raw, err := s.call(ctx, "workspace/symbol", map[string]any{"query": q.Query})
		if err != nil {
			return nil, s.err("workspace/symbol", err)
		}
		return parseSymbols(raw, s)
	}
	raw, err := m.document(ctx, q.Path, "textDocument/documentSymbol")
	if err != nil {
		return nil, err
	}
	return parseSymbols(raw, nil)
}

// document asks one question about a whole file. `at` is the version with a
// position, and inventing a position for a file-wide question is how a symbol list
// ends up answering about line 1 whether the caller meant it or not.
func (m *Manager) document(ctx context.Context, path, method string) (json.RawMessage, error) {
	if path == "" {
		return nil, errors.New("a " + method + " request needs a path")
	}
	s, _, err := m.open(ctx, path)
	if err != nil {
		return nil, err
	}
	raw, err := s.call(ctx, method, map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path)},
	})
	if err != nil {
		return nil, s.err(method, err)
	}
	return raw, nil
}

// Rename asks the server for the edits that rename the symbol at the position. It
// writes nothing; Apply does.
func (m *Manager) Rename(ctx context.Context, q Query) (Edits, error) {
	if strings.TrimSpace(q.NewName) == "" {
		return nil, errors.New("rename needs a new name")
	}
	raw, err := m.at(ctx, q, "textDocument/rename", map[string]any{"newName": q.NewName})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, errors.New("the server offered no edits")
	}
	var edit struct {
		Changes         map[string][]TextEdit `json:"changes"`
		DocumentChanges []struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Edits []TextEdit `json:"edits"`
		} `json:"documentChanges"`
	}
	if err := json.Unmarshal(raw, &edit); err != nil {
		return nil, fmt.Errorf("the workspace edit is not readable: %w", err)
	}
	out := Edits{}
	for uri, edits := range edit.Changes {
		path, ok := uriFile(uri)
		if !ok {
			continue
		}
		out[path] = append(out[path], edits...)
	}
	for _, dc := range edit.DocumentChanges {
		path, ok := uriFile(dc.TextDocument.URI)
		if !ok {
			continue
		}
		out[path] = append(out[path], dc.Edits...)
	}
	if len(out) == 0 {
		return nil, errors.New("the server's edit set names no file this client can resolve")
	}
	return out, nil
}

// Apply rewrites the files an edit set touches. It returns the paths it changed.
// A file whose contents no longer fit the ranges the server sent is left alone and
// reported, because applying a stale edit set over a buffer someone else edited is
// how a rename silently corrupts a file.
func (m *Manager) Apply(edits Edits) ([]string, error) {
	paths := make([]string, 0, len(edits))
	for p := range edits {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var done []string
	var failed []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			failed = append(failed, p+": "+err.Error())
			continue
		}
		next, ok := applyEdits(string(data), edits[p])
		if !ok {
			failed = append(failed, p+": its ranges do not fit the file as it is now")
			continue
		}
		if next == string(data) {
			continue
		}
		mode := os.FileMode(0o644)
		if fi, err := os.Stat(p); err == nil {
			mode = fi.Mode().Perm()
		}
		if err := os.WriteFile(p, []byte(next), mode); err != nil {
			failed = append(failed, p+": "+err.Error())
			continue
		}
		done = append(done, p)
	}
	if len(done) == 0 && len(failed) > 0 {
		return nil, errors.New("no file could be rewritten: " + strings.Join(failed, "; "))
	}
	if len(failed) > 0 {
		return done, fmt.Errorf("%d file(s) were rewritten but these were not: %s", len(done), strings.Join(failed, "; "))
	}
	return done, nil
}

// at asks one position-bearing question of the server that holds the file.
func (m *Manager) at(ctx context.Context, q Query, method string, extra map[string]any) (json.RawMessage, error) {
	if q.Path == "" {
		return nil, errors.New("a " + method + " request needs a path")
	}
	s, text, err := m.open(ctx, q.Path)
	if err != nil {
		return nil, err
	}
	if q.Line <= 0 {
		return nil, errors.New("line is 1-based and must be at least 1")
	}
	line, _, err := lineAt(text, q.Line)
	if err != nil {
		return nil, err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": fileURI(q.Path)},
		"position":     Position{Line: q.Line - 1, Character: character(line, q.Col)},
	}
	for k, v := range extra {
		params[k] = v
	}
	raw, err := s.call(ctx, method, params)
	if err != nil {
		return nil, s.err(method, err)
	}
	return raw, nil
}

// open reads a file and hands its text to the server for that language.
func (m *Manager) open(ctx context.Context, path string) (*server, string, error) {
	if !m.cfg.Enabled {
		return nil, "", errDisabled
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == "" {
		return nil, "", errors.New("the file has no extension, so no language server claims it")
	}
	s := m.serverFor(ext)
	if s == nil {
		return nil, "", fmt.Errorf("no language server is configured for %s files; "+
			"install one or add it under lsp.servers.%s", ext, ext)
	}
	if s.unavailable() {
		return nil, "", fmt.Errorf("the language server for %s files (%s) is not running: %s",
			ext, s.name, s.why())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxSyncFile {
		return nil, "", fmt.Errorf("%s is over the %d byte limit a language server is fed", path, maxSyncFile)
	}
	if err := s.sync(ctx, path, string(data)); err != nil {
		return nil, "", s.err("didOpen", err)
	}
	return s, string(data), nil
}

// workspaceServer picks a server for a workspace-wide question, which names no
// document. The one already running wins; otherwise the first candidate that
// exists on PATH is started.
func (m *Manager) workspaceServer() (*server, error) {
	if !m.cfg.Enabled {
		return nil, errDisabled
	}
	m.mu.Lock()
	var live []*server
	for _, s := range m.active {
		if !s.unavailable() {
			live = append(live, s)
		}
	}
	m.mu.Unlock()
	if len(live) > 0 {
		sort.Slice(live, func(i, j int) bool { return live[i].name < live[j].name })
		return live[0], nil
	}
	exts := make([]string, 0, len(m.cand))
	for ext := range m.cand {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	for _, ext := range exts {
		if s := m.serverFor(ext); s != nil && !s.unavailable() {
			return s, nil
		}
	}
	return nil, errors.New("no language server is available to answer a workspace-wide search")
}

func (s *server) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c, err := s.client(ctx)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := c.Call(ctx, method, params, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// err names the server in the failure, because "method not found" from an
// anonymous process tells the model nothing about which server to fix.
func (s *server) err(method string, cause error) error {
	return fmt.Errorf("%s does not answer %s: %w", s.name, method, cause)
}

// why reports what made this server stop being usable, in one line.
func (s *server) why() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reason != "" {
		return s.reason
	}
	if s.c == nil {
		return "it exited"
	}
	return "it is not reachable"
}

// lineAt returns the text of a 1-based line.
func lineAt(text string, line int) (string, int, error) {
	starts := lineStarts(text)
	if line-1 >= len(starts) {
		return "", 0, fmt.Errorf("the file has %d line(s), so line %d is past its end", len(starts), line)
	}
	start := starts[line-1]
	end := len(text)
	if line < len(starts) {
		end = starts[line] - 1
	}
	return strings.TrimRight(text[start:end], "\r"), start, nil
}

// character converts a 1-based column to the UTF-16 offset the protocol counts,
// clamping to the end of the line rather than inventing a position past it.
func character(line string, col int) int {
	if col <= 1 {
		return 0
	}
	rs := []rune(line)
	if col-1 >= len(rs) {
		return units(line)
	}
	return units(string(rs[:col-1]))
}

// uriFile turns a file: URI back into a path.
func uriFile(uri string) (string, bool) {
	if !strings.HasPrefix(uri, "file:") {
		return "", false
	}
	u, err := url.Parse(uri)
	if err != nil {
		return "", false
	}
	return filepath.FromSlash(u.Path), true
}

// parseLocations accepts every shape a definition or reference result takes: one
// location, an array of them, or the location links a server sends when it can
// point at a range without naming a symbol.
func parseLocations(raw json.RawMessage) ([]Location, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var array []json.RawMessage
	if json.Unmarshal(raw, &array) != nil {
		// Not an array, so it is a single location.
		array = []json.RawMessage{raw}
	}
	out := make([]Location, 0, len(array))
	for _, item := range array {
		var link struct {
			TargetURI            string `json:"targetUri"`
			TargetRange          Range  `json:"targetRange"`
			TargetSelectionRange Range  `json:"targetSelectionRange"`
		}
		if json.Unmarshal(item, &link) == nil && link.TargetURI != "" {
			path, ok := uriFile(link.TargetURI)
			if !ok {
				continue
			}
			r := link.TargetSelectionRange
			if r == (Range{}) {
				r = link.TargetRange
			}
			out = append(out, locationOf(path, r))
			continue
		}
		var loc struct {
			URI   string `json:"uri"`
			Range Range  `json:"range"`
		}
		if err := json.Unmarshal(item, &loc); err != nil {
			return nil, fmt.Errorf("a location in the result is not readable: %w", err)
		}
		path, ok := uriFile(loc.URI)
		if !ok {
			continue
		}
		out = append(out, locationOf(path, loc.Range))
	}
	return out, nil
}

func locationOf(path string, r Range) Location {
	return Location{
		Path: path, Line: r.Start.Line + 1, Col: r.Start.Character + 1,
		EndLine: r.End.Line + 1, EndCol: r.End.Character + 1,
	}
}

// fill puts the source line behind each location, so a model reads code instead of
// coordinates. A file that cannot be read keeps its address and loses its text.
func (m *Manager) fill(locs []Location) {
	cache := map[string]string{}
	for i := range locs {
		text, ok := cache[locs[i].Path]
		if !ok {
			data, err := os.ReadFile(locs[i].Path)
			if err != nil || len(data) > maxSyncFile {
				cache[locs[i].Path] = ""
				continue
			}
			text = string(data)
			cache[locs[i].Path] = text
		}
		if text == "" {
			continue
		}
		line, _, err := lineAt(text, locs[i].Line)
		if err != nil {
			continue
		}
		locs[i].Text = strings.TrimSpace(line)
	}
}

// parseSymbols accepts both document symbol shapes: the hierarchical one and the
// flat list of symbol informations, plus the workspace form that carries a
// location instead of a range.
func parseSymbols(raw json.RawMessage, s *server) ([]Symbol, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("the symbol result is not a list: %w", err)
	}
	var out []Symbol
	for _, item := range items {
		var flat struct {
			Name     string `json:"name"`
			Kind     int    `json:"kind"`
			Location struct {
				URI   string `json:"uri"`
				Range Range  `json:"range"`
			} `json:"location"`
		}
		if json.Unmarshal(item, &flat) == nil && flat.Location.URI != "" {
			path, ok := uriFile(flat.Location.URI)
			if !ok {
				continue
			}
			out = append(out, Symbol{Name: flat.Name, Kind: symbolKind(flat.Kind), Path: path,
				Line: flat.Location.Range.Start.Line + 1})
			continue
		}
		var hier struct {
			Name     string            `json:"name"`
			Kind     int               `json:"kind"`
			Range    Range             `json:"range"`
			Children []json.RawMessage `json:"children"`
		}
		if err := json.Unmarshal(item, &hier); err != nil {
			return nil, fmt.Errorf("a symbol in the result is not readable: %w", err)
		}
		sym := Symbol{Name: hier.Name, Kind: symbolKind(hier.Kind), Line: hier.Range.Start.Line + 1}
		if s != nil {
			sym.Path = s.root
		}
		if len(hier.Children) > 0 {
			kids, err := parseSymbols(mustMarshal(hier.Children), s)
			if err == nil {
				sym.Children = kids
			}
		}
		out = append(out, sym)
	}
	return out, nil
}

func mustMarshal(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("[]")
	}
	return raw
}

// markedToString flattens every shape a hover body takes.
func markedToString(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		var b strings.Builder
		for _, item := range items {
			if t := markedToString(item); t != "" {
				b.WriteString(t)
				b.WriteString("\n")
			}
		}
		return strings.TrimSpace(b.String())
	}
	var obj struct {
		Kind     string `json:"kind"`
		Value    string `json:"value"`
		Language string `json:"language"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.Value != "" {
			if obj.Language != "" {
				return "```" + obj.Language + "\n" + obj.Value + "\n```"
			}
			return obj.Value
		}
	}
	return ""
}

var symbolKinds = []string{
	"file", "module", "namespace", "package", "class", "method", "function",
	"constructor", "field", "variable", "constant", "string", "number",
	"boolean", "array", "object", "key", "null", "enum", "struct", "event",
	"operator", "type parameter", "property", "macro", "union", "interface",
	"annotation",
}

func symbolKind(n int) string {
	if n >= 1 && n <= len(symbolKinds) {
		return symbolKinds[n-1]
	}
	return "symbol"
}
