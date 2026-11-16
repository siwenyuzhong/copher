package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The file-lifecycle tools (delete, move) report the same "edit" action as
// write/edit/patch/multi_edit. That is the whole integration: the permission
// engine covers them with existing rules, plan mode's hard deny reaches them,
// acceptEdits relaxes them, the wave planner treats their paths as file sets,
// and the engine snapshots both ends into the undo journal before they run —
// so a deletion is restored with its content and mode, and a move undoes back
// to its origin. Directories are deliberately out of scope: readState journals
// file content, not trees, and a silently un-undoable group is the failure
// mode this project refuses to have.

// ---------------------------------------------------------------- delete_file

// DeleteFile removes a single file.
type DeleteFile struct{}

func (DeleteFile) Name() string { return "delete_file" }
func (DeleteFile) Description() string {
	return "Delete one file. Undoable: /undo restores its content and permissions. Directories are rejected; remove those with shell."
}
func (DeleteFile) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
}
func (DeleteFile) Mutating() bool { return true }
func (DeleteFile) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Path == "" {
		return "", nil, fmt.Errorf("path is required")
	}
	return "edit", []string{a.Path}, nil
}
func (DeleteFile) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path string `json:"path"`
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
		return Result{}, fmt.Errorf("delete %s: %w", relPath(env, p), err)
	}
	if st.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory; delete files with this tool, directories with shell", relPath(env, p))
	}
	if err := os.Remove(p); err != nil {
		return Result{}, err
	}
	return Result{Output: fmt.Sprintf("Deleted %s.", relPath(env, p))}, nil
}

// ---------------------------------------------------------------- move_file

// MoveFile renames a single file within or into the workspace.
type MoveFile struct{}

func (MoveFile) Name() string { return "move_file" }
func (MoveFile) Description() string {
	return "Move (rename) one file. Permission and undo cover both ends: /undo puts the file back where it came from and removes the destination. An existing destination is refused unless overwrite is true. Directories are rejected; move those with shell."
}
func (MoveFile) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string","description":"Source file"},"to":{"type":"string","description":"Destination path"},"overwrite":{"type":"boolean","description":"Replace an existing destination"}},"required":["path","to"]}`)
}
func (MoveFile) Mutating() bool { return true }
func (MoveFile) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
		To   string `json:"to"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Path == "" || a.To == "" {
		return "", nil, fmt.Errorf("path and to are required")
	}
	return "edit", []string{a.Path, a.To}, nil
}
func (MoveFile) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path      string `json:"path"`
		To        string `json:"to"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	src, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	dst, err := resolve(env, a.To)
	if err != nil {
		return Result{}, err
	}
	if src == dst {
		return Result{}, fmt.Errorf("source and destination are the same file")
	}
	if err := checkExternal(ctx, env, src); err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, dst); err != nil {
		return Result{}, err
	}
	st, err := os.Stat(src)
	if err != nil {
		return Result{}, fmt.Errorf("move %s: %w", relPath(env, src), err)
	}
	if st.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory; move files with this tool, directories with shell", relPath(env, src))
	}
	if dt, err := os.Stat(dst); err == nil {
		if dt.IsDir() {
			return Result{}, fmt.Errorf("%s is a directory; name the full destination path", relPath(env, dst))
		}
		if !a.Overwrite {
			return Result{}, fmt.Errorf("%s already exists; pass overwrite to replace it", relPath(env, dst))
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return Result{}, err
	}
	if err := os.Rename(src, dst); err != nil {
		return Result{}, err
	}
	return Result{Output: fmt.Sprintf("Moved %s to %s.", relPath(env, src), relPath(env, dst))}, nil
}

// ---------------------------------------------------------------- list_dir

// ListDir walks a directory to a bounded depth.
type ListDir struct{}

func (ListDir) Name() string { return "list_dir" }
func (ListDir) Description() string {
	return "List the contents of a directory. depth=1 (default) shows one level, up to 5 gives a tree. Directories end with a slash. .git and node_modules are always skipped; other hidden entries need includeHidden."
}
func (ListDir) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string","description":"Directory to list (defaults to the working directory)"},"depth":{"type":"integer","description":"Levels to descend (default 1, max 5)"},"includeHidden":{"type":"boolean"},"limit":{"type":"integer","description":"Maximum entries (default 300)"}}}`)
}
func (ListDir) Mutating() bool { return false }
func (ListDir) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "read", []string{a.Path}, nil
}
func (ListDir) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path          string `json:"path"`
		Depth         int    `json:"depth"`
		IncludeHidden bool   `json:"includeHidden"`
		Limit         int    `json:"limit"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Depth <= 0 {
		a.Depth = 1
	}
	if a.Depth > 5 {
		a.Depth = 5
	}
	if a.Limit <= 0 || a.Limit > 2000 {
		a.Limit = 300
	}
	base, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, base); err != nil {
		return Result{}, err
	}
	st, err := os.Stat(base)
	if err != nil {
		return Result{}, fmt.Errorf("list %s: %w", relPath(env, base), err)
	}
	if !st.IsDir() {
		return Result{}, fmt.Errorf("%s is not a directory; use read for files", relPath(env, base))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Directory %s:\n", relPath(env, base))
	shown, hidden, full := 0, 0, false

	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if full {
			return
		}
		select {
		case <-ctx.Done():
			full = true
			return
		default:
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			fmt.Fprintf(&b, "%s! %s\n", strings.Repeat("  ", depth-1), err)
			return
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir() != entries[j].IsDir() {
				return entries[i].IsDir()
			}
			return entries[i].Name() < entries[j].Name()
		})
		for _, e := range entries {
			name := e.Name()
			if name == ".git" || name == "node_modules" {
				continue
			}
			if !a.IncludeHidden && strings.HasPrefix(name, ".") {
				hidden++
				continue
			}
			if shown >= a.Limit {
				full = true
				return
			}
			indent := strings.Repeat("  ", depth-1)
			if e.IsDir() {
				fmt.Fprintf(&b, "%s%s/\n", indent, name)
				shown++
				if depth < a.Depth {
					walk(filepath.Join(dir, name), depth+1)
				}
				continue
			}
			if info, err := e.Info(); err == nil {
				fmt.Fprintf(&b, "%s%s  (%d bytes)\n", indent, name, info.Size())
			} else {
				fmt.Fprintf(&b, "%s%s\n", indent, name)
			}
			shown++
		}
	}
	walk(base, 1)

	if full {
		fmt.Fprintf(&b, "... limit of %d entries reached\n", a.Limit)
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "(%d hidden entries skipped; pass includeHidden to see them)\n", hidden)
	}
	if shown == 0 && !full {
		b.WriteString("(empty)\n")
	}
	return Result{Output: clamp(env, b.String(), 50<<10)}, nil
}

// ---------------------------------------------------------------- read_many

// ReadMany reads several text files in one call.
type ReadMany struct{}

func (ReadMany) Name() string { return "read_many" }
func (ReadMany) Description() string {
	return "Read several text files in one call, with line numbers like read. Use it when you already know which files matter and would otherwise spend a round of tool calls per file. Directories, binaries and oversized files are reported in place and never fail the batch."
}
func (ReadMany) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"paths":{"type":"array","items":{"type":"string"},"description":"Files to read (max 32)"},"limit":{"type":"integer","description":"Maximum lines per file (default 500, max 2000)"}},"required":["paths"]}`)
}
func (ReadMany) Mutating() bool { return false }
func (ReadMany) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Paths []string `json:"paths"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if len(a.Paths) == 0 {
		return "", nil, fmt.Errorf("paths is required")
	}
	return "read", a.Paths, nil
}
func (ReadMany) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Paths []string `json:"paths"`
		Limit int      `json:"limit"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if len(a.Paths) == 0 {
		return Result{}, fmt.Errorf("paths is required")
	}
	if len(a.Paths) > 32 {
		return Result{}, fmt.Errorf("too many paths (%d); the limit is 32 — split the batch or use Code Mode", len(a.Paths))
	}
	if a.Limit <= 0 || a.Limit > 2000 {
		a.Limit = 500
	}

	var b strings.Builder
	ok := 0
	for _, raw := range a.Paths {
		select {
		case <-ctx.Done():
			b.WriteString("\n=== interrupted ===\n")
			return Result{}, ctx.Err()
		default:
		}
		fmt.Fprintf(&b, "\n=== %s ===\n", raw)
		p, err := resolve(env, raw)
		if err != nil {
			fmt.Fprintf(&b, "error: %v\n", err)
			continue
		}
		if err := checkExternal(ctx, env, p); err != nil {
			fmt.Fprintf(&b, "error: %v\n", err)
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(&b, "error: %v\n", err)
			continue
		}
		if st.IsDir() {
			b.WriteString("skipped: a directory (use list_dir)\n")
			continue
		}
		if st.Size() > 10<<20 {
			fmt.Fprintf(&b, "skipped: too large (%d bytes); use read with offset and limit\n", st.Size())
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintf(&b, "error: %v\n", err)
			continue
		}
		if isBinary(data) {
			fmt.Fprintf(&b, "skipped: binary (%d bytes)\n", st.Size())
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		n := len(lines)
		if n > a.Limit {
			n = a.Limit
		}
		for i := 0; i < n; i++ {
			line := lines[i]
			if len(line) > 2000 {
				line = line[:2000] + "…"
			}
			fmt.Fprintf(&b, "%6d\t%s\n", i+1, line)
		}
		if len(lines) > a.Limit {
			fmt.Fprintf(&b, "... %d of %d lines, truncated (read with offset=%d for the rest)\n", a.Limit, len(lines), a.Limit+1)
		}
		ok++
	}
	if ok == 0 {
		return Result{Output: strings.TrimLeft(b.String(), "\n")}, fmt.Errorf("no file in the batch could be read")
	}
	return Result{Output: clamp(env, strings.TrimLeft(b.String(), "\n"), 200<<10)}, nil
}
