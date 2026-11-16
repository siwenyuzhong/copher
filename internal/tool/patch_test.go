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

func TestPatchAddUpdateDelete(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.txt"), []byte("remove me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, Root: dir, Config: &config.Config{}}

	body := `*** Begin Patch
*** Add File: new.txt
+one
+two
*** Update File: hello.txt
@@
 hello
-world
+there
*** Delete File: old.txt
*** End Patch`
	in, _ := json.Marshal(map[string]string{"patchText": body})
	if _, err := (Patch{}).Execute(context.Background(), env, in); err != nil {
		t.Fatalf("execute: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello\nthere\n" {
		t.Fatalf("hello.txt = %q", got)
	}
	added, err := os.ReadFile(filepath.Join(dir, "new.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(added) != "one\ntwo\n" {
		t.Fatalf("new.txt = %q", added)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old.txt still exists")
	}
}

func TestPatchRejectsBadHunk(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, Root: dir, Config: &config.Config{}}
	body := `*** Begin Patch
*** Update File: a.txt
@@
-missing
+present
*** End Patch`
	in, _ := json.Marshal(map[string]string{"patchText": body})
	_, err := (Patch{}).Execute(context.Background(), env, in)
	if err == nil || !strings.Contains(err.Error(), "hunk") {
		t.Fatalf("expected hunk error, got %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(data) != "alpha\n" {
		t.Fatalf("file changed after failed patch: %q", data)
	}
}

func TestPatchAuthorizeListsPaths(t *testing.T) {
	body := `*** Begin Patch
*** Update File: a.go
@@
-a
+b
*** Add File: b.go
+c
*** End Patch`
	in, _ := json.Marshal(map[string]string{"patchText": body})
	action, paths, err := (Patch{}).Authorize(in)
	if err != nil {
		t.Fatal(err)
	}
	if action != "edit" {
		t.Fatalf("action = %q", action)
	}
	if len(paths) != 2 || paths[0] != "a.go" || paths[1] != "b.go" {
		t.Fatalf("paths = %#v", paths)
	}
}
