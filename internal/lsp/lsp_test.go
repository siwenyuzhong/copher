package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/testenv"
)

// fakeServer speaks just enough LSP to exercise the client: initialize,
// didOpen/didChange, formatting, and publishDiagnostics that flag any line
// containing "bad". It also sends one server-initiated request, which the
// client must answer or the server would never publish.
//
// It runs as a child of the test binary (see TestMain), so the tests need no
// second executable.
func fakeServer() {
	stdin := bufio.NewReader(os.Stdin)
	write := func(m message) {
		body, _ := json.Marshal(m)
		fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	texts := map[string]string{}
	nextID := int64(1000)

	for {
		m, ok := readMessage(stdin)
		if !ok {
			return
		}
		switch m.Method {
		case "initialize":
			write(message{JSONRPC: "2.0", ID: m.ID, Result: marshal(map[string]any{
				"capabilities": map[string]any{
					"textDocumentSync":           map[string]any{"change": 2},
					"documentFormattingProvider": true,
				},
			})})
			// Prove server-initiated traffic is answered: no reply means the
			// loop below never runs and the test times out.
			req := message{JSONRPC: "2.0", ID: nextID, Method: "client/registerCapability",
				Params: marshal(map[string]any{"registrations": []any{}})}
			nextID++
			write(req)
		case "shutdown", "exit":
			if m.ID != 0 {
				write(message{JSONRPC: "2.0", ID: m.ID, Result: marshal(nil)})
			}
			return
		case "textDocument/didOpen", "textDocument/didChange":
			uri, text := docFrom(m.Params)
			texts[uri] = text
			var diags []Diagnostic
			for i, line := range strings.Split(text, "\n") {
				if strings.Contains(line, "bad") {
					diags = append(diags, Diagnostic{
						Range:    Range{Start: Position{Line: i, Character: 0}},
						Severity: 1, Message: "undefined: bad",
					})
				}
			}
			time.Sleep(120 * time.Millisecond)
			write(message{JSONRPC: "2.0", Method: "textDocument/publishDiagnostics",
				Params: marshal(map[string]any{"uri": uri, "diagnostics": diags})})
		case "textDocument/definition", "textDocument/references", "textDocument/hover",
			"textDocument/documentSymbol", "textDocument/rename", "workspace/symbol":
			write(message{JSONRPC: "2.0", ID: m.ID, Result: marshal(fakeAnswer(m.Method, m.Params, texts))})
		default:
			if m.ID != 0 && m.Method == "" {
				// A response to our request: publishing may continue.
				continue
			}
			if m.ID != 0 {
				uri := mURI(m.Params)
				edits := []TextEdit{{
					Range:   wholeRange(texts[uri]),
					NewText: strings.ReplaceAll(texts[uri], "  ", " "),
				}}
				write(message{JSONRPC: "2.0", ID: m.ID, Result: marshal(edits)})
			}
		}
	}
}

func marshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func docFrom(params json.RawMessage) (string, string) {
	var p struct {
		TextDocument struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
	}
	_ = json.Unmarshal(params, &p)
	uri := p.TextDocument.URI
	if uri == "" {
		uri = mURI(params)
	}
	if p.TextDocument.Text != "" {
		return uri, p.TextDocument.Text
	}
	if len(p.ContentChanges) > 0 {
		return uri, p.ContentChanges[0].Text
	}
	return uri, ""
}

func mURI(params json.RawMessage) string {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
	}
	_ = json.Unmarshal(params, &p)
	return p.TextDocument.URI
}

// fakeAnswer answers the navigation questions. The file name picks the shape, so
// one fake server covers the spellings a real one is allowed to use: a bare
// location as well as an array, a flat symbol list as well as a hierarchy.
func fakeAnswer(method string, params json.RawMessage, texts map[string]string) any {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position Position `json:"position"`
		NewName  string   `json:"newName"`
		Query    string   `json:"query"`
	}
	_ = json.Unmarshal(params, &p)
	uri := p.TextDocument.URI
	if uri == "" {
		uri = "file:///tmp/nowhere.fake"
	}
	// The position comes back in the hover text: the caller counts lines and
	// columns from 1, the protocol from 0, and this is where that is proven.
	switch method {
	case "textDocument/hover":
		return map[string]any{"contents": map[string]any{
			"kind": "markdown", "value": fmt.Sprintf("line %d char %d", p.Position.Line, p.Position.Character)}}
	case "textDocument/definition":
		if strings.Contains(uri, "single") {
			return map[string]any{"uri": uri, "range": Range{
				Start: Position{Line: 4, Character: 2}, End: Position{Line: 4, Character: 8}}}
		}
		if len(texts[uri]) == 0 {
			return nil
		}
		return []any{map[string]any{"targetUri": uri,
			"targetRange":          Range{Start: Position{Line: 1, Character: 0}, End: Position{Line: 1, Character: 3}},
			"targetSelectionRange": Range{Start: Position{Line: 1, Character: 0}, End: Position{Line: 1, Character: 3}}}}
	case "textDocument/references":
		var locs []any
		for i, line := range strings.Split(texts[uri], "\n") {
			if !strings.Contains(line, "use") {
				continue
			}
			locs = append(locs, map[string]any{"uri": uri, "range": Range{
				Start: Position{Line: i, Character: strings.Index(line, "use")},
				End:   Position{Line: i, Character: strings.Index(line, "use") + 3}}})
		}
		return locs
	case "textDocument/documentSymbol":
		return []any{map[string]any{"name": "Top", "kind": 5,
			"range": Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 9, Character: 0}},
			"children": []any{map[string]any{"name": "Inner", "kind": 6,
				"range": Range{Start: Position{Line: 2, Character: 1}, End: Position{Line: 4, Character: 0}}}}}}
	case "workspace/symbol":
		return []any{map[string]any{"name": p.Query, "kind": 12,
			"location": map[string]any{"uri": uri, "range": Range{Start: Position{Line: 7, Character: 0}}}}}
	case "textDocument/rename":
		other := strings.Replace(uri, "here", "there", 1)
		if other == uri {
			other = "file:///tmp/other.fake"
		}
		return map[string]any{
			"changes": map[string]any{uri: []TextEdit{{
				Range:   Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 4}},
				NewText: p.NewName}}},
			"documentChanges": []any{map[string]any{
				"textDocument": map[string]any{"uri": other},
				"edits": []TextEdit{{
					Range:   Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 4}},
					NewText: p.NewName}}}},
		}
	}
	return nil
}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "-fake-lsp" {
		fakeServer()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testManager(t *testing.T, ext string) *Manager {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		testenv.Skip(t, "the test binary cannot be located", "spawning an LSP server process")
		return nil
	}
	return newFakeManager(t, exe, ext)
}

func newFakeManager(t *testing.T, exe, ext string) *Manager {
	t.Helper()
	cfg := &config.Config{Workdir: t.TempDir(), LSP: config.LSP{
		Enabled: true, Format: true,
		Servers: map[string]config.ServerList{
			"fake": {{Command: exe, Args: []string{"-fake-lsp"}, Extensions: []string{ext}}},
		},
		InitTimeout: 15 * time.Second, WaitTimeout: 3 * time.Second, Quiet: 200 * time.Millisecond,
	}}
	m := New(cfg)
	t.Cleanup(m.Close)
	return m
}

func TestFormatAndDiagnostics(t *testing.T) {
	m := testManager(t, ".fake")
	path := filepath.Join(m.workdir, "a.fake")

	in := []byte("func f() {\n\t  x := 1\n}\n")
	out, note := m.Format(context.Background(), path, in)
	if !strings.Contains(string(out), " x := 1") || strings.Contains(string(out), "  x := 1") {
		t.Fatalf("formatting did not collapse the double space: %q (note %q)", out, note)
	}
	if !strings.HasPrefix(note, "formatted by ") {
		t.Fatalf("the note should name the server: %q", note)
	}

	// Diagnostics reads what actually landed on disk, so the write has to happen
	// for real before asking what the server thinks of it.
	dirty := "line one\nbad thing here\n"
	out2, _ := m.Format(context.Background(), path, []byte(dirty))
	if err := os.WriteFile(path, out2, 0o644); err != nil {
		t.Fatal(err)
	}
	text := m.Diagnostics(context.Background(), m.workdir, []string{filepath.Base(path)})
	if !strings.Contains(text, "undefined: bad") {
		t.Fatalf("diagnostics missing the published error: %q", text)
	}
	if !strings.Contains(text, fmt.Sprintf("%s:2:1 error", filepath.Base(path))) {
		t.Fatalf("diagnostics should carry a file:line:col, got %q\n(content %q)", text, out2)
	}
}

func TestCleanFileSettlesFast(t *testing.T) {
	m := testManager(t, ".fake")
	path := filepath.Join(m.workdir, "b.fake")
	_, _ = m.Format(context.Background(), path, []byte("nothing wrong\n"))
	start := time.Now()
	if text := m.Diagnostics(context.Background(), m.workdir, []string{path}); text != "" {
		t.Fatalf("expected no diagnostics, got %q", text)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a clean file should settle quickly, took %s", d)
	}
}

func TestMissingBinaryDegrades(t *testing.T) {
	cfg := &config.Config{Workdir: t.TempDir(), LSP: config.LSP{
		Enabled: true, Format: true,
		Servers: map[string]config.ServerList{
			"nope": {{Command: "definitely-not-installed-xyz", Extensions: []string{".fake"}}},
		},
		InitTimeout: time.Second, WaitTimeout: time.Second, Quiet: 50 * time.Millisecond,
	}}
	m := New(cfg)
	defer m.Close()
	src := []byte("leave me alone\n")
	out, _ := m.Format(context.Background(), filepath.Join(m.workdir, "x.fake"), src)
	if string(out) != string(src) {
		t.Fatalf("content changed without a server: %q", out)
	}
	if text := m.Diagnostics(context.Background(), m.workdir, []string{"x.fake"}); text != "" {
		t.Fatalf("no server should mean no diagnostics: %q", text)
	}
}

// Problems reports how many files a server actually looked at, which is the
// number a diagnostics tool needs to tell "clean" from "never examined".
func TestProblemsCountsWhatWasChecked(t *testing.T) {
	m := testManager(t, ".fake")
	dirty := filepath.Join(m.workdir, "c.fake")
	if err := os.WriteFile(dirty, []byte("bad thing here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, checked := m.Problems(context.Background(), m.workdir, []string{filepath.Base(dirty)}, "Custom header:")
	if checked != 1 {
		t.Fatalf("a server looked at the file, so checked should be 1: %d", checked)
	}
	if !strings.HasPrefix(text, "Custom header:") || !strings.Contains(text, "undefined: bad") {
		t.Fatalf("text = %q", text)
	}

	clean := filepath.Join(m.workdir, "d.fake")
	if err := os.WriteFile(clean, []byte("nothing wrong\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, checked = m.Problems(context.Background(), m.workdir, []string{filepath.Base(clean)}, "Custom header:"); text != "" || checked != 1 {
		t.Fatalf("a clean file should answer with no text and one check: %q %d", text, checked)
	}
}

// With a configured server that is not installed, the count stays at zero. An
// empty answer alone would read as "the code is fine", which is the lie this
// count exists to prevent.
func TestProblemsWithoutAServerChecksNothing(t *testing.T) {
	cfg := &config.Config{Workdir: t.TempDir(), LSP: config.LSP{
		Enabled: true,
		Servers: map[string]config.ServerList{
			"nope": {{Command: "definitely-not-installed-xyz", Extensions: []string{".fake"}}},
		},
		InitTimeout: time.Second, WaitTimeout: time.Second, Quiet: 50 * time.Millisecond,
	}}
	m := New(cfg)
	defer m.Close()
	if !m.Enabled() {
		t.Fatal("a config with enabled true must report itself enabled")
	}
	if !m.Supports(".fake") || !m.Supports("fake") || m.Supports(".txt") {
		t.Fatal("Supports should follow the configured extensions")
	}
	path := filepath.Join(m.workdir, "e.fake")
	if err := os.WriteFile(path, []byte("bad thing here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, checked := m.Problems(context.Background(), m.workdir, []string{path}, "Custom header:"); text != "" || checked != 0 {
		t.Fatalf("no server should mean no checks: %q %d", text, checked)
	}
	disabled := New(&config.Config{Workdir: m.workdir})
	if disabled.Enabled() || disabled.Supports(".fake") {
		t.Fatal("a manager nobody enabled should claim nothing")
	}
	if text, checked := disabled.Problems(context.Background(), m.workdir, []string{path}, ""); text != "" || checked != 0 {
		t.Fatalf("a disabled manager answered %q for %d files", text, checked)
	}
}

func TestGofmtFallback(t *testing.T) {
	testenv.Binary(t, "gofmt", "the formatter fallback that runs an external binary")
	cfg := &config.Config{Workdir: t.TempDir(), LSP: config.LSP{
		Enabled: true, Format: true,
		Servers:     map[string]config.ServerList{},
		Formatters:  map[string][]string{},
		WaitTimeout: 2 * time.Second, Quiet: 50 * time.Millisecond,
	}}
	m := New(cfg)
	defer m.Close()

	out, note := m.Format(context.Background(), filepath.Join(m.workdir, "main.go"),
		[]byte("package main\nfunc main(){println( 1 )}\n"))
	if !strings.Contains(string(out), "println(1)") || !strings.Contains(string(out), "package main\n\n") {
		t.Fatalf("gofmt did not run: %q / %q", out, note)
	}

	broken := "package main\nfunc main(){\n"
	out2, note2 := m.Format(context.Background(), filepath.Join(m.workdir, "bad.go"), []byte(broken))
	if string(out2) != broken {
		t.Fatalf("a file gofmt rejects must keep its bytes: %q", out2)
	}
	if !strings.Contains(note2, "bad.go") {
		t.Fatalf("the note should quote the parser: %q", note2)
	}
}

func TestOffsetUsesUTF16Units(t *testing.T) {
	text := "let s = \"你好\"\nnext\n"
	got, ok := offset(text, Position{Line: 0, Character: 11})
	if !ok || text[got] != '"' {
		t.Fatalf("offset landed on %q (ok %v)", text[got], ok)
	}
	// A trailing newline opens an empty final line, which is where the
	// whole-document range legitimately ends.
	end := wholeRange(text)
	if end.End.Line != 2 || end.End.Character != 0 {
		t.Fatalf("whole range came back as %v", end)
	}
}

func TestApplyEditsRejectsStaleRanges(t *testing.T) {
	text := "aaa\nbbb\nccc\n"
	if _, good := applyEdits(text, []TextEdit{{
		Range: Range{Start: Position{Line: 2}, End: Position{Line: 2, Character: 3}}, NewText: "x",
	}}); !good {
		t.Fatal("a sane edit should apply")
	}
	if out, bad := applyEdits(text, []TextEdit{{
		Range: Range{Start: Position{Line: 9}, End: Position{Line: 10}}, NewText: "x",
	}}); bad {
		t.Fatalf("a range past the buffer should be rejected, got %q", out)
	}
}
