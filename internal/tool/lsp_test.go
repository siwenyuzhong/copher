package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/lsp"
)

func TestLspToolShapes(t *testing.T) {
	env := &Env{Workdir: t.TempDir()}
	if _, err := (Lsp{}).Execute(context.Background(), env, json.RawMessage(`{"op":"hover","path":"a.go"}`)); err == nil ||
		!strings.Contains(err.Error(), "no language server manager") {
		t.Fatalf("an Env without LSP should say so: %v", err)
	}

	env.LSP = lsp.New(&config.Config{})
	if _, err := (Lsp{}).Execute(context.Background(), env, json.RawMessage(`{"op":"nonsense"}`)); err == nil ||
		!strings.Contains(err.Error(), "unknown op") {
		t.Fatalf("an unknown op should name itself: %v", err)
	}
	if _, err := (Lsp{}).Execute(context.Background(), env, json.RawMessage(`{"op":"hover","path":"a.go"}`)); err == nil {
		t.Fatal("a disabled manager should refuse rather than answer empty")
	}
	if _, err := (Lsp{}).Execute(context.Background(), env, json.RawMessage(`{"op":"symbols"}`)); err == nil {
		t.Fatal("symbols with neither path nor query should say what is missing")
	}
}

func TestLspAuthorizesAsReadAndRenameAsEdit(t *testing.T) {
	action, res, err := (Lsp{}).Authorize(json.RawMessage(`{"op":"definition","path":"a.go","line":1,"column":1}`))
	if err != nil || action != "read" || len(res) != 1 || res[0] != "a.go" {
		t.Fatalf("a query is a read of one file: %q %v %v", action, res, err)
	}
	if _, _, err := (Lsp{}).Authorize(json.RawMessage(`{"op":"hover"}`)); err != nil {
		t.Fatalf("a workspace question names no resource: %v", err)
	}
	action, res, err = (LspRename{}).Authorize(json.RawMessage(`{"path":"a.go","line":1,"column":1,"newName":"X"}`))
	if err != nil || action != "edit" || res[0] != "a.go" {
		t.Fatalf("a rename is an edit, which is what puts it in the undo journal: %q %v %v", action, res, err)
	}
	if (Lsp{}).Mutating() || !(LspRename{}).Mutating() {
		t.Fatal("only the rename may not run in parallel with the rest")
	}
	if _, _, err := (LspRename{}).Authorize(json.RawMessage(`{"line":1}`)); err == nil {
		t.Fatal("a rename with no path cannot be authorised")
	}
}

func TestFormatLocationsAndSymbols(t *testing.T) {
	env := &Env{Workdir: "/root"}
	locs := make([]lsp.Location, 0, 62)
	for i := 0; i < 62; i++ {
		locs = append(locs, lsp.Location{Path: "/root/a.go", Line: i + 1, Col: 1})
	}
	locs[0].Text = "func A() {"
	out := formatLocations("references", locs, env)
	if !strings.HasPrefix(out, "62 reference(s):") || !strings.Contains(out, "a.go:1:1  func A() {") {
		t.Fatalf("the count and the text are missing: %q", out[:120])
	}
	if !strings.Contains(out, "2 more, narrow the position") {
		t.Fatal("a capped list has to say how much it left out")
	}
	if !strings.Contains(formatLocations("definition", locs[:1], env), "1 definition(s)") {
		t.Fatal("a definition list should read as one")
	}

	var b strings.Builder
	writeSymbols(&b, []lsp.Symbol{{Name: "Top", Kind: "class", Line: 1, Path: "/root/x.go",
		Children: []lsp.Symbol{{Name: "Inner", Kind: "method", Line: 4}}}}, env, 0)
	got := b.String()
	if !strings.Contains(got, "Top (class) line 1 x.go") || !strings.Contains(got, "  Inner (method) line 4") {
		t.Fatalf("the tree lost its indentation or its path: %q", got)
	}
}

func TestLspQueryResolvesRelativePaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir}
	q, err := lspArgs{Path: "sub/a.go", Line: 3, Column: 4}.query(env)
	if err != nil {
		t.Fatal(err)
	}
	if q.Path != filepath.Join(dir, "sub", "a.go") || q.Line != 3 || q.Col != 4 {
		t.Fatalf("a relative path should resolve against the session directory: %+v", q)
	}
}

func TestLspRenameAppliesAndReports(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(a, []byte("old text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, LSP: lsp.New(&config.Config{})}
	if _, err := (LspRename{}).Execute(context.Background(), env,
		json.RawMessage(`{"path":"a.txt","line":1,"column":1,"newName":"x"}`)); err == nil {
		t.Fatal("a disabled manager must not report a rename it did not do")
	}
	if _, err := (LspRename{}).Execute(context.Background(), env, json.RawMessage(`{}`)); err == nil {
		t.Fatal("a rename with no path should be refused before the manager is asked")
	}
	if _, err := os.Stat(a); err != nil {
		t.Fatalf("refusing must still leave the file alone: %v", err)
	}
}
