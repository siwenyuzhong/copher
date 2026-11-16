package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// captureDeadline bounds the two commands that walk the whole working tree.
// gitLimit assumes half a minute for a command nobody bounded, which is enough for
// a rev-parse and nowhere near enough for hashing a large repository.
const captureDeadline = 5 * time.Minute

// Worktree is a private checkout for one delegated session: Base is a commit that
// holds the caller's working tree as it stood, and Dir is that commit unpacked
// somewhere else. Two sessions can then edit the same file names without ever
// touching the same bytes.
type Worktree struct {
	Dir  string
	Base string
}

// CaptureTree commits the working tree as it stands — modified, staged and
// untracked files alike — without touching either the index or the tree it read.
// The obvious command, git stash create, leaves untracked files out, which is
// precisely the half a delegated session would otherwise not know exists.
//
// Nothing references the returned commit, and that is deliberate: a registered
// worktree is itself a reachability root, so the checkout keeps the snapshot alive
// for exactly as long as it needs it and no longer.
func (r *Repo) CaptureTree(ctx context.Context, label string) (string, error) {
	if !r.Available() {
		return "", errors.New("not a git repository")
	}
	ctx, cancel := withRoom(ctx)
	defer cancel()
	head, err := r.git(ctx, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return "", fmt.Errorf("no commit at HEAD: there is nothing to isolate from")
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return "", fmt.Errorf("no commit at HEAD: there is nothing to isolate from")
	}
	dir, err := os.MkdirTemp("", "copher-capture-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	if _, err := r.gitEnv(ctx, env, 4<<20, "read-tree", head); err != nil {
		return "", err
	}
	if _, err := r.gitEnv(ctx, env, 4<<20, "add", "-A"); err != nil {
		return "", err
	}
	tree, err := r.gitEnv(ctx, env, 4<<20, "write-tree")
	if err != nil {
		return "", err
	}
	if label == "" {
		label = "snapshot"
	}
	sha, err := r.git(ctx, "commit-tree", strings.TrimSpace(tree), "-p", head, "-m", "copher "+refSanitizer.ReplaceAllString(label, "-"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(sha), nil
}

// AddWorktree unpacks commit into a new checkout at dst. git creates the directory
// and the parents it needs, so dst is a path that must not be occupied yet.
func (r *Repo) AddWorktree(ctx context.Context, dst, commit string) error {
	if !r.Available() {
		return errors.New("not a git repository")
	}
	ctx, cancel := withRoom(ctx)
	defer cancel()
	_, err := r.git(ctx, "worktree", "add", "--detach", dst, commit)
	return err
}

// RemoveWorktree deletes a checkout and the administrative directory beside the
// repository's own .git that git keeps for it. A checkout the caller left running
// processes in, or that was already half deleted, falls back to removing the
// directory and pruning whatever registrations are now pointing at nothing.
func (r *Repo) RemoveWorktree(ctx context.Context, dst string) error {
	if !r.Available() {
		return errors.New("not a git repository")
	}
	if _, err := r.git(ctx, "worktree", "remove", "--force", dst); err != nil {
		if rmErr := os.RemoveAll(dst); rmErr != nil {
			return fmt.Errorf("%v (and removing the directory: %v)", err, rmErr)
		}
		_, _ = r.git(ctx, "worktree", "prune")
	}
	return nil
}

// PruneWorktrees forgets the checkouts whose directories are gone — the repair a
// startup sweep needs after a process died with a worktree under it.
func (r *Repo) PruneWorktrees(ctx context.Context) error {
	if !r.Available() {
		return errors.New("not a git repository")
	}
	_, err := r.git(ctx, "worktree", "prune")
	return err
}

// Exclude keeps a directory out of git's eyes without asking the person to edit
// their .gitignore: it is the repository's own local ignore file, nothing about it
// is committed. Subagent checkouts need this twice over — a snapshot taken from
// the repository root would otherwise pack a sibling's whole tree into the commit,
// and git treats a nested checkout as an embedded repository.
func (r *Repo) Exclude(entry string) error {
	if !r.Available() {
		return errors.New("not a git repository")
	}
	path := filepath.Join(r.Root, ".git", "info", "exclude")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		if _, err := f.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = f.WriteString("# copher: private working trees for delegated sessions\n" + entry + "\n")
	return err
}

// WorktreeDiff is what a session changed in a checkout, as a diff against the
// commit the checkout was made from. New files only appear once git has been told
// to expect them, so the working index takes an intent-to-add pass first; without
// it the changes a delegated session created from nothing — usually the point of
// asking for them — are invisible.
func (r *Repo) WorktreeDiff(ctx context.Context, dir, base string) (string, error) {
	if !r.Available() {
		return "", errors.New("not a git repository")
	}
	_, _ = gitLimit(ctx, dir, 4<<20, "add", "-A", "--intent-to-add")
	return gitLimit(ctx, dir, 8<<20, "-c", "core.quotepath=false", "diff", "--no-renames", "--no-color", "-U3", base)
}

// withRoom hands the two tree-wide commands a deadline of their own. A caller that
// already bounded the context keeps its bound: a delegated session cancelled
// mid-flight must not be given five more minutes to hash.
func withRoom(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, captureDeadline)
}
