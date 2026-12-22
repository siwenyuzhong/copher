package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/testenv"
)

// The head start is only worth having if it is true and free: it must show what the
// turn changed, name the new files git cannot diff yet, and leave the repository's
// index exactly as it found it — a review that stages files to read them has changed
// the thing it is judging.
func TestReviewChangesPreFetchesWithoutTouchingTheIndex(t *testing.T) {
	testenv.Binary(t, "git", "the review brief's pre-fetched diff")
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q")
	git("config", "user.email", "t@e")
	git("config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")

	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\n// changed by the turn\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := reviewChanges(context.Background(), dir, []string{"a.go", "new.go", "<a patch across files — read the diff>"})
	for _, want := range []string{"Working-tree diff", "changed by the turn", "New files", "new.go"} {
		if !strings.Contains(got, want) {
			t.Fatalf("reviewChanges misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<a patch") {
		t.Fatalf("the patch marker was handed to git as a path:\n%s", got)
	}
	// Nothing staged, and the new file is still untracked: the pre-fetch read only.
	if staged := strings.TrimSpace(git("diff", "--cached", "--name-only")); staged != "" {
		t.Fatalf("the pre-fetch staged files: %q", staged)
	}
	if status := git("status", "--porcelain", "--", "new.go"); !strings.HasPrefix(status, "??") {
		t.Fatalf("the new file is no longer untracked: %q", status)
	}

	// No repository, no paths: the brief falls back to the list, never an error.
	if got := reviewChanges(context.Background(), t.TempDir(), []string{"a.go"}); got != "" {
		t.Fatalf("a non-repository produced a diff: %q", got)
	}
	if got := reviewChanges(context.Background(), dir, nil); got != "" {
		t.Fatalf("no paths produced a diff: %q", got)
	}
}
