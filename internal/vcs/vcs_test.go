package vcs

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/testenv"
)

// repo builds a throwaway repository with one commit on main.
func repo(t *testing.T) string {
	t.Helper()
	testenv.Binary(t, "git", "the repository status line and working-tree snapshots")
	dir := t.TempDir()
	run := func(args ...string) string {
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
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "first commit")
	return dir
}

func open(t *testing.T, dir string) *Repo {
	t.Helper()
	r := Open(dir, config.VCS{Enabled: true})
	if !r.Available() {
		t.Fatalf("no repository found at %s", dir)
	}
	return r
}

// Everything else in this package goes through git, so a directory that is not a
// repository has to fail with the one sentence the caller can repeat, not with a
// child process that half-ran.
func TestOpenOutsideARepository(t *testing.T) {
	testenv.Binary(t, "git", "the not-a-repository path")
	dir := t.TempDir()
	r := Open(dir, config.VCS{Enabled: true})
	if r.Available() {
		t.Fatalf("Open(%q) found a repository at Root = %q", dir, r.Root)
	}
	ctx := context.Background()
	if _, err := r.Status(ctx); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("Status outside a repository = %v", err)
	}
	if _, err := r.Log(ctx, 5); err == nil {
		t.Fatal("Log outside a repository must fail")
	}
	if _, err := r.Snapshot(ctx, "label"); err == nil {
		t.Fatal("Snapshot outside a repository must fail")
	}
}

// The configuration switch is what makes the feature absent, and it has to make it
// absent even inside a real repository.
func TestDisabledVCSDoesNotDiscoverAnything(t *testing.T) {
	dir := repo(t)
	r := Open(dir, config.VCS{Enabled: false})
	if r.Available() {
		t.Fatal("an operator who turned vcs off must not get a working repository")
	}
}

func TestStatusReadsBranchAndClean(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	ctx := context.Background()

	st, err := r.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Branch != "main" {
		t.Fatalf("branch = %q", st.Branch)
	}
	if !st.Clean {
		t.Fatalf("a tree with one commit and no edits is not clean: %q", st.Raw)
	}

	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = r.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Clean {
		t.Fatalf("an untracked file left the status clean: %q", st.Raw)
	}
	if !strings.Contains(st.Raw, "b.txt") {
		t.Fatalf("raw status dropped the file: %q", st.Raw)
	}
}

func TestLogParsesEachRecord(t *testing.T) {
	dir := repo(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "second commit")

	r := open(t, dir)
	// A nonsensical count falls back to the default rather than being sent to git as
	// "-n0", which is a request for nothing.
	commits, err := r.Log(context.Background(), 0)
	if err != nil {
		t.Fatalf("Log: %v", err)
	}
	if len(commits) != 2 {
		t.Fatalf("log = %+v", commits)
	}
	first, second := commits[0], commits[1]
	if first.Subject != "second commit" || second.Subject != "first commit" {
		t.Fatalf("newest first is the contract, got %q then %q", first.Subject, second.Subject)
	}
	if len(first.Hash) != 40 || len(first.Short) != 7 {
		t.Fatalf("hash %q short %q", first.Hash, first.Short)
	}
	if first.Author != "t" || first.When == "" {
		t.Fatalf("author %q when %q", first.Author, first.When)
	}
}

// A snapshot is the one thing this package does to the repository, and it must not
// touch the working tree, must not invent a reference for a tree that needed no
// saving, and must not let a label escape its allowed characters.
func TestSnapshotStoresDirtyTreeWithoutTouchingIt(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	ctx := context.Background()

	hash, err := r.Snapshot(ctx, "auto")
	if err != nil {
		t.Fatalf("Snapshot on a clean tree: %v", err)
	}
	if hash != "" {
		t.Fatalf("a clean tree has nothing to snapshot, got %q", hash)
	}

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	label := "turn 7: 保存/前 状态"
	hash, err = r.Snapshot(ctx, label)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(hash) != 40 {
		t.Fatalf("snapshot hash = %q", hash)
	}
	if after, err := os.ReadFile(filepath.Join(dir, "a.txt")); err != nil || string(after) != "one\ntwo\n" {
		t.Fatalf("the snapshot modified the working tree it was only supposed to read: %q (%v)", after, err)
	}

	// The label came from a caller, so the reference it becomes must stay inside
	// refs/copher/ and hold only characters git itself accepts.
	out, err := r.Run(ctx, "for-each-ref", "--format=%(refname) %(objectname)", "refs/copher/")
	if err != nil {
		t.Fatalf("for-each-ref: %v", err)
	}
	refs := strings.Fields(out)
	if len(refs) != 2 {
		t.Fatalf("expected exactly one snapshot reference, got %q", out)
	}
	ref := refs[0]
	if !strings.HasPrefix(ref, "refs/copher/") || ref == "refs/copher/" {
		t.Fatalf("snapshot landed at %q", ref)
	}
	if ref == "refs/copher/" {
		t.Fatalf("the label sanitised away to nothing: %q", out)
	}
	for _, r := range strings.TrimPrefix(ref, "refs/copher/") {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-", r) {
			t.Fatalf("unsanitised label reached the ref name %q", ref)
		}
	}
	if refs[1] != hash {
		t.Fatalf("ref %s holds %s, want the snapshot %s", ref, refs[1], hash)
	}
}

// A label of nothing but forbidden characters sanitises to the empty string, and a
// snapshot nobody can find again is a snapshot lost.
func TestSnapshotLabelAlwaysNamesSomething(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, label := range []string{"", "###", "  ", "…！"} {
		hash, err := r.Snapshot(ctx, label)
		if err != nil {
			t.Fatalf("Snapshot(%q): %v", label, err)
		}
		if hash == "" {
			t.Fatalf("Snapshot(%q) reported nothing to save on a dirty tree", label)
		}
		out, err := r.Run(ctx, "show-ref", "--hash", "--", "refs/copher/auto")
		if err != nil {
			t.Fatalf("label %q was not stored under refs/copher/auto: %v", label, err)
		}
		if strings.TrimSpace(out) != hash {
			t.Fatalf("label %q stored under %q instead", label, out)
		}
	}
}

// gitLimit reads the child's stdout through a limitedWriter. Refusing the write past
// the limit would make exec report a pipe failure and throw away the exit status the
// caller is inspecting, so the writer swallows the rest and reports success.
func TestLimitedWriterStopsWithoutBreakingTheCommand(t *testing.T) {
	var buf bytes.Buffer
	w := &limitedWriter{buf: &buf, limit: 4}
	n, err := w.Write([]byte("0123456789"))
	if err != nil {
		t.Fatalf("Write returned %v: a bounded read must not look like a failed command", err)
	}
	if n != 10 {
		t.Fatalf("Write reported %d bytes, the caller would retry the rest", n)
	}
	if buf.String() != "0123" {
		t.Fatalf("buffer = %q, want the first 4 bytes", buf.String())
	}
	if _, err := w.Write([]byte("more")); err != nil || buf.Len() != 4 {
		t.Fatalf("writing past the limit grew it: %q (%v)", buf.String(), err)
	}
}

func TestRelGivesUpOutsideTheRepo(t *testing.T) {
	dir := repo(t)
	r := open(t, dir)
	// git answers with the resolved directory, which on macOS differs from the
	// temporary path by a symlink, so the test asks the repository what its root is
	// rather than assuming the path it handed in.
	if got := r.Rel(filepath.Join(r.Root, "sub", "a.txt")); got != filepath.Join("sub", "a.txt") {
		t.Fatalf("Rel = %q", got)
	}
	if got := r.Rel("/somewhere/else"); !strings.HasPrefix(got, "..") {
		t.Fatalf("Rel of an outside path = %q, want it to say so", got)
	}
	var none *Repo
	if got := none.Rel("/somewhere/else"); got != "/somewhere/else" {
		t.Fatalf("Rel on no repository = %q, want the path back", got)
	}
}

// pushFixture is a repository with a bare remote next to it, so a push has somewhere
// to land and can be checked from the other side. It returns the working directory and
// the bare remote's path.
func pushFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := repo(t)
	run := func(cwd string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, cwd, err, out)
		}
		return string(out)
	}
	bare := filepath.Join(t.TempDir(), "remote.git")
	run(t.TempDir(), "init", "-q", "--bare", bare)
	// No upstream yet: that is the first-push case the button has to handle.
	run(dir, "remote", "add", "origin", bare)
	return dir, bare
}

// The button says "push", so a dirty tree has to leave the remote with the edit in it:
// a bare `git push` would report success and carry nothing.
func TestPushCommitsThenPushesOnTheFirstClick(t *testing.T) {
	testenv.Binary(t, "git", "the one-click publish")
	dir, bare := pushFixture(t)
	r := open(t, dir)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := r.Push(ctx, "add b")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	if !res.Committed || res.Hash == "" {
		t.Fatalf("Push did not commit the edit: %+v", res)
	}
	if res.Branch != "main" || res.Upstream != "origin/main" {
		t.Fatalf("Push reported branch %q upstream %q", res.Branch, res.Upstream)
	}
	out, err := r.git(ctx, "--git-dir", bare, "log", "--pretty=%s", "-n1", "main")
	if err != nil {
		t.Fatalf("reading the remote: %v", err)
	}
	if strings.TrimSpace(out) != "add b" {
		t.Fatalf("the remote's tip is %q, want the message the user typed", out)
	}
}

// A second click with nothing to say must still succeed, and must not invent a commit
// with an empty message.
func TestPushOnACleanTreeOnlyPushes(t *testing.T) {
	testenv.Binary(t, "git", "the one-click publish")
	dir, bare := pushFixture(t)
	r := open(t, dir)
	ctx := context.Background()

	if _, err := r.Push(ctx, ""); err != nil {
		t.Fatalf("first Push: %v", err)
	}
	before, err := r.git(ctx, "--git-dir", bare, "rev-parse", "main")
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Push(ctx, "")
	if err != nil {
		t.Fatalf("Push on a clean tree: %v", err)
	}
	if res.Committed {
		t.Fatalf("a clean tree grew a commit: %+v", res)
	}
	after, err := r.git(ctx, "--git-dir", bare, "rev-parse", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(after) != strings.TrimSpace(before) {
		t.Fatalf("a clean tree moved the remote from %s to %s", before, after)
	}
}

// With no message the subject has to name what moved, rather than leaving a commit
// whose message is a bare prefix.
func TestPushWithoutAMessageNamesTheFiles(t *testing.T) {
	testenv.Binary(t, "git", "the one-click publish")
	dir, _ := pushFixture(t)
	r := open(t, dir)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := r.Push(ctx, "  ")
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	out, err := r.git(ctx, "log", "--pretty=%s", "-n1", res.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "c.txt") {
		t.Fatalf("commit subject = %q, want it to name the file", out)
	}
}

// A detached HEAD has no branch to push and no upstream to name, so the button must
// refuse with a sentence instead of pushing something at random.
func TestPushRefusesADetachedHead(t *testing.T) {
	testenv.Binary(t, "git", "the one-click publish")
	dir, _ := pushFixture(t)
	r := open(t, dir)
	if _, err := r.Run(context.Background(), "checkout", "-q", "--detach"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Push(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "detached") {
		t.Fatalf("Push on a detached HEAD = %v, want it to say detached", err)
	}
}

// The per-commit button retries a push that failed after commit succeeded. It
// must carry the existing commit across without staging or committing whatever
// is in the worktree now.
func TestPushOnlyPushesExistingCommitWithoutCommitting(t *testing.T) {
	testenv.Binary(t, "git", "the per-commit push")
	dir, bare := pushFixture(t)
	r := open(t, dir)
	ctx := context.Background()

	// Local commit exists but nothing is on the remote yet — the exact state after
	// a push failed.
	if _, err := r.Run(ctx, "commit", "-q", "--allow-empty", "-m", "already committed"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("unrelated\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := r.PushOnly(ctx)
	if err != nil {
		t.Fatalf("PushOnly: %v", err)
	}
	if res.Committed {
		t.Fatalf("PushOnly committed the dirty worktree: %+v", res)
	}
	out, err := r.git(ctx, "--git-dir", bare, "log", "--pretty=%s", "-n1", "main")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "already committed" {
		t.Fatalf("remote tip = %q, want the existing commit", out)
	}
	st, err := r.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Clean {
		t.Fatal("PushOnly staged/committed the unrelated edit; worktree became clean")
	}
}

// Log marks a commit pushed only once a remote-tracking ref contains it, so the
// log tab can hide the retry button after a successful push.
func TestLogMarksPushedCommits(t *testing.T) {
	testenv.Binary(t, "git", "the per-commit push")
	dir, bare := pushFixture(t)
	r := open(t, dir)
	ctx := context.Background()

	if _, err := r.Run(ctx, "commit", "-q", "--allow-empty", "-m", "pending"); err != nil {
		t.Fatal(err)
	}
	check := func(want bool, stage string) {
		t.Helper()
		commits, err := r.Log(ctx, 10)
		if err != nil {
			t.Fatalf("Log: %v", err)
		}
		if len(commits) == 0 || commits[0].Subject != "pending" || commits[0].Pushed != want {
			t.Fatalf("%s: log[0] = %+v, want subject pending pushed=%v", stage, commits[0], want)
		}
	}
	// No remote-tracking ref exists yet — everything is pushable.
	check(false, "before push")

	if _, err := r.Push(ctx, ""); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if out, err := r.git(ctx, "--git-dir", bare, "rev-parse", "main"); err != nil || strings.TrimSpace(out) == "" {
		t.Fatalf("remote has no main: %v", err)
	}
	check(true, "after push")
}

func TestPushOnlyRefusesADetachedHead(t *testing.T) {
	testenv.Binary(t, "git", "the per-commit push")
	dir, _ := pushFixture(t)
	r := open(t, dir)
	if _, err := r.Run(context.Background(), "checkout", "-q", "--detach"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PushOnly(context.Background()); err == nil || !strings.Contains(err.Error(), "detached") {
		t.Fatalf("PushOnly on a detached HEAD = %v, want it to say detached", err)
	}
}
