package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"copher/internal/lsp"
)

// GetFileOutline answers "what is in this file" without making the model pay for the
// whole of it. A two-thousand-line module read in full costs the context window and
// tells the model where the interesting part is only by the way; an outline is the
// index it actually wanted, with the line each name starts on so the next `read` can
// be aimed at a range instead of at the beginning.
type GetFileOutline struct{}

func (GetFileOutline) Name() string { return "get_file_outline" }
func (GetFileOutline) Description() string {
	return "List the names a file declares and the line each one starts at, so a large file can be read in the right place instead of whole. The language server answers when one covers the file; otherwise the text is scanned for declaration lines. The answer always names which of the two produced it, so a scanned list is never mistaken for a parsed one. Directories are not outlined: use list_dir."
}
func (GetFileOutline) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"path":{"type":"string","description":"The file to outline"}},"required":["path"]}`)
}

// Mutating is false: an outline reads a file and reports what is in it, so it
// belongs in the parallel read-only wave beside read and grep.
func (GetFileOutline) Mutating() bool { return false }

func (GetFileOutline) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Path == "" {
		return "read", nil, nil
	}
	return "read", []string{a.Path}, nil
}

// maxOutline bounds one answer. A list past this point is no longer an index but a
// second copy of the file, and the note says how many were left out so a model knows
// the file is denser than the screen shows.
const maxOutline = 200

// outlineEntry is one line of the answer, from either source. Line is 1-based and
// Depth is the nesting to indent it by, so a method sits under its class.
type outlineEntry struct {
	Line  int
	Kind  string
	Name  string
	Depth int
}

type outlineArgs struct {
	Path string `json:"path"`
}

func (GetFileOutline) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a outlineArgs
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(a.Path) == "" {
		return Result{}, fmt.Errorf("path is required")
	}
	p, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, p); err != nil {
		return Result{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return Result{}, fmt.Errorf("outline %s: %w", relPath(env, p), err)
	}
	if st.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory; use list_dir to see what it holds", relPath(env, p))
	}
	if st.Size() > 10<<20 {
		return Result{}, fmt.Errorf("file is too large to outline (%d bytes); use grep for the name you are after", st.Size())
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return Result{}, fmt.Errorf("outline %s: %w", relPath(env, p), err)
	}
	if isBinary(data) {
		return Result{}, fmt.Errorf("%s looks binary (%s, %d bytes); an outline needs text", relPath(env, p), st.Mode(), st.Size())
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	ext := strings.ToLower(filepath.Ext(p))

	// The server is asked first: it answers from the parsed tree, which is what the
	// nesting and the kind names mean. Why it could not be asked is kept either way,
	// because "no server" and "a server that found nothing" are different facts and
	// both change how much to trust the list below.
	var entries []outlineEntry
	var notes []string
	source := "text scan"
	fromServer := false
	m := env.LSP
	switch {
	case m == nil:
		notes = append(notes, "no language server is wired to this session")
	case !m.Enabled():
		notes = append(notes, "language servers are disabled (lsp.enabled)")
	case !m.Supports(ext):
		notes = append(notes, "no language server is configured for "+extOrName(ext))
	default:
		syms, err := m.Symbols(ctx, lsp.Query{Path: p})
		switch {
		case err != nil:
			notes = append(notes, "the language server for "+extOrName(ext)+" could not be consulted: "+err.Error())
		case len(syms) == 0:
			notes = append(notes, "the server reported no symbols in it")
		default:
			entries = flattenSymbols(syms)
			source = "language server (" + extOrName(ext) + ")"
			fromServer = true
		}
	}

	if fromServer {
		return Result{Output: clamp(env, renderOutline(env, p, lines, source, notes, entries), 50<<10)}, nil
	}

	// The scan is honest about being a scan: it matches the lines declarations are
	// written on, so a name inside a string can appear and an unusual spelling can be
	// missed. The server may still be installed for the file type and simply have
	// nothing to say about an unsaved buffer, so its reason rides along.
	entries = scanOutline(ext, lines)
	if len(entries) == 0 {
		if !hasOutlineRules(ext) {
			notes = append(notes, "no declaration patterns for "+extOrName(ext)+": read the file with offset and limit")
		}
	} else {
		notes = append(notes, "matched from declaration lines, not parsed: names inside strings can appear and unusual spellings can be missed")
	}
	return Result{Output: clamp(env, renderOutline(env, p, lines, source, notes, entries), 50<<10)}, nil
}

// renderOutline writes one answer for either source, so the list looks the same and
// only the source line says where it came from.
func renderOutline(env *Env, p string, lines []string, source string, notes []string, entries []outlineEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Outline of %s (%d lines), from %s:\n", relPath(env, p), len(lines), source)
	for _, n := range notes {
		fmt.Fprintf(&b, "(%s)\n", n)
	}
	shown := entries
	if len(shown) > maxOutline {
		shown = shown[:maxOutline]
	}
	for _, e := range shown {
		kind := ""
		if e.Kind != "" {
			kind = " (" + e.Kind + ")"
		}
		fmt.Fprintf(&b, "%6d  %s%s%s\n", e.Line, strings.Repeat("  ", e.Depth), e.Name, kind)
	}
	if len(entries) > maxOutline {
		fmt.Fprintf(&b, "… %d more not shown; read from line %d for the rest\n",
			len(entries)-maxOutline, shown[maxOutline-1].Line)
	}
	if len(entries) == 0 {
		b.WriteString("Nothing to list; read the file itself to see what is in it.")
	} else {
		b.WriteString("Read a range with the read tool (offset/limit) using these line numbers.")
	}
	return strings.TrimSpace(b.String())
}

// flattenSymbols turns the server's tree into the same list a text scan produces, so
// one renderer answers both sources. Six levels is as deep as the renderer draws,
// which is as deep as an index is still readable.
func flattenSymbols(syms []lsp.Symbol) []outlineEntry {
	var out []outlineEntry
	var walk func(list []lsp.Symbol, depth int)
	walk = func(list []lsp.Symbol, depth int) {
		depth = min(depth, 6)
		for _, s := range list {
			out = append(out, outlineEntry{Line: s.Line, Kind: s.Kind, Name: s.Name, Depth: depth})
			if len(s.Children) > 0 {
				walk(s.Children, depth+1)
			}
		}
	}
	walk(syms, 0)
	return out
}

// extOrName names what a server would have been needed for, in the words the answer
// uses: the extension, or the file itself for the ones without an extension.
func extOrName(ext string) string {
	if ext == "" {
		return "files without an extension"
	}
	return ext
}
