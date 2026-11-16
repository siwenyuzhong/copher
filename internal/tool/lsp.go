package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"copher/internal/lsp"
)

// Lsp asks a language server the questions a text search cannot answer: where a
// symbol is actually defined rather than merely mentioned, what refers to it, and
// what the compiler thinks it is.
type Lsp struct{}

func (Lsp) Name() string { return "lsp" }
func (Lsp) Description() string {
	return "Ask a language server about code. op=definition finds where the symbol at path:line:column is declared, references lists the places that use it, hover returns its signature and documentation, symbols lists what one file declares (or searches the workspace by name when only query is given). Positions are 1-based: line 1, column 1 is the first character. A server that is not installed answers with why, and grep is the fallback."
}
func (Lsp) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"op":{"type":"string","enum":["definition","references","hover","symbols"]},
		"path":{"type":"string"},
		"line":{"type":"integer"},"column":{"type":"integer"},
		"query":{"type":"string","description":"symbol name for a workspace-wide symbols search"},
		"includeDeclaration":{"type":"boolean","description":"count the definition itself among references"}},
		"required":["op"]}`)
}
func (Lsp) Mutating() bool { return false }

func (Lsp) Authorize(in json.RawMessage) (string, []string, error) {
	var a lspArgs
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Path == "" {
		return "read", nil, nil
	}
	return "read", []string{a.Path}, nil
}

type lspArgs struct {
	Op                 string `json:"op"`
	Path               string `json:"path"`
	Line               int    `json:"line"`
	Column             int    `json:"column"`
	NewName            string `json:"newName"`
	Query              string `json:"query"`
	IncludeDeclaration bool   `json:"includeDeclaration"`
}

func (Lsp) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a lspArgs
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	m := env.LSP
	if m == nil {
		return Result{}, fmt.Errorf("no language server manager is wired to this session")
	}
	q, err := a.query(env)
	if err != nil {
		return Result{}, err
	}
	switch a.Op {
	case "definition", "references":
		var locs []lsp.Location
		if a.Op == "definition" {
			locs, err = m.Definition(ctx, q)
		} else {
			locs, err = m.References(ctx, q)
		}
		if err != nil {
			return Result{}, err
		}
		if len(locs) == 0 {
			return Result{Output: fmt.Sprintf("the server found no %s for %s",
				map[string]string{"definition": "definition", "references": "reference"}[a.Op], where(a))}, nil
		}
		return Result{Output: formatLocations(a.Op, locs, env)}, nil
	case "hover":
		text, err := m.Hover(ctx, q)
		if err != nil {
			return Result{}, err
		}
		if strings.TrimSpace(text) == "" {
			return Result{Output: "the server has nothing to say about " + where(a)}, nil
		}
		return Result{Output: text}, nil
	case "symbols":
		syms, err := m.Symbols(ctx, q)
		if err != nil {
			return Result{}, err
		}
		if len(syms) == 0 {
			return Result{Output: "no symbols found"}, nil
		}
		var b strings.Builder
		writeSymbols(&b, syms, env, 0)
		return Result{Output: strings.TrimRight(b.String(), "\n")}, nil
	default:
		return Result{}, fmt.Errorf("unknown op %q: use definition, references, hover or symbols", a.Op)
	}
}

// LspRename is the write half, kept separate so the four read-only questions stay
// parallelisable while a rename is journalled and undone as one edit.
type LspRename struct{}

func (LspRename) Name() string { return "lsp_rename" }
func (LspRename) Description() string {
	return "Rename the symbol at path:line:column across every file the language server says refers to it. Prefer this over searching and editing by hand: a server knows which of the matching spellings are the same symbol. Returns the files it rewrote."
}
func (LspRename) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"path":{"type":"string"},"line":{"type":"integer"},"column":{"type":"integer"},
		"newName":{"type":"string"}},"required":["path","line","column","newName"]}`)
}
func (LspRename) Mutating() bool { return true }

// Authorize reports every file the server says it will touch, so the permission
// prompt and the undo snapshot cover the whole edit set rather than only the file
// the cursor was in.
func (LspRename) Authorize(in json.RawMessage) (string, []string, error) {
	var a lspArgs
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Path == "" {
		return "", nil, fmt.Errorf("path is required")
	}
	return "edit", []string{a.Path}, nil
}

func (LspRename) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a lspArgs
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	m := env.LSP
	if m == nil {
		return Result{}, fmt.Errorf("no language server manager is wired to this session")
	}
	q, err := a.query(env)
	if err != nil {
		return Result{}, err
	}
	edits, err := m.Rename(ctx, q)
	if err != nil {
		return Result{}, err
	}
	var b strings.Builder
	total := 0
	for path, list := range edits {
		fmt.Fprintf(&b, "%s: %d edit(s)\n", relPath(env, path), len(list))
		total += len(list)
	}
	done, applyErr := m.Apply(edits)
	out := fmt.Sprintf("renamed to %s: %d edit(s) across %d of %d file(s)\n%s",
		q.NewName, total, len(done), len(edits), strings.TrimRight(b.String(), "\n"))
	if applyErr != nil {
		return Result{Output: out}, applyErr
	}
	return Result{Output: out}, nil
}

func (a lspArgs) query(env *Env) (lsp.Query, error) {
	q := lsp.Query{
		Line: a.Line, Col: a.Column, NewName: a.NewName, Query: a.Query,
		IncludeDeclaration: a.IncludeDeclaration,
	}
	if a.Path != "" {
		p, err := resolve(env, a.Path)
		if err != nil {
			return q, err
		}
		q.Path = p
	}
	return q, nil
}

func where(a lspArgs) string {
	if a.Path == "" {
		return "that position"
	}
	if a.Line > 0 {
		return fmt.Sprintf("%s:%d:%d", filepath.Base(a.Path), a.Line, a.Column)
	}
	return a.Path
}

// formatLocations lists what a search found, capped so a symbol referenced four
// hundred times still leaves the model a path to follow rather than a wall.
func formatLocations(op string, locs []lsp.Location, env *Env) string {
	const limit = 60
	var b strings.Builder
	fmt.Fprintf(&b, "%d %s(s):\n", len(locs), locationWord(op))
	for i, l := range locs {
		if i >= limit {
			fmt.Fprintf(&b, "… %d more, narrow the position to see them\n", len(locs)-limit)
			break
		}
		if l.Text != "" {
			fmt.Fprintf(&b, "%s:%d:%d  %s\n", relPath(env, l.Path), l.Line, l.Col, l.Text)
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d\n", relPath(env, l.Path), l.Line, l.Col)
	}
	return strings.TrimRight(b.String(), "\n")
}

func locationWord(op string) string {
	if op == "definition" {
		return "definition"
	}
	return "reference"
}

func writeSymbols(b *strings.Builder, syms []lsp.Symbol, env *Env, depth int) {
	const limit = 200
	for i, s := range syms {
		if depth == 0 && i >= limit {
			fmt.Fprintf(b, "%s… %d more\n", strings.Repeat("  ", depth), len(syms)-limit)
			return
		}
		where := ""
		if s.Path != "" {
			where = " " + relPath(env, s.Path)
		}
		fmt.Fprintf(b, "%s%s (%s) line %d%s\n", strings.Repeat("  ", depth), s.Name, s.Kind, s.Line, where)
		if len(s.Children) > 0 {
			writeSymbols(b, s.Children, env, depth+1)
		}
	}
}
