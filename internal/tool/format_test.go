package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

// The writing tools hand their bytes to Env.Format before they land on disk, so
// a formatted file is what the model reads back on the next turn.
func TestWritesRunFormatter(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, Root: dir, Config: cfg, Format: func(_ context.Context, path string, content []byte) ([]byte, string) {
		if filepath.Ext(path) != ".txt" {
			return content, ""
		}
		return []byte(strings.ToUpper(string(content))), "formatted by fake"
	}}

	path := filepath.Join(dir, "a.txt")
	in, _ := json.Marshal(map[string]any{"path": path, "content": "hello"})
	res, err := Write{}.Execute(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "HELLO" {
		t.Fatalf("formatter was skipped, file holds %q", data)
	}
	if !strings.Contains(res.Output, "formatted by fake") {
		t.Fatalf("the note did not reach the model: %q", res.Output)
	}

	// edit and patch take the same route.
	edit, _ := json.Marshal(map[string]any{"path": path, "oldString": "HELLO", "newString": "hi"})
	res2, err := Edit{}.Execute(context.Background(), env, edit)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "HI" {
		t.Fatalf("edit skipped the formatter: %q", data)
	}
	if !strings.Contains(res2.Output, "formatted by fake") {
		t.Fatalf("edit lost the note: %q", res2.Output)
	}

	patch, _ := json.Marshal(map[string]any{"patchText": "*** Begin Patch\n*** Add File: b.txt\n+bye\n*** End Patch\n"})
	res3, err := Patch{}.Execute(context.Background(), env, patch)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(data) != "BYE\n" {
		t.Fatalf("patch skipped the formatter: %q", data)
	}
	if !strings.Contains(res3.Output, "formatted by fake") {
		t.Fatalf("patch lost the note: %q", res3.Output)
	}
}

// Without a formatter wired, the tools must behave exactly as before.
func TestWritesWithoutFormatter(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, Root: dir, Config: cfg}
	path := filepath.Join(dir, "plain.txt")
	in, _ := json.Marshal(map[string]any{"path": path, "content": "keep me"})
	if _, err := (Write{}).Execute(context.Background(), env, in); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "keep me" {
		t.Fatalf("unexpected content %q", data)
	}
}

// A write whose content field never arrived (a gateway cut the argument stream)
// must fail instead of silently replacing the file with zero bytes; an explicit
// empty string remains a legitimate way to empty a file.
func TestWriteWithoutContentWritesNothing(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, Root: dir, Config: cfg}
	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(map[string]any{"path": path})
	if _, err := (Write{}).Execute(context.Background(), env, in); err == nil {
		t.Fatal("write without content succeeded; it must refuse")
	}
	data, _ := os.ReadFile(path)
	if string(data) != "keep me" {
		t.Fatalf("refused write still touched the file: %q", data)
	}
	in, _ = json.Marshal(map[string]any{"path": path, "content": ""})
	if _, err := (Write{}).Execute(context.Background(), env, in); err != nil {
		t.Fatalf("explicit empty content must stay allowed: %v", err)
	}
	if data, _ := os.ReadFile(path); len(data) != 0 {
		t.Fatalf("explicit empty content did not empty the file: %q", data)
	}
}
