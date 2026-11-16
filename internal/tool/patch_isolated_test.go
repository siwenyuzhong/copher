package tool

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"copher/internal/config"
	"copher/internal/testenv"
	"copher/internal/vcs"
)

// What an isolated session hands back has to land on the caller's tree byte for
// byte, and the only judge of that is the tool the caller will actually use: the
// patch tool, with its own reading of hunks, its own writes, its own authorization.
// So this runs the whole chain for real — capture the working tree, check it out
// somewhere else, edit it there, diff it, translate it, apply it here.
func wtGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func wtWrite(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wtRead(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(data)
}

func TestIsolatedSessionChangesApplyToTheCallersTree(t *testing.T) {
	testenv.Binary(t, "git", "a delegated session's working tree")
	repo := t.TempDir()
	wtGit(t, repo, "init", "-q", "-b", "main")
	wtWrite(t, repo, "hello.txt", "hello\nworld\n")
	wtWrite(t, repo, "old.txt", "remove me\n")
	wtWrite(t, repo, "sub/keep.txt", "keep\n")
	wtGit(t, repo, "add", "-A")
	wtGit(t, repo, "commit", "-q", "-m", "first")

	// The caller's own state at the moment of delegation: a half-finished edit and
	// a file git has never seen. The session starts from exactly this, so the patch
	// it returns must not undo either of them.
	wtWrite(t, repo, "hello.txt", "hello\nworld\nhalf-done\n")
	wtWrite(t, repo, "note.txt", "the caller's own note\n")

	r := vcs.Open(repo, config.VCS{Enabled: true})
	if !r.Available() {
		t.Fatal("no repository at the throwaway path")
	}
	ctx := context.Background()
	if err := r.Exclude(".copher/wt/"); err != nil {
		t.Fatal(err)
	}
	base, err := r.CaptureTree(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(repo, ".copher", "wt", "one")
	if err := r.AddWorktree(ctx, worktree, base); err != nil {
		t.Fatal(err)
	}
	if got := wtRead(t, worktree, "note.txt"); got != "the caller's own note\n" {
		t.Fatalf("the session cannot see the caller's untracked file: %q", got)
	}

	// The session's work: one edit, one new file in a directory of its own, one
	// deletion.
	wtWrite(t, worktree, "hello.txt", "hello\nthere\nhalf-done\n")
	wtWrite(t, worktree, "sub/child.go", "package sub\n\nconst answer = 42\n")
	if err := os.Remove(filepath.Join(worktree, "old.txt")); err != nil {
		t.Fatal(err)
	}

	diff, err := r.WorktreeDiff(ctx, worktree, base)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("applied from the repository root", func(t *testing.T) {
		dir := t.TempDir()
		for _, f := range []struct{ rel, data string }{
			{"hello.txt", "hello\nworld\nhalf-done\n"},
			{"old.txt", "remove me\n"},
			{"note.txt", "the caller's own note\n"},
			{"sub/keep.txt", "keep\n"},
		} {
			wtWrite(t, dir, f.rel, f.data)
		}
		applyPatch(t, diff, "", dir)
		if got, want := wtRead(t, dir, "hello.txt"), wtRead(t, worktree, "hello.txt"); got != want {
			t.Fatalf("hello.txt = %q, the session has %q", got, want)
		}
		if got, want := wtRead(t, dir, "sub/child.go"), wtRead(t, worktree, "sub/child.go"); got != want {
			t.Fatalf("sub/child.go = %q, the session has %q", got, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "old.txt")); !os.IsNotExist(err) {
			t.Fatal("old.txt survived the deletion")
		}
		if got, want := wtRead(t, dir, "note.txt"), "the caller's own note\n"; got != want {
			t.Fatalf("the patch disturbed a file nobody touched: %q", got)
		}
	})

	// The session and its caller are rooted at the same place inside the checkout,
	// and the patch has to say so: a file the caller calls sub/keep.txt must not
	// need the repository's spelling of it.
	t.Run("applied from a directory of its own", func(t *testing.T) {
		dir := t.TempDir()
		wtWrite(t, dir, "hello.txt", "hello\nworld\nhalf-done\n")
		wtWrite(t, dir, "sub/keep.txt", "keep\n")
		wtWrite(t, dir, "old.txt", "remove me\n")
		applyPatch(t, diff, "sub", filepath.Join(dir, "sub"))
		if got, want := wtRead(t, dir, "sub/keep.txt"), "keep\n"; got != want {
			t.Fatalf("the caller's own file moved: %q", got)
		}
		if got, want := wtRead(t, dir, "hello.txt"), wtRead(t, worktree, "hello.txt"); got != want {
			t.Fatalf("hello.txt above the caller's directory = %q, the session has %q", got, want)
		}
		if got, want := wtRead(t, dir, "sub/child.go"), wtRead(t, worktree, "sub/child.go"); got != want {
			t.Fatalf("sub/child.go = %q, the session has %q", got, want)
		}
	})
}

// applyPatch is the caller's half of the hand-back: translate, then do what the
// model would do and run it through the patch tool.
func applyPatch(t *testing.T, diff, from, workdir string) {
	t.Helper()
	patch, notes, err := vcs.UnifiedToPatch(diff, from)
	if err != nil {
		t.Fatalf("UnifiedToPatch: %v", err)
	}
	if len(notes) != 0 {
		t.Fatalf("the change carried something no patch could: %q", notes)
	}
	env := &Env{Workdir: workdir, Root: filepath.Dir(workdir), Config: &config.Config{}}
	in, err := json.Marshal(map[string]string{"patchText": patch})
	if err != nil {
		t.Fatal(err)
	}
	res, err := (Patch{}).Execute(context.Background(), env, in)
	if err != nil {
		t.Fatalf("applying\n%s\n: %v", patch, err)
	}
	_ = res
}
