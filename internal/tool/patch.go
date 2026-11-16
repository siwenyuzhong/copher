package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"copher/internal/core"
)

// Patch applies a multi-file patch.
type Patch struct{}

func (Patch) Name() string { return "patch" }
func (Patch) Description() string {
	return "Apply one patch across several files using *** Begin Patch / *** Add File / *** Update File / *** Delete File sections. Every file is read and every hunk matched before anything is written, so a patch that does not parse or does not fit leaves the tree as it was. Use it when one change genuinely spans files; for a single file, edit or multi_edit says what changed more plainly."
}
func (Patch) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"patchText":{"type":"string","description":"Patch body"}},"required":["patchText"]}`)
}
func (Patch) Mutating() bool { return true }
func (Patch) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		PatchText string `json:"patchText"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	ops, err := parsePatch(a.PatchText)
	if err != nil {
		return "", nil, err
	}
	var paths []string
	for _, op := range ops {
		paths = append(paths, op.path)
	}
	return "edit", sortedUnique(paths), nil
}
func (Patch) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		PatchText string `json:"patchText"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	ops, err := parsePatch(a.PatchText)
	if err != nil {
		return Result{}, err
	}
	if len(ops) == 0 {
		return Result{}, fmt.Errorf("patch contains no operations")
	}

	type change struct {
		path    string
		data    []byte
		mode    os.FileMode
		deleted bool
	}
	var changes []change
	for _, op := range ops {
		p, err := resolve(env, op.path)
		if err != nil {
			return Result{}, err
		}
		if err := checkExternal(ctx, env, p); err != nil {
			return Result{}, err
		}
		switch op.kind {
		case "add":
			mode := os.FileMode(0o644)
			if st, err := os.Stat(p); err == nil {
				if st.IsDir() {
					return Result{}, fmt.Errorf("%s is a directory", op.path)
				}
				mode = st.Mode()
			}
			changes = append(changes, change{path: p, data: []byte(strings.Join(op.added, "\n") + "\n"), mode: mode})
		case "delete":
			if _, err := os.Stat(p); err != nil {
				return Result{}, fmt.Errorf("delete %s: %w", op.path, err)
			}
			changes = append(changes, change{path: p, deleted: true})
		case "update":
			st, err := os.Stat(p)
			if err != nil {
				return Result{}, fmt.Errorf("update %s: %w", op.path, err)
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return Result{}, err
			}
			updated, err := applyHunks(string(data), op.hunks)
			if err != nil {
				return Result{}, fmt.Errorf("update %s: %w", op.path, err)
			}
			changes = append(changes, change{path: p, data: []byte(updated), mode: st.Mode()})
		}
	}

	// All validation succeeded; write.
	var summary []string
	for _, c := range changes {
		if c.deleted {
			if err := os.Remove(c.path); err != nil {
				return Result{}, err
			}
			summary = append(summary, "deleted "+relPath(env, c.path))
			continue
		}
		formatted, note := applyFormat(ctx, env, c.path, c.data)
		if err := atomicWrite(c.path, formatted, c.mode); err != nil {
			return Result{}, err
		}
		summary = append(summary, "wrote "+relPath(env, c.path))
		if note != "" {
			summary = append(summary, note)
		}
	}
	return Result{Output: strings.Join(summary, "\n")}, nil
}

type patchOp struct {
	kind  string
	path  string
	added []string
	hunks [][]string
}

func parsePatch(text string) ([]patchOp, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var ops []patchOp
	var cur *patchOp
	var hunk []string
	flushHunk := func() {
		if cur != nil && len(hunk) > 0 {
			cur.hunks = append(cur.hunks, hunk)
			hunk = nil
		}
	}
	begin := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "*** Begin Patch"):
			begin = true
			continue
		case strings.HasPrefix(trimmed, "*** End Patch"):
			flushHunk()
			if cur != nil {
				ops = append(ops, *cur)
				cur = nil
			}
			begin = false
			continue
		case strings.HasPrefix(trimmed, "*** Add File:"):
			flushHunk()
			if cur != nil {
				ops = append(ops, *cur)
			}
			cur = &patchOp{kind: "add", path: strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Add File:"))}
		case strings.HasPrefix(trimmed, "*** Delete File:"):
			flushHunk()
			if cur != nil {
				ops = append(ops, *cur)
			}
			cur = &patchOp{kind: "delete", path: strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Delete File:"))}
		case strings.HasPrefix(trimmed, "*** Update File:"):
			flushHunk()
			if cur != nil {
				ops = append(ops, *cur)
			}
			cur = &patchOp{kind: "update", path: strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Update File:"))}
		case strings.HasPrefix(trimmed, "*** Move to:"):
			// Move is represented as add+delete by callers; ignore the marker.
			continue
		case strings.HasPrefix(trimmed, "@@"):
			flushHunk()
			if cur == nil {
				return nil, fmt.Errorf("hunk outside a file section")
			}
		default:
			if cur == nil {
				if begin && trimmed == "" {
					continue
				}
				continue
			}
			if cur.kind == "add" {
				if strings.HasPrefix(line, "+") {
					cur.added = append(cur.added, strings.TrimPrefix(line, "+"))
				}
				continue
			}
			if cur.kind == "update" {
				if line == "" {
					hunk = append(hunk, " ")
				} else {
					hunk = append(hunk, line)
				}
			}
		}
	}
	flushHunk()
	if cur != nil {
		ops = append(ops, *cur)
	}
	for _, op := range ops {
		if op.path == "" {
			return nil, fmt.Errorf("patch section is missing a path")
		}
	}
	return ops, nil
}

func applyHunks(text string, hunks [][]string) (string, error) {
	lines := strings.Split(text, "\n")
	for _, h := range hunks {
		var oldSeq, newSeq []string
		for _, l := range h {
			if l == "" {
				continue
			}
			switch l[0] {
			case ' ':
				oldSeq = append(oldSeq, l[1:])
				newSeq = append(newSeq, l[1:])
			case '-':
				oldSeq = append(oldSeq, l[1:])
			case '+':
				newSeq = append(newSeq, l[1:])
			case '\\':
				// "\ No newline at end of file"
			default:
				return "", fmt.Errorf("invalid hunk line %q", l)
			}
		}
		if len(oldSeq) == 0 {
			// Pure addition: append at end.
			lines = append(lines, newSeq...)
			continue
		}
		idx := findSeq(lines, oldSeq)
		if idx < 0 {
			return "", fmt.Errorf("hunk context not found (%q...)", firstLine(oldSeq))
		}
		if findSeq(lines[idx+1:], oldSeq) >= 0 {
			return "", fmt.Errorf("hunk context is ambiguous (%q...)", firstLine(oldSeq))
		}
		tail := append([]string{}, lines[idx+len(oldSeq):]...)
		lines = append(lines[:idx], append(newSeq, tail...)...)
	}
	return strings.Join(lines, "\n"), nil
}

func findSeq(lines, seq []string) int {
	if len(seq) == 0 {
		return -1
	}
	for i := 0; i+len(seq) <= len(lines); i++ {
		ok := true
		for j := range seq {
			if lines[i+j] != seq[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func firstLine(seq []string) string {
	if len(seq) == 0 {
		return ""
	}
	s := seq[0]
	if len(s) > 80 {
		s = core.ClipBytes(s, 80)
	}
	return s
}
