package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// maxDiagFiles bounds one diagnostics call. It matches the limit the LSP
// manager already holds itself to: past a handful of files a type-error cascade
// tells the model less than fixing the first one does.
const maxDiagFiles = 8

// maxDiagEntries bounds how many directory entries are looked at while
// expanding, so a stray path at the top of a huge tree cannot turn one call
// into a full walk of the disk.
const maxDiagEntries = 2000

// GetDiagnostics asks the language servers what they already know about
// existing files. The write tools attach diagnostics after a change lands, but
// a model that wants to know whether a package compiles before touching it had
// no door: this is that door, and it changes nothing.
type GetDiagnostics struct{}

func (GetDiagnostics) Name() string { return "get_diagnostics" }
func (GetDiagnostics) Description() string {
	return "Report the errors and warnings a language server sees for existing files, without editing them. Name files, or directories to check the files inside them (depth up to 3). The answer always says how many files a server actually looked at, so silence never means \"never examined\" — for file types no server covers, run the project's own build or test command."
}
func (GetDiagnostics) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"paths":{"type":"array","items":{"type":"string"},"description":"Files or directories (max 16). Defaults to the working directory."},
		"depth":{"type":"integer","description":"Levels to descend into directories (default 1, max 3)"}}}`)
}
func (GetDiagnostics) Mutating() bool { return false }

func (GetDiagnostics) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Paths []string `json:"paths"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if len(a.Paths) == 0 {
		return "read", nil, nil
	}
	return "read", a.Paths, nil
}

type diagArgs struct {
	Paths []string `json:"paths"`
	Depth int      `json:"depth"`
}

// diagDir is one directory still to expand, with the level it sits at.
type diagDir struct {
	path  string
	depth int
}

func (GetDiagnostics) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a diagArgs
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	m := env.LSP
	if m == nil {
		return Result{}, fmt.Errorf("no language server manager is wired to this session")
	}
	if !m.Enabled() {
		return Result{}, fmt.Errorf("language servers are disabled; set lsp.enabled true to use this tool")
	}
	if a.Depth <= 0 {
		a.Depth = 1
	}
	if a.Depth > 3 {
		a.Depth = 3
	}
	inputs := a.Paths
	if len(inputs) == 0 {
		inputs = []string{"."}
	}
	if len(inputs) > 16 {
		return Result{}, fmt.Errorf("too many paths (%d); the limit is 16 — narrow a directory or name the files", len(inputs))
	}

	// A file named explicitly is kept even when no server covers it, so the
	// answer can say so; a file discovered inside a directory is only collected
	// when a server could read it, because an unsupported neighbour would
	// otherwise eat the eight-file budget of the files that matter.
	var files, uncovered []string
	seen := map[string]bool{}
	add := func(p string, fromDir bool) bool {
		if seen[p] {
			return len(files) < maxDiagFiles
		}
		seen[p] = true
		if !m.Supports(filepath.Ext(p)) {
			if !fromDir {
				uncovered = append(uncovered, relPath(env, p))
			}
			return len(files) < maxDiagFiles
		}
		if len(files) >= maxDiagFiles {
			return false
		}
		files = append(files, p)
		return len(files) < maxDiagFiles
	}

	full := false
	budget := maxDiagEntries
	for _, raw := range inputs {
		p, err := resolve(env, raw)
		if err != nil {
			return Result{}, err
		}
		if err := checkExternal(ctx, env, p); err != nil {
			return Result{}, err
		}
		st, err := os.Stat(p)
		if err != nil {
			return Result{}, fmt.Errorf("diagnostics %s: %w", relPath(env, p), err)
		}
		if !st.IsDir() {
			if !add(p, false) {
				full = true
			}
			continue
		}
		queue := []diagDir{{path: p, depth: 1}}
		for len(queue) > 0 && !full {
			cur := queue[0]
			queue = queue[1:]
			entries, err := os.ReadDir(cur.path)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if budget <= 0 {
					full = true
					break
				}
				budget--
				name := e.Name()
				if name == ".git" || name == "node_modules" {
					continue
				}
				if e.IsDir() {
					// Hidden trees are caches and history, not source.
					if cur.depth < a.Depth && !strings.HasPrefix(name, ".") {
						queue = append(queue, diagDir{path: filepath.Join(cur.path, name), depth: cur.depth + 1})
					}
					continue
				}
				cand := filepath.Join(cur.path, name)
				if !add(cand, true) {
					full = true
					break
				}
			}
		}
	}

	if len(files) == 0 {
		if len(uncovered) > 0 {
			return Result{}, fmt.Errorf("no language server covers %s; run the project's own build or test command for these",
				strings.Join(clipList(uncovered), ", "))
		}
		return Result{}, fmt.Errorf("these directories hold no files a language server reads; check they contain source, or name the files")
	}

	text, checked := m.Problems(ctx, env.Workdir, files, "Problems:")
	var b strings.Builder
	switch {
	case text != "":
		fmt.Fprintf(&b, "%d file(s) checked by a language server.\n%s\n", checked, text)
	case checked > 0:
		fmt.Fprintf(&b, "No errors or warnings in the %d file(s) a language server checked.\n", checked)
	default:
		// Every candidate was installed nowhere or died on startup. Saying
		// "clean" here would be the one answer worse than silence.
		b.WriteString("No language server could be consulted: none of the candidates for these file types is installed, or they failed to start. grep and the project's build command are the fallback.\n")
	}
	if checked > 0 && checked < len(files) {
		fmt.Fprintf(&b, "(%d of the %d files were skipped by the server: unsupported, unreadable, or too large)\n",
			len(files)-checked, len(files))
	}
	if len(uncovered) > 0 {
		fmt.Fprintf(&b, "(no server covers these: %s)\n", strings.Join(clipList(uncovered), ", "))
	}
	if full {
		b.WriteString("(more files were found past the limit of 8; name the files or narrow the directory to see the rest)\n")
	}
	return Result{Output: clamp(env, strings.TrimSpace(b.String()), 50<<10)}, nil
}

// clipList keeps a list of names readable in a one-line note.
func clipList(list []string) []string {
	if len(list) <= 6 {
		return list
	}
	out := append([]string{}, list[:6]...)
	return append(out, fmt.Sprintf("… %d more", len(list)-6))
}
