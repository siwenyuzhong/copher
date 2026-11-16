package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadCopyWritesTheBytesWhereAToolCanReachThem(t *testing.T) {
	dir := t.TempDir()
	rel, err := uploadCopy("notes.md", dir, []byte("hello from the upload"))
	if err != nil {
		t.Fatal(err)
	}
	if rel != ".copher/uploads/notes.md" {
		t.Fatalf("rel = %q", rel)
	}
	// A relative path is what the read tool wants: resolve() joins it onto the same
	// workdir this wrote into, so the two halves of the promise are checked here.
	got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("the copy is not where the prompt said it would be: %v", err)
	}
	if string(got) != "hello from the upload" {
		t.Fatalf("the copy holds %q", got)
	}
}

func TestUploadCopyNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	first, err := uploadCopy("spec.txt", dir, []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := uploadCopy("spec.txt", dir, []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if second == first || second != ".copher/uploads/spec-1.txt" {
		t.Fatalf("the second copy took %q after %q", second, first)
	}
	third, err := uploadCopy("spec.txt", dir, []byte("three"))
	if err != nil {
		t.Fatal(err)
	}
	if third != ".copher/uploads/spec-2.txt" {
		t.Fatalf("the third copy took %q", third)
	}
	for rel, want := range map[string]string{first: "one", second: "two", third: "three"} {
		if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); err != nil || string(got) != want {
			t.Fatalf("%s holds %q (%v), want %q", rel, got, err, want)
		}
	}
	// The extension survives the suffix, or a copied PDF stops looking like one.
	if rel, err := uploadCopy("a.pdf", dir, []byte("x")); err != nil || rel != ".copher/uploads/a.pdf" {
		t.Fatalf("rel = %q, err = %v", rel, err)
	}
	if rel, err := uploadCopy("a.pdf", dir, []byte("y")); err != nil || rel != ".copher/uploads/a-1.pdf" {
		t.Fatalf("rel = %q, err = %v", rel, err)
	}
}

func TestUploadCopyKeepsANameFromLeavingTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	// In order: two of these names ask for the same fallback file, so the expected
	// suffix depends on which was written first.
	for _, want := range []struct{ name, rel string }{
		{"../../etc/passwd", ".copher/uploads/passwd"},
		{"/etc/hosts", ".copher/uploads/hosts"},
		{".", ".copher/uploads/attachment"},
		{"", ".copher/uploads/attachment-1"},
	} {
		rel, err := uploadCopy(want.name, dir, []byte("payload"))
		if err != nil {
			t.Fatalf("%q: %v", want.name, err)
		}
		if rel != want.rel {
			t.Fatalf("name %q was written to %q, want %q", want.name, rel, want.rel)
		}
	}
	for _, outside := range []string{"passwd", "hosts"} {
		if _, err := os.Stat(filepath.Join(dir, outside)); err == nil {
			t.Fatalf("%s landed in the workspace itself", outside)
		}
	}
}

func TestUploadCopySaysSoWhenTheWorkspaceRefuses(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if f, err := os.OpenFile(filepath.Join(dir, "probe"), os.O_WRONLY, 0o600); err == nil {
		f.Close()
		t.Skip("this user writes to a read-only directory, so nothing can refuse the copy")
	}
	rel, err := uploadCopy("notes.md", dir, []byte("hello"))
	if err == nil {
		t.Fatalf("a read-only workspace wrote %q", rel)
	}
	if rel != "" {
		t.Fatalf("a failed copy still promised a path: %q", rel)
	}
	// Nothing in the prompt is lost by the failure: the caller keeps inlining the
	// text, which is all a model could read before the copy existed at all.
	if strings.Contains(err.Error(), "no such file") {
		t.Fatalf("the failure should name the permission, not a missing path: %v", err)
	}
}

func TestUploadCopyCarriesNothingWhenThereIsNothingToCarry(t *testing.T) {
	dir := t.TempDir()
	if rel, err := uploadCopy("notes.md", dir, nil); err != nil || rel != "" {
		t.Fatalf("no bytes should write nothing: %q, %v", rel, err)
	}
	if rel, err := uploadCopy("notes.md", "", []byte("hello")); err != nil || rel != "" {
		t.Fatalf("no workdir should write nothing: %q, %v", rel, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the checks above left %v behind (%v)", entries, err)
	}
}
