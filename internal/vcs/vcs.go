// Package vcs exposes git state, lightweight snapshots and the private working
// trees a delegated session edits instead of the caller's.
package vcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"copher/internal/config"
)

// Repo is a git repository rooted at Root.
type Repo struct {
	Root    string
	Enabled bool
}

// Status is a parsed working tree summary.
type Status struct {
	Branch   string `json:"branch"`
	Upstream string `json:"upstream,omitempty"`
	Clean    bool   `json:"clean"`
	Raw      string `json:"raw"`
}

// Commit is one log entry.
type Commit struct {
	Hash    string `json:"hash"`
	Short   string `json:"short"`
	Author  string `json:"author"`
	When    string `json:"when"`
	Subject string `json:"subject"`
	// Pushed reports whether the commit is reachable from a remote-tracking ref.
	// The log tab uses it to hide the push button on commits already on the remote.
	Pushed bool `json:"pushed"`
}

// Open discovers the repository containing dir.
func Open(dir string, cfg config.VCS) *Repo {
	r := &Repo{Enabled: cfg.Enabled}
	if !cfg.Enabled {
		return r
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return r
	}
	r.Root = strings.TrimSpace(out)
	return r
}

// Available reports whether a usable repository was found.
func (r *Repo) Available() bool { return r != nil && r.Root != "" && r.Enabled }

// Status returns the working tree status.
func (r *Repo) Status(ctx context.Context) (Status, error) {
	out, err := r.git(ctx, "status", "--porcelain=v1", "-b")
	if err != nil {
		return Status{}, err
	}
	st := Status{Raw: out}
	lines := strings.Split(out, "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "## ") {
		head := strings.TrimPrefix(lines[0], "## ")
		if i := strings.Index(head, "..."); i >= 0 {
			st.Branch = head[:i]
			st.Upstream = head[i+3:]
		} else {
			st.Branch = head
		}
	}
	st.Clean = len(strings.TrimSpace(strings.Join(lines[1:], "\n"))) == 0
	return st, nil
}

// Diff returns a unified diff, optionally staged.
func (r *Repo) Diff(ctx context.Context, path string, staged bool) (string, error) {
	args := []string{"diff", "--no-color", "--no-ext-diff"}
	if staged {
		args = append(args, "--cached")
	}
	if path != "" {
		args = append(args, "--", path)
	}
	out, err := r.gitLimit(ctx, 1<<20, args...)
	if err != nil {
		return "", err
	}
	return out, nil
}

// Log returns the most recent commits.
func (r *Repo) Log(ctx context.Context, n int) ([]Commit, error) {
	if n <= 0 || n > 200 {
		n = 20
	}
	out, err := r.git(ctx, "log", fmt.Sprintf("-n%d", n), "--pretty=format:%H%x00%h%x00%an%x00%ar%x00%s")
	if err != nil {
		return nil, err
	}

	// A commit is "pushed" when some remote-tracking ref contains it. One rev-list
	// over all of them gives a set to test against, rather than one git call per row.
	// A repo with no fetched remotes simply yields an empty set: every commit stays
	// pushable, which is the right default.
	pushed := map[string]bool{}
	if refs, err := r.git(ctx, "for-each-ref", "--format=%(refname)", "refs/remotes/"); err == nil {
		var names []string
		for _, line := range strings.Split(strings.TrimSpace(refs), "\n") {
			if line != "" {
				names = append(names, line)
			}
		}
		if len(names) > 0 {
			if reachable, err := r.git(ctx, append([]string{"rev-list"}, names...)...); err == nil {
				for _, line := range strings.Split(strings.TrimSpace(reachable), "\n") {
					if line != "" {
						pushed[strings.TrimSpace(line)] = true
					}
				}
			}
		}
	}

	var commits []Commit
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x00")
		if len(parts) < 5 {
			continue
		}
		commits = append(commits, Commit{
			Hash: parts[0], Short: parts[1], Author: parts[2], When: parts[3], Subject: parts[4],
			Pushed: pushed[parts[0]],
		})
	}
	return commits, nil
}

var refSanitizer = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// Snapshot records the current working tree in refs/copher/<label> without
// modifying it. It returns an empty hash for a clean tree.
func (r *Repo) Snapshot(ctx context.Context, label string) (string, error) {
	if label == "" {
		label = "auto"
	}
	label = strings.Trim(refSanitizer.ReplaceAllString(label, "-"), "-.")
	if label == "" {
		label = "auto"
	}
	out, err := r.git(ctx, "stash", "create")
	if err != nil {
		return "", err
	}
	hash := strings.TrimSpace(out)
	if hash == "" {
		return "", nil
	}
	if _, err := r.git(ctx, "update-ref", "refs/copher/"+label, hash); err != nil {
		return "", err
	}
	return hash, nil
}

// PruneSnapshots deletes the oldest refs/copher/* snapshots and reports how many went.
//
// A snapshot ref is the only thing pointing at the commit `git stash create` made, so
// while the ref stands, every blob of that working tree stands with it. Nothing ever
// removed one, which means a workspace snapshotted for a year carries a year of whole
// trees in it, and the Git page lists all of them.
//
// The newest keep are never candidates, and nothing younger than olderThan is touched:
// one bound without the other is either a rotating window nobody asked for or a policy
// that deletes the snapshot taken five minutes ago. Ageing is by committer date rather
// than by ref name, because the name is whatever the turn happened to be called and two
// of them can share it across a month.
//
// A ref that moved between the listing and the delete is left alone: the old value is
// passed to update-ref, so a snapshot taken while this was running is a snapshot this
// pass did not know about.
func (r *Repo) PruneSnapshots(ctx context.Context, keep int, olderThan time.Duration, now time.Time) (int, error) {
	if !r.Available() || olderThan <= 0 {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	out, err := r.git(ctx, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(committerdate:unix)", "refs/copher/")
	if err != nil {
		return 0, err
	}
	type snapshot struct {
		ref  string
		hash string
		at   time.Time
	}
	var refs []snapshot
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) < 3 || !strings.HasPrefix(parts[0], "refs/copher/") {
			continue
		}
		secs, err := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		if err != nil || secs <= 0 {
			continue
		}
		refs = append(refs, snapshot{ref: parts[0], hash: parts[1], at: time.Unix(secs, 0)})
	}
	slices.SortFunc(refs, func(a, b snapshot) int {
		if d := b.at.Compare(a.at); d != 0 {
			return d
		}
		return strings.Compare(a.ref, b.ref)
	})
	cutoff := now.Add(-olderThan)
	removed := 0
	for i, ref := range refs {
		if i < keep || ref.at.After(cutoff) {
			continue
		}
		if _, err := r.git(ctx, "update-ref", "-d", ref.ref, ref.hash); err != nil {
			// Naming the expected value makes this a compare-and-delete: a label that was
			// snapshotted again while this pass ran — "auto" is the ordinary one — now
			// points at a tree taken after the listing, and git refuses to remove it. That
			// refusal is the wanted answer, not a failed pass, so it is only an error when
			// the ref is genuinely gone from under us.
			if still, _ := r.git(ctx, "rev-parse", "--verify", "--quiet", ref.ref); strings.TrimSpace(still) != "" {
				continue
			}
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// CurrentCommit returns HEAD's hash.
func (r *Repo) CurrentCommit(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// PushResult says what a one-click publish did, because the button in the Git page
// does up to three things at once and the screen has to be able to say which.
type PushResult struct {
	Committed bool   `json:"committed"`
	Hash      string `json:"hash,omitempty"`
	Branch    string `json:"branch"`
	Upstream  string `json:"upstream"`
	Output    string `json:"output,omitempty"`
}

// Push stages everything, commits it when there is something to commit, and pushes
// the branch to its upstream.
//
// It is the whole sequence on purpose. "Push" over a dirty worktree pushes nothing —
// git would answer "Everything up-to-date" while the user's edits sit uncommitted —
// so a button with that name has to carry the edits to the remote in the same click;
// splitting it into stage, commit and push would ask the user to perform the three
// steps the button exists to spare them.
//
// Two things are deliberately not guessed. A detached HEAD has no branch to push, and
// a branch without an upstream is pushed to `origin` under its own name — never to
// whichever remote happens to be fetched from, because a first push is what creates a
// branch on somebody's remote. An empty message becomes a subject naming the files, so
// a click always leaves a commit that says something.
func (r *Repo) Push(ctx context.Context, message string) (PushResult, error) {
	st, err := r.Status(ctx)
	if err != nil {
		return PushResult{}, err
	}
	// `status -b` says "HEAD (no branch)" on a detached checkout, and a bare "HEAD"
	// is what rev-parse style answers give; both mean there is nothing to push.
	if st.Branch == "" || st.Branch == "HEAD" || strings.HasPrefix(st.Branch, "HEAD ") {
		return PushResult{}, fmt.Errorf("detached HEAD: check out a branch before pushing")
	}
	res := PushResult{Branch: st.Branch, Upstream: st.Upstream}

	// -A rather than `add .`: deletions are edits too, and the files the user means
	// are the ones the Git page is already listing under "not clean".
	if _, err := r.git(ctx, "add", "-A"); err != nil {
		return res, err
	}
	staged, err := r.git(ctx, "diff", "--cached", "--name-only")
	if err != nil {
		return res, err
	}
	var changed []string
	for _, line := range strings.Split(staged, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			changed = append(changed, line)
		}
	}
	if len(changed) > 0 {
		msg := strings.TrimSpace(message)
		if msg == "" {
			msg = "copher: update " + strings.Join(changed[:min(len(changed), 3)], ", ")
			if len(changed) > 3 {
				msg += fmt.Sprintf(" and %d more", len(changed)-3)
			}
		}
		if _, err := r.git(ctx, "commit", "-m", msg); err != nil {
			return res, err
		}
		res.Committed = true
		if hash, err := r.CurrentCommit(ctx); err == nil {
			res.Hash = hash
		}
	}

	args := []string{"push"}
	if res.Upstream != "" {
		// The upstream field of `status -b` is "origin/main"; push takes the branch's
		// own name and lets the configured upstream be the target.
		args = append(args, res.Upstream[:strings.LastIndex(res.Upstream, "/")], st.Branch)
	} else {
		args = append(args, "-u", "origin", st.Branch)
		res.Upstream = "origin/" + st.Branch
	}
	if out, err := r.gitLimit(ctx, 64<<10, args...); err != nil {
		return res, err
	} else {
		res.Output = strings.TrimSpace(out)
	}
	return res, nil
}

// PushOnly pushes the branch's existing commits without staging or committing
// anything. It is what the per-commit buttons on the log tab call: a push may
// have failed after the commit succeeded (proxy/network trouble), and retrying
// there must not create a second commit out of whatever is in the worktree now.
func (r *Repo) PushOnly(ctx context.Context) (PushResult, error) {
	st, err := r.Status(ctx)
	if err != nil {
		return PushResult{}, err
	}
	if st.Branch == "" || st.Branch == "HEAD" || strings.HasPrefix(st.Branch, "HEAD ") {
		return PushResult{}, fmt.Errorf("detached HEAD: check out a branch before pushing")
	}
	res := PushResult{Branch: st.Branch, Upstream: st.Upstream}

	args := []string{"push"}
	if res.Upstream != "" {
		args = append(args, res.Upstream[:strings.LastIndex(res.Upstream, "/")], st.Branch)
	} else {
		args = append(args, "-u", "origin", st.Branch)
		res.Upstream = "origin/" + st.Branch
	}
	if out, err := r.gitLimit(ctx, 64<<10, args...); err != nil {
		return res, err
	} else {
		res.Output = strings.TrimSpace(out)
	}
	return res, nil
}

// Run executes git inside the repository and returns its output. The read-only
// helpers above cover what the status line and snapshots need; the git tool needs
// the rest of the command set.
func (r *Repo) Run(ctx context.Context, args ...string) (string, error) {
	return r.git(ctx, args...)
}

// RunLimit is Run with an explicit output ceiling.
func (r *Repo) RunLimit(ctx context.Context, limit int, args ...string) (string, error) {
	return r.gitLimit(ctx, limit, args...)
}

func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	return r.gitLimit(ctx, 4<<20, args...)
}

func (r *Repo) gitLimit(ctx context.Context, limit int, args ...string) (string, error) {
	return r.gitEnv(ctx, nil, limit, args...)
}

// gitEnv runs git in the repository with extra variables in front of the caller's
// own. Only the index is ever redirected this way, which is how a working tree gets
// committed without that working tree's index being touched.
func (r *Repo) gitEnv(ctx context.Context, env []string, limit int, args ...string) (string, error) {
	if !r.Available() {
		return "", errors.New("not a git repository")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	return gitEnvLimit(ctx, r.Root, env, limit, args...)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitLimit(ctx, dir, 4<<20, args...)
}

func gitLimit(ctx context.Context, dir string, limit int, args ...string) (string, error) {
	return gitEnvLimit(ctx, dir, nil, limit, args...)
}

func gitEnvLimit(ctx context.Context, dir string, env []string, limit int, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &stdout, limit: limit}
	cmd.Stderr = &limitedWriter{buf: &stderr, limit: 64 << 10}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return stdout.String(), err
		}
		return stdout.String(), fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

type limitedWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	room := w.limit - w.buf.Len()
	if room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

// Rel returns a path relative to the repository root.
func (r *Repo) Rel(path string) string {
	if r == nil || r.Root == "" {
		return path
	}
	rel, err := filepath.Rel(r.Root, path)
	if err != nil {
		return path
	}
	return rel
}
