package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func multiInput(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMultiEditAppliesInOrder(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(p, []byte("alpha beta gamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := multiInput(t, map[string]any{
		"path": "f.txt",
		"edits": []map[string]any{
			{"oldString": "alpha", "newString": "AAA"},
			// Only matches after the first edit landed, so the result proves the
			// edits are sequential rather than each matched against the original.
			{"oldString": "AAA beta", "newString": "X"},
		},
	})
	res, err := (MultiEdit{}).Execute(context.Background(), &Env{Workdir: dir, Root: dir}, in)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "X gamma\n" {
		t.Fatalf("file = %q", got)
	}
	if !strings.Contains(res.Output, "2 edits") || !strings.Contains(res.Output, "2 replacements") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestMultiEditWritesNothingWhenAnEditFails(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	orig := "keep me\n"
	if err := os.WriteFile(p, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	in := multiInput(t, map[string]any{
		"path": "f.txt",
		"edits": []map[string]any{
			{"oldString": "keep", "newString": "drop"},
			{"oldString": "not here", "newString": "never"},
		},
	})
	_, err := (MultiEdit{}).Execute(context.Background(), &Env{Workdir: dir, Root: dir}, in)
	if err == nil {
		t.Fatal("want an error from the unmatched second edit")
	}
	if !strings.Contains(err.Error(), "edit 2/2") {
		t.Fatalf("error should name the failing edit: %v", err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != orig {
		t.Fatalf("file changed: %q", got)
	}
}

func TestMultiEditAuthorizesAsEdit(t *testing.T) {
	// The whole point of reporting the edit action: multi_edit inherits the edit
	// permission rules and the undo journal without either being taught about it.
	in := multiInput(t, map[string]any{
		"path":  "a/b.txt",
		"edits": []map[string]any{{"oldString": "x", "newString": "y"}},
	})
	action, resources, err := (MultiEdit{}).Authorize(in)
	if err != nil {
		t.Fatal(err)
	}
	if action != "edit" {
		t.Fatalf("action = %q, want edit", action)
	}
	if len(resources) != 1 || resources[0] != "a/b.txt" {
		t.Fatalf("resources = %v", resources)
	}
	if !(MultiEdit{}).Mutating() {
		t.Fatal("multi_edit must be mutating")
	}
}

func TestMultiEditReplaceAllAndCRLF(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "crlf.txt")
	if err := os.WriteFile(p, []byte("one\r\ntwo\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := multiInput(t, map[string]any{
		"path": "crlf.txt",
		"edits": []map[string]any{
			{"oldString": "one", "newString": "1"},
			{"oldString": "two", "newString": "2", "replaceAll": true},
		},
	})
	if _, err := (MultiEdit{}).Execute(context.Background(), &Env{Workdir: dir, Root: dir}, in); err != nil {
		t.Fatalf("execute: %v", err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "1\r\n2\r\n" {
		t.Fatalf("file = %q, want CRLF preserved", got)
	}
}

func TestMultiEditRejectsEmptyEdits(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := multiInput(t, map[string]any{"path": "f.txt", "edits": []map[string]any{}})
	if _, err := (MultiEdit{}).Execute(context.Background(), &Env{Workdir: dir, Root: dir}, in); err == nil {
		t.Fatal("want an error for an empty edit list")
	}
}

func TestTruncateNamesTheSpilledFile(t *testing.T) {
	long := strings.Repeat("x", 1000)
	plain := Truncate(long, 100, nil)
	if len(plain) != 100 {
		t.Fatalf("plain length = %d, want the result inside its own budget", len(plain))
	}
	if !strings.Contains(plain, "bytes truncated") || !strings.HasPrefix(plain, "xxx") {
		t.Fatalf("plain = %q", plain)
	}
	// A tool clamps its own output and the engine clamps the result: the second
	// pass must be a no-op, or the note gets chopped and a second blob lands.
	again := Truncate(plain, 100, func(string) string {
		t.Fatal("an already truncated result must not spill again")
		return "/never"
	})
	if again != plain {
		t.Fatalf("not idempotent: %q", again)
	}
	if len(Truncate(long, 0, nil)) != 1000 {
		t.Fatal("max 0 must not truncate")
	}
	spilled := Truncate(long, 100, func(string) string { return "/state/blobs/ab/abcd" })
	if !strings.Contains(spilled, "full output: /state/blobs/ab/abcd") || len(spilled) != 100 {
		t.Fatalf("spilled = %q (len %d)", spilled, len(spilled))
	}
	// A spill that cannot write must not lose the truncation notice.
	if got := Truncate(long, 100, func(string) string { return "" }); !strings.Contains(got, "bytes truncated") {
		t.Fatalf("failed spill = %q", got)
	}
	// The count in the notice is what was really dropped, not what was left over
	// before the notice took its own share of the budget.
	body := strings.ReplaceAll(plain, "x", "")
	claimed, err := strconv.Atoi(strings.Trim(strings.Fields(body)[1], "()"))
	if err != nil {
		t.Fatalf("notice = %q", body)
	}
	if dropped := len(long) - (len(plain) - len(body)); dropped != claimed {
		t.Fatalf("notice claims %d dropped, actually %d", claimed, dropped)
	}
	// A preview of something longer is not the full text: spilling it again would
	// name a file that cannot deliver what the new notice promises.
	shrunk := Truncate(plain, 90, func(string) string {
		t.Fatal("a preview must not be spilled")
		return "/never"
	})
	if len(shrunk) != 90 || !strings.Contains(shrunk, "bytes truncated") {
		t.Fatalf("preview clamped again = %q", shrunk)
	}
}
