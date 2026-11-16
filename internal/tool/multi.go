package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
)

// MultiEdit applies a list of exact replacements to one file as a single
// operation: either every edit matches and the file is written once, or nothing
// is written at all.
type MultiEdit struct{}

func (MultiEdit) Name() string { return "multi_edit" }
func (MultiEdit) Description() string {
	return "Apply several exact replacements to one file in order. All of them are matched in memory before the file is written, so a failing edit leaves the original untouched. Prefer this over repeated edit calls on the same file."
}
func (MultiEdit) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"path":{"type":"string"},"edits":{"type":"array","items":{"type":"object","properties":{"oldString":{"type":"string"},"newString":{"type":"string"},"replaceAll":{"type":"boolean"}},"required":["oldString","newString"]}}},"required":["path","edits"]}`)
}
func (MultiEdit) Mutating() bool { return true }

// Authorize reports the same action and resource as edit, which is what lets a
// multi-edit inherit both the permission rules and the undo journal.
func (m MultiEdit) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "edit", []string{a.Path}, nil
}

func (MultiEdit) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Path  string `json:"path"`
		Edits []struct {
			OldString  string `json:"oldString"`
			NewString  string `json:"newString"`
			ReplaceAll bool   `json:"replaceAll"`
		} `json:"edits"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Path == "" {
		return Result{}, fmt.Errorf("path is required")
	}
	if len(a.Edits) == 0 {
		return Result{}, fmt.Errorf("edits must not be empty")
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

	text := string(data)
	total := 0
	for i, e := range a.Edits {
		next, count, err := replaceIn(fmt.Sprintf("%s (edit %d/%d)", a.Path, i+1, len(a.Edits)), text, e.OldString, e.NewString, e.ReplaceAll)
		if err != nil {
			return Result{}, err
		}
		text, total = next, total+count
	}

	formatted, note := applyFormat(ctx, env, p, []byte(text))
	out := fmt.Sprintf("Updated %s (%d edits, %d replacement%s).", relPath(env, p), len(a.Edits), total, plural(total))
	if note != "" {
		out += "\n" + note
	}
	if err := atomicWrite(p, formatted, info.Mode()); err != nil {
		return Result{}, err
	}
	return Result{Output: out}, nil
}
