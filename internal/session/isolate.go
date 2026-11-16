package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/vcs"
)

// worktreePath is where a private checkout lives: inside the workspace, under the
// directory the tools already look the other way at — internal/tool/fs.go skips
// .copher when walking and glob needs hidden=true to reach it at all. Anywhere else
// and the child stops being a view of the same project: the instruction files
// between the project root and its own directory would drop out of its context, and
// the shell sandbox, which is drawn at the workspace, would deny it its own files.
const worktreePath = ".copher/wt"

// cleanupDeadline bounds the last rites of a delegated session: reading what it
// changed, then deleting the tree it changed it in.
const cleanupDeadline = 2 * time.Minute

// isolated is one delegated session's private working tree.
type isolated struct {
	repo *vcs.Repo
	// dir is the checkout. childLoc is where the session works inside it, and from
	// is what the repository calls the session it was made from — the two are the
	// same place, and the patch has to be named from the caller's end of it.
	dir      string
	childLoc string
	from     string
	base     string

	mu      sync.Mutex
	removed bool
}

// isolate copies the caller's working tree as it stands — its unfinished edits and
// the files git has never seen alike — into a checkout of its own, and answers with
// the directory the session should be created in.
//
// It refuses rather than quietly running the session in the shared tree: a caller
// that asked for isolation and did not get it would go on to report work that landed
// on nobody's files.
func (m *Manager) isolate(ctx context.Context, parent core.Session, label string) (*isolated, error) {
	repo := vcs.Open(parent.Location, m.cfg.VCS)
	if !repo.Available() {
		return nil, fmt.Errorf("isolate needs a git repository and found none at %s; run these tasks in the shared directory and give each one files the others do not touch", parent.Location)
	}
	root := filepath.Join(m.cfg.Root, filepath.FromSlash(worktreePath))
	if under(repo.Root, root) {
		// A session working in a checkout hands its own changes back as a patch, and
		// a patch is not a tree: its children would be isolating from a copy that
		// only the reply it has not sent yet can bring into being.
		return nil, errors.New("this session is already working in a private tree of its own, which cannot be copied further")
	}
	if !samePath(repo.Root, m.cfg.Root) {
		return nil, fmt.Errorf("isolate copies the workspace's own repository (%s), not the one this session is standing in (%s)", m.cfg.Root, repo.Root)
	}
	// Before the copy, not after: a sibling's checkout in this same directory would
	// otherwise be packed into this one's tree, git reading it as an embedded
	// repository.
	if err := repo.Exclude(worktreePath + "/"); err != nil {
		return nil, err
	}
	base, err := repo.CaptureTree(ctx, "subagent "+label)
	if err != nil {
		return nil, err
	}
	dst := filepath.Join(root, parent.ID, id.New("wt"))
	if err := repo.AddWorktree(ctx, dst, base); err != nil {
		return nil, fmt.Errorf("could not open a private working tree: %w", err)
	}
	rel, err := filepath.Rel(repo.Root, parent.Location)
	if err != nil || !inside(rel) {
		// The session works somewhere the repository does not hold: the checkout is
		// rooted at the repository, and that is the nearest truth to give it.
		rel = "."
	}
	return &isolated{repo: repo, dir: dst, childLoc: filepath.Join(dst, rel), from: rel, base: base}, nil
}

// finish reports what the session changed, in the form its caller can apply, and
// takes the checkout away. Nothing is written to the caller's tree here: the turn
// that owns the undo journal, and the permission asked for, belong to the parent.
func (it *isolated) finish(ctx context.Context) (string, []string, error) {
	diff, err := it.repo.WorktreeDiff(ctx, it.dir, it.base)
	if err != nil {
		return "", nil, errors.Join(err, it.remove(ctx))
	}
	from := it.from
	if from == "." {
		from = ""
	}
	patch, notes, err := vcs.UnifiedToPatch(diff, from)
	if err != nil {
		// Nothing here can be read as a patch, so the tree stays where it is and the
		// message says where: a session's work is not something to throw away because
		// the format ran out of ideas.
		return "", nil, fmt.Errorf("%w; the private tree is still at %s", err, it.dir)
	}
	return patch, notes, it.remove(ctx)
}

// remove deletes the checkout exactly once, whatever else has already happened to
// it: a prompt that failed, a turn the user cancelled, a session that produced no
// answer. A refused delegation is still not a reason to leave a copy of the
// repository on disk for someone to find next week.
func (it *isolated) remove(ctx context.Context) error {
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.removed {
		return nil
	}
	it.removed = true
	err := it.repo.RemoveWorktree(ctx, it.dir)
	if err == nil {
		// The directory that grouped one parent's checkouts is empty as soon as the
		// last one goes, and an empty .copher/wt/<session> in somebody's repository is
		// litter they would have to stop and wonder about. os.Remove only succeeds on an
		// empty directory, so a sibling still working keeps its home.
		_ = os.Remove(filepath.Dir(it.dir))
	}
	return err
}

// SweepWorktrees forgets the private trees a previous process died holding. They sit
// inside the workspace, so a leftover is a directory a person would have to notice,
// and git counts each one as a checkout of the repository until they are pruned.
func SweepWorktrees(cfg *config.Config, log *slog.Logger) {
	root := filepath.Join(cfg.Root, filepath.FromSlash(worktreePath))
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && log != nil {
			log.Warn("worktree sweep read failed", "path", root, "err", err)
		}
		return
	}
	repo := vcs.Open(cfg.Root, cfg.VCS)
	var removed int
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			if log != nil {
				log.Warn("leftover worktree could not be removed", "path", e.Name(), "err", err)
			}
			continue
		}
		removed++
	}
	if removed == 0 {
		return
	}
	if repo.Available() {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupDeadline)
		defer cancel()
		if err := repo.PruneWorktrees(ctx); err != nil && log != nil {
			log.Warn("worktree prune failed", "err", err)
		}
		if log != nil {
			log.Info("swept leftover subagent worktrees", "count", removed, "path", root)
		}
	}
}

// samePath is the comparison a repository root needs: git answers with a resolved
// path and a workspace was named however the person typed it.
func samePath(a, b string) bool {
	return filepath.Clean(resolvePath(a)) == filepath.Clean(resolvePath(b))
}

func resolvePath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// inside reports whether dir sits under root.
func under(dir, root string) bool {
	return inside(relative(root, dir))
}

func relative(root, dir string) string {
	rel, err := filepath.Rel(resolvePath(root), resolvePath(dir))
	if err != nil {
		return ".."
	}
	return rel
}

func inside(rel string) bool {
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
