package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/testenv"
	"copher/internal/vcs"
)

// The snapshot refs are the one part of the policy that reaches outside this program:
// a ref in the workspace's repository pins a whole working tree, and nothing else in the
// retention pass touches it. So what is checked here is not the git — that has its own
// tests — but that a pass with the age set asks the repository at all, and that the
// number it answers with is the one reported.

// scratchRepo is a repository with one commit, dated before the window this policy uses,
// so that every ref written onto it is a candidate the moment the age gate is on.
func scratchRepo(t *testing.T) string {
	t.Helper()
	testenv.Binary(t, "git", "the ref stage of a retention pass")
	dir := t.TempDir()
	when := time.Now().AddDate(0, 0, -3).UTC().Format(time.RFC3339)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e",
			"GIT_AUTHOR_DATE="+when, "GIT_COMMITTER_DATE="+when)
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
	run("commit", "-q", "-m", "first")
	for _, label := range []string{"one", "two", "three", "four"} {
		run("update-ref", "refs/copher/"+label, "HEAD")
	}
	return dir
}

func snapshotRefs(t *testing.T, dir string) int {
	t.Helper()
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname)", "refs/copher/")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("listing refs: %v\n%s", err, out)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			n++
		}
	}
	return n
}

func TestPruneAgesOutSnapshotRefsAndReportsIt(t *testing.T) {
	dir := scratchRepo(t)
	if got := snapshotRefs(t, dir); got != 4 {
		t.Fatalf("setup left %d refs, want 4", got)
	}
	cfg := fakeCfg(t)
	cfg.Project = "prj_refs"
	cfg.Root = dir
	cfg.Workdir = dir
	cfg.VCS.Enabled = true
	cfg.Retention.Enabled = true
	cfg.Retention.RefsAge = time.Hour
	cfg.Retention.RefsKeep = 2
	a := newTestApp(t, cfg)
	// New discovers the repository from the configured root; saying it out loud keeps the
	// test about the pass rather than about whether discovery found this directory.
	a.VCS = vcs.Open(dir, config.VCS{Enabled: true})
	if !a.VCS.Available() {
		t.Fatalf("no repository at %s", dir)
	}

	r, err := a.Prune(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Refs != 2 {
		t.Fatalf("the pass reports %d refs, want the two beyond the newest group", r.Refs)
	}
	if got := snapshotRefs(t, dir); got != 2 {
		t.Fatalf("%d refs stand in the repository, want 2", got)
	}
}

// The gate is off by default, and off has to mean the repository is not touched at all:
// a workspace full of a year's snapshots is somebody's history until they say otherwise.
func TestPruneLeavesSnapshotRefsAloneUntilTheAgeIsSet(t *testing.T) {
	dir := scratchRepo(t)
	cfg := fakeCfg(t)
	cfg.Project = "prj_refs"
	cfg.Root = dir
	cfg.Workdir = dir
	cfg.VCS.Enabled = true
	cfg.Retention.Enabled = true
	cfg.Retention.RefsAge = 0
	cfg.Retention.RefsKeep = 1
	a := newTestApp(t, cfg)
	a.VCS = vcs.Open(dir, config.VCS{Enabled: true})

	r, err := a.Prune(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Refs != 0 {
		t.Fatalf("a pass with no age removed %d refs", r.Refs)
	}
	if got := snapshotRefs(t, dir); got != 4 {
		t.Fatalf("%d refs left, want all four that were there", got)
	}
}
