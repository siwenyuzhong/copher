package tool

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"copher/internal/core"
)

// ---------------------------------------------------------------- read

// Read reads a text file.
type Read struct{}

func (Read) Name() string { return "read" }
func (Read) Description() string {
	return "Read a text file with line numbers. Supports offset and limit for large files. Directories are not read: use list_dir."
}
func (Read) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string","description":"File path"},"offset":{"type":"integer","description":"1-based first line"},"limit":{"type":"integer","description":"Maximum lines (default 2000)"}},"required":["path"]}`)
}
func (Read) Mutating() bool { return false }
func (Read) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "read", []string{a.Path}, nil
}
func (Read) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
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
		return Result{}, fmt.Errorf("read %s: %w", a.Path, err)
	}
	if st.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory; use list_dir to see what it holds", relPath(env, p))
	}
	if st.Size() > 10<<20 {
		return Result{}, fmt.Errorf("file is too large (%d bytes); use grep or read with a narrower path", st.Size())
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return Result{}, err
	}
	if isBinary(data) {
		return Result{}, fmt.Errorf("%s looks binary (%s, %d bytes); binary reads are not supported here. For a picture, a scanned PDF, or a PDF whose text you want, call inspect_file with the same path", relPath(env, p), st.Mode(), st.Size())
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if a.Offset <= 0 {
		a.Offset = 1
	}
	if a.Limit <= 0 || a.Limit > 2000 {
		a.Limit = 2000
	}
	start := a.Offset - 1
	if start >= len(lines) {
		return Result{Output: fmt.Sprintf("%s has %d lines; offset %d is past the end", relPath(env, p), len(lines), a.Offset)}, nil
	}
	end := start + a.Limit
	if end > len(lines) {
		end = len(lines)
	}
	var b strings.Builder
	for i := start; i < end; i++ {
		line := lines[i]
		if len(line) > 2000 {
			line = line[:2000] + "…"
		}
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, line)
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "\n... %d more lines (use offset=%d)\n", len(lines)-end, end+1)
	}
	return Result{Output: clamp(env, b.String(), 50<<10)}, nil
}

func isBinary(data []byte) bool {
	n := len(data)
	if n > 8192 {
		n = 8192
	}
	for i := 0; i < n; i++ {
		if data[i] == 0 {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- glob

// Glob finds paths by pattern.
type Glob struct{}

func (Glob) Name() string { return "glob" }
func (Glob) Description() string {
	return "Find files by glob pattern, for names rather than contents: **/*.go reaches every level, a pattern without ** matches one directory. .git is always skipped and other hidden paths need hidden=true. 100 paths by default and the answer says when it stopped, so widen limit or narrow the pattern rather than assuming the list was complete. No match is reported as \"No files matched\", which is an answer about the pattern, not about the repository."
}
func (Glob) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory to search, relative to the working directory"},"hidden":{"type":"boolean"},"limit":{"type":"integer"}},"required":["pattern"]}`)
}
func (Glob) Mutating() bool { return false }
func (Glob) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Pattern string `json:"pattern"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "glob", []string{a.Pattern}, nil
}
func (Glob) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Hidden  bool   `json:"hidden"`
		Limit   int    `json:"limit"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Pattern == "" {
		return Result{}, fmt.Errorf("pattern is required")
	}
	if a.Limit <= 0 || a.Limit > 1000 {
		a.Limit = 100
	}
	base, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, base); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var matches []string
	if filepath.IsAbs(a.Pattern) {
		matches, err = doublestar.FilepathGlob(a.Pattern)
	} else {
		matches, err = doublestar.Glob(deadlineFS{os.DirFS(base), ctx}, a.Pattern, doublestar.WithFilesOnly())
	}
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, globStopped(env, base)
		}
		return Result{}, err
	}
	// doublestar swallows an unreadable directory as "skip it", which would let
	// a cut-short walk report "No files matched" — an answer about a tree the
	// walk never finished. The deadline is the tool's own promise, so the tool
	// checks it itself: a spent budget is reported as stopped, not as empty.
	if ctx.Err() != nil {
		return Result{}, globStopped(env, base)
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		select {
		case <-ctx.Done():
			return Result{}, globStopped(env, base)
		default:
		}
		rel := m
		if !filepath.IsAbs(m) {
			rel = filepath.Join(base, m)
		}
		rel = relPath(env, rel)
		if strings.Contains(rel, "/.git/") || strings.HasPrefix(rel, ".git/") {
			continue
		}
		if !a.Hidden && isHiddenPath(rel) {
			continue
		}
		out = append(out, rel)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return Result{Output: "No files matched."}, nil
	}
	truncated := false
	if len(out) > a.Limit {
		out = out[:a.Limit]
		truncated = true
	}
	msg := strings.Join(out, "\n")
	if truncated {
		msg += fmt.Sprintf("\n... limited to %d results", a.Limit)
	}
	return Result{Output: msg}, nil
}

// deadlineFS lets the walk itself obey the budget. Without it doublestar
// traverses the entire tree before the first deadline check, so one model aiming
// `**/remote.hosts` at a home directory pins the tool call for minutes — past a
// user's click on stop too, because a tool that never reads its context never
// hears the turn ending under it.
type deadlineFS struct {
	base fs.FS
	ctx  context.Context
}

func (d deadlineFS) stop() error {
	if err := d.ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (d deadlineFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := d.stop(); err != nil {
		return nil, err
	}
	return fs.ReadDir(d.base, name)
}

func (d deadlineFS) Stat(name string) (fs.FileInfo, error) {
	if err := d.stop(); err != nil {
		return nil, err
	}
	return fs.Stat(d.base, name)
}

func (d deadlineFS) Open(name string) (fs.File, error) {
	if err := d.stop(); err != nil {
		return nil, err
	}
	return d.base.Open(name)
}

// globStopped says what the model can act on: the tree was too large for one
// budget, so the answer is a narrower root, not a longer wait.
func globStopped(env *Env, base string) error {
	return fmt.Errorf("glob stopped at its scan budget: %s is too large a tree to search this way — narrow the path (a project directory, not a home directory) or the pattern", relPath(env, base))
}

func isHiddenPath(p string) bool {
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.HasPrefix(part, ".") && part != "." && part != ".." {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- grep

// Grep searches file contents.
type Grep struct{}

func (Grep) Name() string { return "grep" }
func (Grep) Description() string {
	return "Search file contents with a regular expression, or with literal=true for text that contains regex characters. Returns path, line number and the matching line; 100 matches by default, so a report that hit the cap is not the whole answer. Matching is smart-case unless caseSensitive=true, and include filters file names (*.go). ripgrep answers when it is installed and skips .gitignore, hidden files, node_modules and .copher; the built-in walk does not, so a search without ripgrep can return hits from a directory the repository ignores."
}
func (Grep) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"},"include":{"type":"string","description":"Glob filter such as *.go"},"literal":{"type":"boolean"},"caseSensitive":{"type":"boolean"},"limit":{"type":"integer"}},"required":["pattern"]}`)
}
func (Grep) Mutating() bool { return false }
func (Grep) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Pattern string `json:"pattern"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "grep", []string{a.Pattern}, nil
}
func (Grep) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a grepInput
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Pattern == "" {
		return Result{}, fmt.Errorf("pattern is required")
	}
	if a.Limit <= 0 || a.Limit > 2000 {
		a.Limit = 100
	}
	base, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, base); err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if res, answered, err := grepRipgrep(ctx, env, a, base); answered {
		return res, err
	}
	return grepWalk(ctx, env, a, base)
}

// grepWalk is the built-in searcher: it reads every file itself, so a machine
// without ripgrep still gets results. Unlike the rg backend it does not consult
// .gitignore, because it has no idea what a repository is.
func grepWalk(ctx context.Context, env *Env, a grepInput, base string) (Result, error) {
	pat := a.Pattern
	if a.Literal {
		pat = regexp.QuoteMeta(pat)
	}
	if !a.CaseSensitive {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return Result{}, fmt.Errorf("invalid pattern: %w", err)
	}

	var b strings.Builder
	matches, files := 0, 0
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if d.IsDir() {
			name := d.Name()
			if path != base && (name == ".git" || name == "node_modules" || name == ".copher") {
				return filepath.SkipDir
			}
			return nil
		}
		rel := relPath(env, path)
		if a.Include != "" {
			ok, _ := doublestar.Match(a.Include, filepath.Base(path))
			if !ok {
				ok, _ = doublestar.Match(a.Include, rel)
				if !ok {
					return nil
				}
			}
		}
		info, err := d.Info()
		if err != nil || info.Size() > 4<<20 {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		head := make([]byte, 512)
		n, _ := f.Read(head)
		if isBinary(head[:n]) {
			f.Close()
			return nil
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			f.Close()
			return nil
		}
		files++
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		line := 0
		for sc.Scan() {
			line++
			text := sc.Text()
			if !re.MatchString(text) {
				continue
			}
			matches++
			if len(text) > 400 {
				text = text[:400] + "…"
			}
			fmt.Fprintf(&b, "%s:%d: %s\n", rel, line, strings.TrimSpace(text))
			if matches >= a.Limit {
				f.Close()
				return errLimit
			}
		}
		f.Close()
		return nil
	})
	if err != nil && err != errLimit && ctx.Err() == nil {
		return Result{}, err
	}
	if ctx.Err() != nil && matches == 0 {
		return Result{}, fmt.Errorf("grep timed out")
	}
	if matches == 0 {
		return Result{Output: fmt.Sprintf("No matches (searched %d files).", files)}, nil
	}
	msg := b.String()
	if matches >= a.Limit {
		msg += fmt.Sprintf("\n... limited to %d matches\n", a.Limit)
	}
	return Result{Output: msg}, nil
}

var errLimit = fmt.Errorf("limit reached")

// ---------------------------------------------------------------- edit

// Edit replaces exact text in a file.
type Edit struct{}

func (Edit) Name() string { return "edit" }
func (Edit) Description() string {
	return "Replace one exact fragment of a file. oldString is matched byte for byte, indentation included, and must appear exactly once unless replaceAll is true: no match and several matches are both reported as errors rather than guessed. Read the file before editing it. For several changes to one file use multi_edit, which matches them all before writing anything."
}
func (Edit) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string"},"oldString":{"type":"string"},"newString":{"type":"string"},"replaceAll":{"type":"boolean"}},"required":["path","oldString","newString"]}`)
}
func (Edit) Mutating() bool { return true }
func (Edit) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "edit", []string{a.Path}, nil
}
func (Edit) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path       string `json:"path"`
		OldString  string `json:"oldString"`
		NewString  string `json:"newString"`
		ReplaceAll bool   `json:"replaceAll"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.OldString == "" {
		return Result{}, fmt.Errorf("oldString must not be empty")
	}
	p, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, p); err != nil {
		return Result{}, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return Result{}, err
	}
	if info.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory", a.Path)
	}
	if info.Size() > 20<<20 {
		return Result{}, fmt.Errorf("file too large to edit (%d bytes)", info.Size())
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return Result{}, err
	}
	text, count, err := replaceIn(a.Path, string(data), a.OldString, a.NewString, a.ReplaceAll)
	if err != nil {
		return Result{}, err
	}
	formatted, note := applyFormat(ctx, env, p, []byte(text))
	out := fmt.Sprintf("Updated %s (%d replacement%s).", relPath(env, p), count, plural(count))
	if note != "" {
		out += "\n" + note
	}
	if err := atomicWrite(p, formatted, info.Mode()); err != nil {
		return Result{}, err
	}
	return Result{Output: out}, nil
}

// replaceIn applies one exact replacement to text. A file stored with CRLF line
// endings is matched by translating the needle, because the model always writes
// LF. It is the shared core of edit and multi_edit, so both report the same
// errors and both leave the untouched bytes exactly as they found them.
func replaceIn(label, text, oldStr, newStr string, replaceAll bool) (string, int, error) {
	if oldStr == "" {
		return "", 0, fmt.Errorf("oldString must not be empty")
	}
	if !strings.Contains(text, oldStr) && strings.Contains(text, "\r\n") {
		oldStr = strings.ReplaceAll(oldStr, "\n", "\r\n")
		newStr = strings.ReplaceAll(newStr, "\n", "\r\n")
	}
	count := strings.Count(text, oldStr)
	if count == 0 {
		return "", 0, fmt.Errorf("oldString was not found in %s", label)
	}
	if count > 1 && !replaceAll {
		return "", 0, fmt.Errorf("oldString matches %d times; include more context or set replaceAll", count)
	}
	if replaceAll {
		return strings.ReplaceAll(text, oldStr, newStr), count, nil
	}
	return strings.Replace(text, oldStr, newStr, 1), count, nil
}

// ---------------------------------------------------------------- write

// Write creates or fully replaces a file.
type Write struct{}

func (Write) Name() string { return "write" }
func (Write) Description() string {
	return "Create a file, or replace one entirely, making parent directories as needed. There is no diff and no warning: the bytes that were there are gone. Use it for a new file or for a genuine rewrite; for a change to code that already exists, read the file and use edit or multi_edit."
}
func (Write) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`)
}
func (Write) Mutating() bool { return true }
func (Write) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "edit", []string{a.Path}, nil
}
func (Write) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Path == "" {
		return Result{}, fmt.Errorf("path is required")
	}
	// A call whose content never arrived (a gateway cut the argument stream, a
	// malformed emission) must not land as an empty file: that silently destroys
	// whatever was there. An explicit "" is still a legitimate empty write.
	if a.Content == nil {
		return Result{}, fmt.Errorf("content is required — this call carried no content and wrote nothing; resend with the full content (or \"\" to empty the file)")
	}
	p, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, p); err != nil {
		return Result{}, err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		if st.IsDir() {
			return Result{}, fmt.Errorf("%s is a directory", a.Path)
		}
		mode = st.Mode()
	}
	formatted, note := applyFormat(ctx, env, p, []byte(*a.Content))
	out := fmt.Sprintf("Wrote %d bytes to %s.", len(formatted), relPath(env, p))
	if note != "" {
		out += "\n" + note
	}
	if err := atomicWrite(p, formatted, mode); err != nil {
		return Result{}, err
	}
	return Result{Output: out}, nil
}

// applyFormat gives the configured formatter a chance to rewrite bytes before
// they reach disk, and reports what it did for the tool output.
func applyFormat(ctx context.Context, env *Env, path string, data []byte) ([]byte, string) {
	if env == nil || env.Format == nil {
		return data, ""
	}
	return env.Format(ctx, path, data)
}

// atomicWrite is the workspace-facing caller of the shared atomic writer: a newly
// created directory keeps 0755 because a project's own folders are not private
// state, while the file mode is whatever the caller asked for.
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	return core.AtomicWrite(path, data, mode, 0o755)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
