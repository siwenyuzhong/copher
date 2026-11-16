package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"copher/internal/config"
	"copher/internal/version"
)

// server is one language-server subprocess bound to a workspace root.
type server struct {
	name        string
	cfg         config.LanguageServer
	root        string
	initTimeout time.Duration
	wait        time.Duration
	quiet       time.Duration

	mu       sync.Mutex
	c        *client
	givenUp  bool   // a start attempt failed definitively; stop retrying
	reason   string // why it was given up on, which is worth more than a bare no
	syncKind int    // 0 none, 1 full, 2 incremental
	opened   map[string]doc
	diag     map[string][]Diagnostic
	stamp    map[string]int
}

type doc struct {
	version int
	text    string
}

func newServer(name string, cfg config.LanguageServer, root string, l config.LSP) *server {
	return &server{
		name:        name,
		cfg:         cfg,
		root:        root,
		initTimeout: l.InitTimeout,
		wait:        l.WaitTimeout,
		quiet:       l.Quiet,
		opened:      map[string]doc{},
		diag:        map[string][]Diagnostic{},
		stamp:       map[string]int{},
	}
}

// client returns a live client, starting and initializing on demand. A server
// that is missing or that failed to initialize is given up on so no further
// process is spawned for it.
func (s *server) client(ctx context.Context) (*client, error) {
	s.mu.Lock()
	if s.c != nil && s.c.alive() {
		c := s.c
		s.mu.Unlock()
		return c, nil
	}
	if s.givenUp {
		s.mu.Unlock()
		return nil, errBroken
	}
	s.mu.Unlock()

	if _, err := exec.LookPath(s.cfg.Command); err != nil {
		s.markBroken(fmt.Errorf("%s is not installed", s.cfg.Command))
		return nil, errBroken
	}
	ictx, cancel := context.WithTimeout(ctx, s.initTimeout)
	defer cancel()
	c, err := s.spawn(ictx)
	if err != nil {
		s.markBroken(err)
		return nil, err
	}
	s.mu.Lock()
	old := s.c
	s.c = c
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	return c, nil
}

func (s *server) markBroken(err error) {
	s.mu.Lock()
	s.givenUp = true
	if err != nil {
		s.reason = err.Error()
	}
	s.mu.Unlock()
}

func (s *server) spawn(ctx context.Context) (*client, error) {
	cmd := exec.Command(s.cfg.Command, s.cfg.Args...)
	cmd.Dir = s.root
	env := os.Environ()
	for k, v := range s.cfg.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	c, err := newClient(cmd)
	if err != nil {
		return nil, err
	}
	c.onNotify = s.handleNotify
	c.onRequest = s.handleRequest

	var res struct {
		Capabilities struct {
			TextDocumentSync json.RawMessage `json:"textDocumentSync"`
		} `json:"capabilities"`
	}
	params := map[string]any{
		"processId":             os.Getpid(),
		"rootUri":               fileURI(s.root),
		"clientInfo":            map[string]any{"name": "copher", "version": version.Version},
		"capabilities":          clientCapabilities,
		"initializationOptions": map[string]any{},
	}
	if err := c.Call(ctx, "initialize", params, &res); err != nil {
		c.close()
		return nil, err
	}
	s.mu.Lock()
	s.syncKind = parseSyncKind(res.Capabilities.TextDocumentSync)
	s.opened = map[string]doc{}
	s.mu.Unlock()
	_ = c.Notify("initialized", map[string]any{})
	return c, nil
}

// sync pushes the current buffer text to the server, opening the file on first
// sight. Re-sending identical text is skipped: the server would recompute and
// we would wait for diagnostics that will not change.
func (s *server) sync(ctx context.Context, path, text string) error {
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	uri := fileURI(path)
	s.mu.Lock()
	kind := s.syncKind
	prev, open := s.opened[path]
	s.mu.Unlock()

	if !open {
		s.mu.Lock()
		s.opened[path] = doc{version: 1, text: text}
		s.mu.Unlock()
		return c.Notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri": uri, "languageId": languageID(path), "version": 1, "text": text,
			},
		})
	}
	if prev.text == text {
		return nil
	}
	version := prev.version + 1
	changes := []any{map[string]any{"text": text}}
	if kind == 2 {
		changes = []any{map[string]any{"range": wholeRange(prev.text), "text": text}}
	}
	s.mu.Lock()
	s.opened[path] = doc{version: version, text: text}
	s.mu.Unlock()
	return c.Notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": version},
		"contentChanges": changes,
	})
}

// format asks the server for whole-file edits. ok is false when the server has
// no formatter or returned nothing, in which case the caller falls back.
func (s *server) format(ctx context.Context, path, text string) (string, bool, error) {
	if err := s.sync(ctx, path, text); err != nil {
		return "", false, err
	}
	c, err := s.client(ctx)
	if err != nil {
		return "", false, err
	}
	var edits []TextEdit
	err = c.Call(ctx, "textDocument/formatting", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path)},
		"options":      map[string]any{"tabSize": 4, "insertSpaces": false},
	}, &edits)
	if err != nil || len(edits) == 0 {
		return "", false, err
	}
	out, ok := applyEdits(text, edits)
	return out, ok, nil
}

// collect waits for publishDiagnostics to go quiet for this file. A server that
// says nothing at all returns an empty slice after one quiet window, so a clean
// file costs milliseconds and an indexing one costs at most the wait budget.
func (s *server) collect(ctx context.Context, path string) []Diagnostic {
	uri := fileURI(path)
	s.mu.Lock()
	seen := s.stamp[uri]
	s.mu.Unlock()

	quiet := time.NewTimer(s.quiet)
	defer quiet.Stop()
	hard := time.NewTimer(s.wait)
	defer hard.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return s.read(uri)
		case <-hard.C:
			return s.read(uri)
		case <-quiet.C:
			s.mu.Lock()
			cur := s.stamp[uri]
			s.mu.Unlock()
			if cur != seen {
				seen = cur
				quiet.Reset(s.quiet)
				continue
			}
			return s.read(uri)
		case <-tick.C:
		}
	}
}

func (s *server) read(uri string) []Diagnostic {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Diagnostic, len(s.diag[uri]))
	copy(out, s.diag[uri])
	return out
}

// handleNotify stores published diagnostics; everything else is ignored.
func (s *server) handleNotify(method string, params json.RawMessage) {
	if method != "textDocument/publishDiagnostics" {
		return
	}
	var p struct {
		URI         string       `json:"uri"`
		Diagnostics []Diagnostic `json:"diagnostics"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(p.Diagnostics) == 0 {
		delete(s.diag, p.URI)
	} else {
		s.diag[p.URI] = p.Diagnostics
	}
	s.stamp[p.URI]++
}

// handleRequest answers server-initiated requests. An unanswered request wedges
// the server's writer, which would hang every later call on this process.
func (s *server) handleRequest(method string, params json.RawMessage) (json.RawMessage, *rpcError) {
	switch method {
	case "workspace/configuration":
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(params, &p)
		items := make([]any, len(p.Items))
		for i := range items {
			items[i] = nil
		}
		b, _ := json.Marshal(items)
		return b, nil
	case "client/registerCapability", "client/unregisterCapability",
		"window/workDoneProgress/create", "workspace/applyEdit":
		return nil, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "unsupported request"}
	}
}

var errBroken = fmt.Errorf("lsp: server unavailable")

// unavailable reports whether starting this server was abandoned.
func (s *server) unavailable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.givenUp
}

func (s *server) close() {
	s.mu.Lock()
	c := s.c
	s.c = nil
	s.mu.Unlock()
	if c != nil {
		c.close()
	}
}
