package vcs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/testenv"
)

// A snapshot ref is the only thing holding its commit: left alone forever, it keeps a
// whole working tree alive in the object database and a whole line in the Git page. The
// policy is two bounds at once — the newest few are never candidates, and nothing
// younger than the age is touched — so both are pinned here, on real refs with dates
// that are not today.

// refAt writes a snapshot ref whose commit is dated at, the way a turn a month ago left
// it. commit-tree is used rather than Snapshot because the date has to be somebody's
// past; what lands in refs/copher/ is the same shape either way.
func refAt(t *testing.T, r *Repo, label string, at time.Time) string {
	t.Helper()
	ctx := context.Background()
	stamp := at.UTC().Format(time.RFC3339)
	t.Setenv("GIT_COMMITTER_DATE", stamp)
	t.Setenv("GIT_AUTHOR_DATE", stamp)
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@e")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@e")
	tree, err := r.Run(ctx, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	sha, err := r.Run(ctx, "commit-tree", strings.TrimSpace(tree), "-p", "HEAD", "-m", label)
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.TrimSpace(sha)
	if _, err := r.Run(ctx, "update-ref", "refs/copher/"+label, hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

func listRefs(t *testing.T, r *Repo) []string {
	t.Helper()
	out, err := r.Run(context.Background(), "for-each-ref", "--format=%(refname)", "refs/copher/")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line != "" {
			names = append(names, line)
		}
	}
	return names
}

func TestPruneSnapshotsRemovesTheOldOnesBeyondTheNewestGroup(t *testing.T) {
	testenv.Binary(t, "git", "snapshot pruning")
	dir := repo(t)
	r := open(t, dir)
	now := time.Now().UTC()

	for i := 0; i < 5; i++ {
		refAt(t, r, fmt.Sprintf("old-%d", i), now.AddDate(0, 0, -(i+3)))
	}
	refAt(t, r, "yesterday", now.Add(-26*time.Hour))
	// A snapshot taken the way a turn takes one, just now: it has to survive on both
	// bounds at once, and it is the one ref here that came from production code.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Snapshot(context.Background(), "auto"); err != nil {
		t.Fatal(err)
	}
	if got := len(listRefs(t, r)); got != 7 {
		t.Fatalf("setup left %d refs, want 7", got)
	}

	// keep=2 protects the two newest — and yesterday is one of them, older than the hour
	// this pass gates on, which is the two bounds doing different jobs. The five refs
	// beyond that group are days past an hour old, so all five go.
	removed, err := r.PruneSnapshots(context.Background(), 2, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 5 {
		t.Fatalf("removed %d, want 5", removed)
	}
	left := strings.Join(listRefs(t, r), " ")
	for _, want := range []string{"refs/copher/auto", "refs/copher/yesterday"} {
		if !strings.Contains(left, want) {
			t.Fatalf("%s was removed; refs now: %s", want, left)
		}
	}
	for i := 0; i < 5; i++ {
		if strings.Contains(left, fmt.Sprintf("old-%d", i)) {
			t.Fatalf("refs/copher/old-%d survived: %s", i, left)
		}
	}
}

func TestPruneSnapshotsLeavesTheNewestGroupAloneHoweverOldItIs(t *testing.T) {
	testenv.Binary(t, "git", "the floor a prune never goes below")
	r := open(t, repo(t))
	now := time.Now().UTC()
	for i := 0; i < 4; i++ {
		refAt(t, r, fmt.Sprintf("ancient-%d", i), now.AddDate(-2, 0, -i))
	}
	// Two years old, and still the newest two there are: this is the pass that runs on a
	// workspace nobody has snapshotted since, and it must not be the one that empties it.
	removed, err := r.PruneSnapshots(context.Background(), 2, 30*24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed %d, want the two beyond the newest group", removed)
	}
	if got := len(listRefs(t, r)); got != 2 {
		t.Fatalf("%d refs left, want 2: %v", got, listRefs(t, r))
	}
}

func TestPruneSnapshotsOffMeansNothingIsTouched(t *testing.T) {
	testenv.Binary(t, "git", "the default that history stays")
	r := open(t, repo(t))
	old := time.Now().UTC().AddDate(-3, 0, 0)
	refAt(t, r, "from-2023", old)

	for _, age := range []time.Duration{0, -time.Hour} {
		removed, err := r.PruneSnapshots(context.Background(), 1, age, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if removed != 0 {
			t.Fatalf("an age of %v removed %d refs", age, removed)
		}
	}
	if got := listRefs(t, r); len(got) != 1 {
		t.Fatalf("refs = %v, want the one that was there", got)
	}
	// A directory that is not a repository has no refs to prune and no opinion about it.
	not := Open(t.TempDir(), config.VCS{Enabled: true})
	if removed, err := not.PruneSnapshots(context.Background(), 1, time.Hour, time.Now()); removed != 0 || err != nil {
		t.Fatalf("outside a repository: removed %d, err %v", removed, err)
	}
}
