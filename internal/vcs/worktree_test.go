package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/testenv"
)

// gitRun is the test's own git: what a person would type, so an assertion about a
// commit or a status line is about git and not about this package's reading of it.
func gitRun(t *testing.T, dir string, args ...string) string {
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

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A private checkout is only worth having if the tree it was made from is the one
// the caller is standing in: the modified files and the files git has never seen.
func TestCaptureTreeHoldsTheWholeWorkingTree(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", "one\ntwo\n")
	write(t, dir, "sub/new.go", "package sub\n")
	write(t, dir, ".gitignore", "ignored/\n")
	write(t, dir, "ignored/scratch.txt", "not for the tree\n")
	r := open(t, dir)

	ctx := context.Background()
	before := gitRun(t, dir, "status", "--porcelain")
	sha, err := r.CaptureTree(ctx, "test")
	if err != nil {
		t.Fatalf("CaptureTree: %v", err)
	}
	files := gitRun(t, dir, "ls-tree", "-r", "--name-only", sha)
	for _, want := range []string{"a.txt", "sub/new.go"} {
		if !strings.Contains(files, want) {
			t.Fatalf("the capture left %s out:\n%s", want, files)
		}
	}
	if strings.Contains(files, "ignored/scratch.txt") {
		t.Fatalf("the capture took a file the repository ignores:\n%s", files)
	}
	// Reading the tree must not change it: the caller's status and its staged
	// index have to say exactly what they said before.
	if after := gitRun(t, dir, "status", "--porcelain"); after != before {
		t.Fatalf("CaptureTree moved the caller's working tree:\nbefore %q\nafter  %q", before, after)
	}
	if staged := strings.TrimSpace(gitRun(t, dir, "diff", "--cached", "--name-only")); staged != "" {
		t.Fatalf("CaptureTree staged something in the caller's index: %q", staged)
	}
}

func TestCaptureTreeRefusesARepositoryWithNoCommit(t *testing.T) {
	testenv.Binary(t, "git", "a repository with no commit")
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	r := open(t, dir)
	if _, err := r.CaptureTree(context.Background(), "x"); err == nil {
		t.Fatal("a repository with no commit has no tree to capture")
	} else if !strings.Contains(err.Error(), "no commit") {
		t.Fatalf("unhelpful error: %v", err)
	}
}

// The point of the checkout is that two sessions write different bytes.
func TestWorktreeStartsFromTheCapturedTreeAndStaysApart(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", "one\ntwo\n")
	r := open(t, dir)
	ctx := context.Background()
	sha, err := r.CaptureTree(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "wt")
	if err := r.AddWorktree(ctx, dst, sha); err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "one\ntwo\n" {
		t.Fatalf("the checkout holds %q, not the caller's working tree", got)
	}
	// The checkout is its own root: a session inside it must not be told it is
	// standing in the repository it came from. git answers with a resolved path, so
	// the comparison resolves the one the test made.
	top := strings.TrimSpace(gitRun(t, dst, "rev-parse", "--show-toplevel"))
	want, err := filepath.EvalSymlinks(dst)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(top) != filepath.Clean(want) {
		t.Fatalf("show-toplevel inside the checkout = %q, want %q", top, want)
	}
	write(t, dst, "a.txt", "one\ntwo\nthree\n")
	caller, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(caller) != "one\ntwo\n" {
		t.Fatalf("the session's edit reached the caller: %q", caller)
	}
}

// What a session made from nothing is the change most worth reporting, and
// `git diff` hides every one of those files until the index is told to expect them.
func TestWorktreeDiffReportsFilesTheSessionCreatedAndRemoved(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", "one\n")
	write(t, dir, "gone.txt", "bye\n")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", "second")
	r := open(t, dir)
	ctx := context.Background()
	sha, err := r.CaptureTree(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "wt")
	if err := r.AddWorktree(ctx, dst, sha); err != nil {
		t.Fatal(err)
	}
	write(t, dst, "a.txt", "one\ntwo\n")
	write(t, dst, "sub/created.go", "package sub\n")
	if err := os.Remove(filepath.Join(dst, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	diff, err := r.WorktreeDiff(ctx, dst, sha)
	if err != nil {
		t.Fatalf("WorktreeDiff: %v", err)
	}
	for _, want := range []string{"+two", "sub/created.go", "package sub", "gone.txt"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("the diff lost %q:\n%s", want, diff)
		}
	}
	if strings.Contains(diff, "rename from") || strings.Contains(diff, "similarity index") {
		t.Fatalf("the diff is renaming things, which was not asked for:\n%s", diff)
	}
}

func TestRemoveWorktreeTakesItsRegistrationWithIt(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	ctx := context.Background()
	sha, err := r.CaptureTree(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, ".copher", "wt", "one")
	if err := r.AddWorktree(ctx, dst, sha); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveWorktree(ctx, dst); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("the checkout is still there")
	}
	list := gitRun(t, dir, "worktree", "list")
	if strings.Contains(list, "one") {
		t.Fatalf("git still remembers the checkout:\n%s", list)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, ".git", "worktrees")); err == nil && len(entries) > 0 {
		t.Fatalf("an administrative directory survived removal: %v", entries)
	}
}

// A checkout inside the repository is a directory full of files that belong to
// nobody's tree. Ignored, the snapshot from the root leaves it alone; not ignored,
// git treats it as an embedded repository and the next capture carries a sibling's
// whole tree inside the commit.
func TestExcludeKeepsCheckoutsOutOfTheSnapshot(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	ctx := context.Background()
	if err := r.Exclude(".copher/wt/"); err != nil {
		t.Fatalf("Exclude: %v", err)
	}
	if err := r.Exclude(".copher/wt/"); err != nil {
		t.Fatalf("Exclude twice: %v", err)
	}
	sha, err := r.CaptureTree(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(dir, ".copher", "wt", "sibling")
	if err := r.AddWorktree(ctx, sibling, sha); err != nil {
		t.Fatal(err)
	}
	write(t, sibling, "only-in-the-sibling.txt", "not the caller's file\n")
	second, err := r.CaptureTree(ctx, "second")
	if err != nil {
		t.Fatalf("the second capture failed with a sibling checkout present: %v", err)
	}
	files := gitRun(t, dir, "ls-tree", "-r", "--name-only", second)
	if strings.Contains(files, ".copher") || strings.Contains(files, "only-in-the-sibling") {
		t.Fatalf("the snapshot swallowed a sibling's tree:\n%s", files)
	}
	// The repository's own view of itself is unchanged too: the checkout is not
	// something the person has to notice, and nothing about it is committed.
	if out := gitRun(t, dir, "status", "--porcelain"); strings.Contains(out, ".copher") {
		t.Fatalf("the checkout shows up as the person's business:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), ".copher/wt/"); n != 1 {
		t.Fatalf("Exclude wrote the entry %d times: %q", n, data)
	}
}

// The two commands that walk the whole tree are the reason a capture needs a
// deadline of its own rather than git's thirty-second assumption.
func TestCaptureAndWorktreeRespectACancelledContext(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.CaptureTree(ctx, "test"); err == nil {
		t.Fatal("a cancelled context must not produce a snapshot")
	}
}
