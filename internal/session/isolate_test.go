package session_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/session"
	"copher/internal/store"
	"copher/internal/testenv"
	"copher/internal/vcs"
)

// repoEnv is a manager whose workspace is a real repository — the only thing a
// private working tree can be copied from. The database lives outside it, so a test
// about working trees is not also a test about where sqlite put its file.
func repoEnv(t *testing.T) (*env, string) {
	t.Helper()
	testenv.Binary(t, "git", "a delegated session's private working tree")
	home := t.TempDir()
	repo := t.TempDir()
	mustGit(t, repo, "init", "-q", "-b", "main")
	writeIn(t, repo, "a.txt", "one\n")
	writeIn(t, repo, "src/b.txt", "two\n")
	mustGit(t, repo, "add", "-A")
	mustGit(t, repo, "commit", "-q", "-m", "first")

	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("COPHER_MODEL", "")
	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenSQLite(filepath.Join(home, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(st, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { mgr.Close(); st.Close() })
	e := &env{cfg: cfg, st: st, mgr: mgr}
	// A delegate needs the budget for its level, isolated or not. general gets the
	// extra level so a test can reach the case of a session already inside a copy.
	for name, depth := range map[string]int{"build": 1, "general": 2} {
		ag := e.cfg.Agents[name]
		ag.SubagentDepth = depth
		e.cfg.Agents[name] = ag
	}
	return e, repo
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func writeIn(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readIn(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(data)
}

// workRunner is a model that answers by writing a file wherever it was put, and by
// saying what it wrote. Where it was put is the manager's promise, which is what
// these tests are about; the writing is only how the promise gets checked.
//
// It also reads back what it was told to look at, because the interesting part of a
// private tree is the moment the child is standing in it: by the time the delegation
// returns, the checkout is gone and nothing left on disk can say what it held.
type workRunner struct {
	rel string
	see []string

	mu    sync.Mutex
	sites []string
	roots []string
	seen  map[string]string
}

func (r *workRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	dir := h.Workdir()
	r.mu.Lock()
	r.sites = append(r.sites, dir)
	r.roots = append(r.roots, h.Meta().SandboxRoot)
	if r.seen == nil {
		r.seen = map[string]string{}
	}
	for _, rel := range r.see {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			r.seen[rel] = "unreadable: " + err.Error()
			continue
		}
		r.seen[rel] = string(data)
	}
	r.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, filepath.FromSlash(r.rel))), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(r.rel)), []byte(p.Text+"\n"), 0o644); err != nil {
		return err
	}
	msg := &core.Message{
		ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
		Parts: []*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: "wrote " + r.rel + " from " + dir}},
	}
	h.AppendMessage(msg)
	h.UpdateMessage(msg)
	return nil
}

func (r *workRunner) places() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sites...)
}

// rootAt is the writable root the child was given while it ran, which is the part of
// the copy no reply can show: by the time the delegation returns, the tree it names
// has been deleted.
func (r *workRunner) rootAt(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.roots) {
		return ""
	}
	return r.roots[i]
}

func (r *workRunner) saw(rel string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[rel]
}

// coversPath answers the relative-path containment question from outside the package,
// because these tests are about what a session was handed rather than how it computes
// it.
func coversPath(rel string) bool {
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func parentAt(t *testing.T, e *env, loc string) core.Session {
	t.Helper()
	meta, err := e.mgr.Create(context.Background(), session.CreateInput{Title: "p", Agent: "build", Location: loc})
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

// assertNoWorktrees is the promise that a delegation leaves nothing behind: the
// checkout is gone from disk and from git's memory of the repository, and so is the
// directory that held it — an empty one is still a thing a person finds in their
// workspace and has to explain to themselves.
func assertNoWorktrees(t *testing.T, repo string) {
	t.Helper()
	if out := strings.TrimSpace(gitOut(t, repo, "worktree", "list")); strings.Contains(out, ".copher") {
		t.Fatalf("git still holds a private checkout:\n%s", out)
	}
	root := filepath.Join(repo, ".copher", "wt")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("a delegation left something behind in %s: %v", root, names)
	}
}

// TestIsolateRunsTheChildAwayFromTheCaller is the whole point: the child writes a
// file and the caller's tree does not have it, because they were never in the same
// directory. What the child did comes back as a patch, not as a surprise in the
// working tree.
func TestIsolateRunsTheChildAwayFromTheCaller(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	// The caller's own unfinished business, which the copy has to carry with it.
	writeIn(t, repo, "a.txt", "one\nhalf-done\n")
	writeIn(t, repo, "scratch.txt", "untracked\n")

	r := &workRunner{rel: "notes/result.md", see: []string{"src/b.txt", "a.txt", "scratch.txt"}}
	e.mgr.SetRunner(r)
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "the answer is 42", core.SpawnOptions{Isolate: true})
	if err != nil {
		t.Fatalf("isolated spawn: %v", err)
	}
	sites := r.places()
	if len(sites) != 1 {
		t.Fatalf("the runner ran %d times", len(sites))
	}
	if filepath.Clean(sites[0]) == filepath.Clean(repo) {
		t.Fatalf("the isolated child worked in the caller's directory: %s", sites[0])
	}
	if !strings.Contains(sites[0], filepath.Join(".copher", "wt")) {
		t.Fatalf("the child worked at %s, outside the workspace's own private trees", sites[0])
	}
	// The child sees the caller's state as it was: a committed file, the caller's
	// half-finished edit of another, and a file git has never seen.
	for _, want := range []struct{ rel, content string }{
		{"src/b.txt", "two\n"},
		{"a.txt", "one\nhalf-done\n"},
		{"scratch.txt", "untracked\n"},
	} {
		if got := r.saw(want.rel); got != want.content {
			t.Fatalf("the checkout did not carry %s: got %q want %q", want.rel, got, want.content)
		}
	}
	// The caller's tree is exactly as it was, and the child's work is in the reply.
	if got := readIn(t, repo, "a.txt"); got != "one\nhalf-done\n" {
		t.Fatalf("the child reached the caller's file: %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "notes", "result.md")); !os.IsNotExist(err) {
		t.Fatal("the child's file landed in the caller's tree")
	}
	for _, want := range []string{"*** Add File: notes/result.md", "+the answer is 42", "*** Begin Patch"} {
		if !strings.Contains(res.Patch, want) {
			t.Fatalf("the patch lost %q:\n%s", want, res.Patch)
		}
	}
	if len(res.PatchNotes) != 0 {
		t.Fatalf("the patch carried something it should have said about: %q", res.PatchNotes)
	}
	if !strings.Contains(res.Text, "notes/result.md") {
		t.Fatalf("the child's answer is missing: %q", res.Text)
	}
	// Afterwards there is nothing left of the copy, and the session's record points
	// somewhere that exists.
	assertNoWorktrees(t, repo)
	child, err := e.mgr.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Clean(child.Meta().Location); got != filepath.Clean(repo) {
		t.Fatalf("the finished child still points at its deleted tree: %s", got)
	}
}

// TestIsolateConfinesTheChildToItsOwnCopy is the half of isolation a reply cannot
// show. A child standing in a private tree whose tools are still allowed to write
// anywhere in the workspace can go back through an absolute path and edit the very
// files it was copied away from; the copy then holds nothing but the work it forgot
// to do somewhere else.
func TestIsolateConfinesTheChildToItsOwnCopy(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	r := &workRunner{rel: "notes/result.md"}
	e.mgr.SetRunner(r)
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "confined work", core.SpawnOptions{Isolate: true})
	if err != nil {
		t.Fatalf("isolated spawn: %v", err)
	}
	root := r.rootAt(0)
	if root == "" {
		t.Fatal("the isolated child was given no root of its own")
	}
	site := r.places()[0]
	if rel, err := filepath.Rel(root, site); err != nil || !coversPath(rel) {
		t.Fatalf("the child works at %s, which is not inside the root it was given (%s)", site, root)
	}
	if rel, err := filepath.Rel(root, repo); err == nil && coversPath(rel) {
		t.Fatalf("the root handed to the child reaches the caller's tree: %s contains %s", root, repo)
	}
	// The record of a finished child is a session in the shared directory again: it
	// keeps no claim on a checkout that has been deleted out from under it.
	child, err := e.mgr.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if got := child.Meta().SandboxRoot; got != "" {
		t.Fatalf("the finished child is still confined to %s", got)
	}
}

// A child sharing the tree keeps the workspace as its root, so the confinement is
// something only a copy needs.
func TestSharedChildKeepsTheWorkspaceRoot(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	r := &workRunner{rel: "shared.txt"}
	e.mgr.SetRunner(r)
	if _, err := e.mgr.Spawn(context.Background(), parent, "general", "shared work", core.SpawnOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := r.rootAt(0); got != "" {
		t.Fatalf("a child working in the shared directory was confined to %s", got)
	}
}

// Two children writing the same path is the failure the shared directory cannot
// avoid: the second one overwrites the first, and the caller is told both succeeded.
func TestIsolateKeepsSiblingsOffTheSameFile(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	r := &workRunner{rel: "shared.txt"}
	e.mgr.SetRunner(r)

	out := e.mgr.SpawnAll(context.Background(), parent, []core.SubagentTask{
		{Agent: "general", Prompt: "first says one", Isolate: true},
		{Agent: "general", Prompt: "second says two", Isolate: true},
	}, core.SpawnOptions{}, 2)
	if len(out) != 2 {
		t.Fatalf("%d outcomes", len(out))
	}
	sites := r.places()
	if len(sites) != 2 {
		t.Fatalf("the runner ran %d times", len(sites))
	}
	if filepath.Clean(sites[0]) == filepath.Clean(sites[1]) {
		t.Fatalf("both children worked in %s", sites[0])
	}
	kept := map[string]bool{}
	for i, o := range out {
		if o.Err != "" {
			t.Fatalf("task %d failed: %s", i, o.Err)
		}
		kept[strings.TrimSpace(o.Result.Patch)] = true
	}
	if len(kept) != 2 {
		t.Fatalf("the two children handed back the same patch; one overwrote the other:\n%v", kept)
	}
	for _, want := range []string{"first says one", "second says two"} {
		found := false
		for patch := range kept {
			if strings.Contains(patch, want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("no patch carries %q, so its work is lost:\n%v", want, kept)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "shared.txt")); !os.IsNotExist(err) {
		t.Fatal("a shared file appeared in the caller's tree without being asked for")
	}
	assertNoWorktrees(t, repo)
}

// A delegation that cannot be honoured says so. Running it in the shared directory
// instead would leave the caller believing it had a private tree, and reporting work
// that never touched a file.
func TestIsolateRefusesWithoutARepository(t *testing.T) {
	e, _ := repoEnv(t)
	dir := t.TempDir()
	parent := parentAt(t, e, dir)
	r := &workRunner{rel: "x.txt"}
	e.mgr.SetRunner(r)
	_, err := e.mgr.Spawn(context.Background(), parent, "general", "try", core.SpawnOptions{Isolate: true})
	if err == nil {
		t.Fatal("a directory with no repository cannot be copied")
	}
	if !strings.Contains(err.Error(), "git repository") {
		t.Fatalf("unhelpful refusal: %v", err)
	}
	if len(r.places()) != 0 {
		t.Fatal("the child ran anyway")
	}
}

// The copy is a copy of a repository, so a child of a child would be handing its
// changes to a tree that only exists as a reply not sent yet.
func TestIsolateRefusesToCopyAPrivateTree(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	outer := &workRunner{rel: "outer.txt"}
	e.mgr.SetRunner(outer)
	first, err := e.mgr.Spawn(context.Background(), parent, "general", "outer work", core.SpawnOptions{Isolate: true})
	if err != nil {
		t.Fatal(err)
	}
	assertNoWorktrees(t, repo)

	// The nested case is a session whose directory is a checkout. That is what an
	// isolated child's record looks like while it runs, so build one from the same
	// parts: a private tree inside the workspace.
	meta, err := e.mgr.Create(context.Background(), session.CreateInput{
		Agent: "general", Title: "in a checkout", ParentID: parent.ID,
		Location: filepath.Join(repo, ".copher", "wt", parent.ID, "made-by-hand"), Depth: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(meta.Location, 0o755); err != nil {
		t.Fatal(err)
	}
	// A repository of its own, in the place a private checkout would be.
	mustGit(t, meta.Location, "init", "-q", "-b", "main")
	writeIn(t, meta.Location, "inside.txt", "here\n")
	mustGit(t, meta.Location, "add", "-A")
	mustGit(t, meta.Location, "commit", "-q", "-m", "nested")

	inner := &workRunner{rel: "inner.txt"}
	e.mgr.SetRunner(inner)
	if _, err := e.mgr.Spawn(context.Background(), meta, "general", "nested work", core.SpawnOptions{Isolate: true}); err == nil {
		t.Fatal("a private tree must not be copied further")
	} else if !strings.Contains(err.Error(), "private tree") {
		t.Fatalf("unhelpful refusal: %v", err)
	}
	if len(inner.places()) != 0 {
		t.Fatal("the nested child ran anyway")
	}
	if first.SessionID == "" {
		t.Fatal("the outer session never ran")
	}
}

// A child that never got an answer, a turn the user cancelled, a session that
// failed: the copy still cannot outlive any of them.
func TestIsolateCleansUpAfterAFailedChild(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	e.mgr.SetRunner(&silentRunner{})
	_, err := e.mgr.Spawn(context.Background(), parent, "general", "nothing to say", core.SpawnOptions{Isolate: true})
	if err == nil {
		t.Fatal("a child that says nothing is a failure")
	}
	assertNoWorktrees(t, repo)
}

// silentRunner produces no text at all, which is the shape of a run that died
// halfway.
type silentRunner struct{}

func (silentRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	msg := &core.Message{ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
		Parts: []*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: ""}}}
	h.AppendMessage(msg)
	h.UpdateMessage(msg)
	return nil
}

// The untracked file is the case a plain `git stash create` would have lost, and the
// one most likely to be the reason the caller asked for a copy at all.
func TestIsolateCarriesTheCallersUntrackedFiles(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	writeIn(t, repo, "draft/plan.md", "the caller's draft\n")
	r := &readRunner{rel: "draft/plan.md"}
	e.mgr.SetRunner(r)
	res, err := e.mgr.Spawn(context.Background(), parent, "general", "read the draft", core.SpawnOptions{Isolate: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "the caller's draft") {
		t.Fatalf("the child could not read the caller's untracked file: %q", res.Text)
	}
	assertNoWorktrees(t, repo)
}

// readRunner answers with the contents of a file it was pointed at, so a test can
// ask what the child's directory actually held.
type readRunner struct{ rel string }

func (r readRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	data, err := os.ReadFile(filepath.Join(h.Workdir(), filepath.FromSlash(r.rel)))
	text := string(data)
	if err != nil {
		text = "could not read " + r.rel + ": " + err.Error()
	}
	msg := &core.Message{ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
		Parts: []*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: text}}}
	h.AppendMessage(msg)
	h.UpdateMessage(msg)
	return nil
}

// A process that ended mid-delegation leaves the checkout behind, and git counts each
// leftover as another copy of the repository until somebody prunes it. The sweep is
// the somebody.
func TestSweepWorktreesForgetsWhatADeadProcessHeld(t *testing.T) {
	e, repo := repoEnv(t)
	parent := parentAt(t, e, repo)
	r := &workRunner{rel: "x.txt"}
	e.mgr.SetRunner(r)

	// Stand in for the tree a spawn opened and never closed.
	rt := vcs.Open(repo, e.cfg.VCS)
	if !rt.Available() {
		t.Fatal("the fixture is not a repository")
	}
	base, err := rt.CaptureTree(context.Background(), "leftover")
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(repo, ".copher", "wt", parent.ID, "orphan")
	if err := rt.AddWorktree(context.Background(), dst, base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a.txt")); err != nil {
		t.Fatalf("the fixture checkout is missing: %v", err)
	}
	session.SweepWorktrees(e.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("the leftover is still on disk: %v", err)
	}
	assertNoWorktrees(t, repo)
	// Sweeping a workspace with nothing to sweep is not news, and not a failure.
	session.SweepWorktrees(e.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
}
