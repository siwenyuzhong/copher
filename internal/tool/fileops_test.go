package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fileOpsCall(t *testing.T, tu Tool, dir string, v any) (Result, error) {
	t.Helper()
	return tu.Execute(context.Background(), &Env{Workdir: dir, Root: dir}, multiInput(t, v))
}

func TestDeleteFileRemovesTheFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := fileOpsCall(t, DeleteFile{}, dir, map[string]any{"path": "a.txt"})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("the file is still there: %v", err)
	}
	if res.Output != "Deleted a.txt." {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestDeleteFileReportsTheEditAction(t *testing.T) {
	// The whole safety story depends on this: reporting "edit" is what puts a
	// deletion behind plan mode's hard deny and into the undo journal.
	action, paths, err := (DeleteFile{}).Authorize(multiInput(t, map[string]any{"path": "a.txt"}))
	if err != nil {
		t.Fatal(err)
	}
	if action != "edit" || len(paths) != 1 || paths[0] != "a.txt" {
		t.Fatalf("authorize = %q %v", action, paths)
	}
	if !(DeleteFile{}).Mutating() {
		t.Fatal("deleting a file is mutating")
	}
	if _, _, err := (DeleteFile{}).Authorize(multiInput(t, map[string]any{})); err == nil {
		t.Fatal("a path is required")
	}
}

func TestDeleteFileRefusesDirectories(t *testing.T) {
	// The journal snapshots file content, not trees, so a directory deletion
	// could never be undone. The tool has to say so rather than half-do it.
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := fileOpsCall(t, DeleteFile{}, dir, map[string]any{"path": "sub"})
	if err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("a directory was deleted or the refusal said the wrong thing: %v", err)
	}
	if _, err := os.Stat(sub); err != nil {
		t.Fatalf("the directory should still exist: %v", err)
	}
	if _, err := fileOpsCall(t, DeleteFile{}, dir, map[string]any{"path": "missing.txt"}); err == nil {
		t.Fatal("deleting a file that is not there must fail loudly")
	}
}

func TestMoveFileRenamesAndCreatesParents(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(src, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := fileOpsCall(t, MoveFile{}, dir, map[string]any{"path": "a.txt", "to": "nested/b.txt"})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("the source is still there")
	}
	got, err := os.ReadFile(filepath.Join(dir, "nested", "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "alpha\n" {
		t.Fatalf("moved content = %q", got)
	}
	if res.Output != "Moved a.txt to nested/b.txt." {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestMoveFileProtectsTheDestination(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"a.txt": "alpha\n", "b.txt": "beta\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fileOpsCall(t, MoveFile{}, dir, map[string]any{"path": "a.txt", "to": "b.txt"}); err == nil {
		t.Fatal("an existing destination was replaced without being asked to")
	} else if !strings.Contains(err.Error(), "overwrite") {
		t.Fatalf("the refusal did not say how to force it: %v", err)
	}
	if _, err := fileOpsCall(t, MoveFile{}, dir, map[string]any{"path": "a.txt", "to": "b.txt", "overwrite": true}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "alpha\n" {
		t.Fatalf("destination holds %q", got)
	}
	// A directory as destination is a different mistake: the model meant to move
	// into it and has to name the file it wants there.
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fileOpsCall(t, MoveFile{}, dir, map[string]any{"path": "c.txt", "to": "d"}); err == nil {
		t.Fatal("a directory accepted as destination")
	}
	if _, err := fileOpsCall(t, MoveFile{}, dir, map[string]any{"path": "d", "to": "e"}); err == nil {
		t.Fatal("a directory moved as source")
	}
	if _, err := fileOpsCall(t, MoveFile{}, dir, map[string]any{"path": "a.txt", "to": "a.txt"}); err == nil {
		t.Fatal("moving a file onto itself is not a move")
	}
}

func TestMoveFileAuthorizesBothEnds(t *testing.T) {
	action, paths, err := (MoveFile{}).Authorize(multiInput(t, map[string]any{"path": "a.txt", "to": "b.txt"}))
	if err != nil {
		t.Fatal(err)
	}
	if action != "edit" || strings.Join(paths, ",") != "a.txt,b.txt" {
		t.Fatalf("authorize = %q %v", action, paths)
	}
	if _, _, err := (MoveFile{}).Authorize(multiInput(t, map[string]any{"path": "a.txt"})); err == nil {
		t.Fatal("a destination is required")
	}
}

func TestListDirShowsOneLevelByDefault(t *testing.T) {
	dir := t.TempDir()
	write := func(p, body string) {
		t.Helper()
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("b.txt", "hello")
	write("a.go", "package x")
	write("deep/c.go", "package y")
	write(".hidden", "x")
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := fileOpsCall(t, ListDir{}, dir, map[string]any{"path": "."})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out := res.Output
	if !strings.HasPrefix(out, "Directory .:") {
		t.Fatalf("output = %q", out)
	}
	// Directories sort first, and a nested level is not shown unless asked.
	if strings.Index(out, "deep/") > strings.Index(out, "a.go") {
		t.Fatalf("directories do not come first: %q", out)
	}
	if strings.Contains(out, "c.go") {
		t.Fatalf("depth 1 descended anyway: %q", out)
	}
	if strings.Contains(out, ".hidden") || strings.Contains(out, "node_modules") {
		t.Fatalf("skipped entries leaked: %q", out)
	}
	if !strings.Contains(out, "b.txt  (5 bytes)") {
		t.Fatalf("file size missing: %q", out)
	}
	if !strings.Contains(out, "(1 hidden entries skipped") {
		t.Fatalf("the hidden count is missing: %q", out)
	}

	res, err = fileOpsCall(t, ListDir{}, dir, map[string]any{"path": ".", "depth": 2, "includeHidden": true})
	if err != nil {
		t.Fatalf("deep execute: %v", err)
	}
	out = res.Output
	if !strings.Contains(out, ".hidden") || !strings.Contains(out, "  c.go") {
		t.Fatalf("depth 2 or includeHidden did not take: %q", out)
	}
}

func TestListDirRejectsFilesAndPointsToRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fileOpsCall(t, ListDir{}, dir, map[string]any{"path": "a.txt"}); err == nil {
		t.Fatal("a file was listed as a directory")
	}
	if action, _, err := (ListDir{}).Authorize(multiInput(t, map[string]any{"path": "sub"})); err != nil || action != "read" {
		t.Fatalf("authorize = %q %v", action, err)
	}
	if (ListDir{}).Mutating() {
		t.Fatal("listing a directory does not change it")
	}
}

// One tool per shape: a directory is list_dir's job, and read says so instead of
// returning a second, worse directory listing.
func TestReadRejectsDirectoryAndPointsToListDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := fileOpsCall(t, Read{}, dir, map[string]any{"path": "sub"})
	if err == nil {
		t.Fatal("read listed a directory instead of refusing it")
	}
	if !strings.Contains(err.Error(), "list_dir") {
		t.Fatalf("error should name the tool that can: %v", err)
	}
	if _, err := fileOpsCall(t, Read{}, dir, map[string]any{"path": "."}); err == nil {
		t.Fatal("the working directory itself was read as a file")
	}
}

func TestListDirEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := fileOpsCall(t, ListDir{}, dir, map[string]any{"path": "empty"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "(empty)") {
		t.Fatalf("output = %q", res.Output)
	}
}

func TestReadManyReadsEveryFileInOrder(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"a.txt": "alpha\nbeta\n", "b.txt": "one\ntwo\nthree\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := fileOpsCall(t, ReadMany{}, dir, map[string]any{"paths": []string{"a.txt", "b.txt"}})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out := res.Output
	if strings.Index(out, "=== a.txt ===") > strings.Index(out, "=== b.txt ===") {
		t.Fatalf("batch order lost: %q", out)
	}
	if !strings.Contains(out, "     1\talpha") || !strings.Contains(out, "     2\tbeta") {
		t.Fatalf("line numbers missing: %q", out)
	}
}

func TestReadManySkipsProblemsWithoutFailingTheBatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "img.png"), []byte("\x89PNG\x1a\n\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := fileOpsCall(t, ReadMany{}, dir, map[string]any{
		"paths": []string{"missing.txt", "sub", "img.png", "a.txt"}})
	if err != nil {
		t.Fatalf("one unreadable file must not fail the batch: %v", err)
	}
	out := res.Output
	for _, want := range []string{"skipped: a directory", "skipped: binary", "no such file"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q missing from %q", want, out)
		}
	}
	if !strings.Contains(out, "alpha") {
		t.Fatalf("the readable file was lost: %q", out)
	}
	// All bad: an error, because a silent empty answer reads like a successful
	// look at nothing in particular.
	if _, err := fileOpsCall(t, ReadMany{}, dir, map[string]any{"paths": []string{"missing.txt"}}); err == nil {
		t.Fatal("a batch that read nothing must say so as an error")
	}
}

func TestReadManyTruncatesAndBounds(t *testing.T) {
	dir := t.TempDir()
	var long strings.Builder
	for i := 0; i < 600; i++ {
		long.WriteString("line\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(long.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := fileOpsCall(t, ReadMany{}, dir, map[string]any{"paths": []string{"big.txt"}, "limit": 3})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "3 of 601 lines, truncated (read with offset=4") {
		t.Fatalf("truncation note missing: %q", res.Output)
	}
	paths := make([]string, 40)
	for i := range paths {
		paths[i] = "big.txt"
	}
	if _, err := fileOpsCall(t, ReadMany{}, dir, map[string]any{"paths": paths}); err == nil {
		t.Fatal("an oversized batch was accepted")
	}
	if _, _, err := (ReadMany{}).Authorize(multiInput(t, map[string]any{"paths": []string{}})); err == nil {
		t.Fatal("an empty batch is not a read")
	}
	action, resources, err := (ReadMany{}).Authorize(multiInput(t, map[string]any{"paths": []string{"a.txt", "b.txt"}}))
	if err != nil || action != "read" || len(resources) != 2 {
		t.Fatalf("authorize = %q %v %v", action, resources, err)
	}
}

func TestFileOpsSchemasAreObjects(t *testing.T) {
	// A schema the provider cannot parse costs the whole turn, so each new tool
	// is checked to at least be valid JSON with a declared type.
	for _, tu := range []Tool{DeleteFile{}, MoveFile{}, ListDir{}, ReadMany{}, GetDiagnostics{}} {
		var s map[string]any
		if err := json.Unmarshal(tu.Schema(), &s); err != nil {
			t.Fatalf("%s schema: %v", tu.Name(), err)
		}
		if s["type"] != "object" {
			t.Fatalf("%s schema is not an object: %v", tu.Name(), s["type"])
		}
		if tu.Description() == "" {
			t.Fatalf("%s has no description", tu.Name())
		}
	}
}
