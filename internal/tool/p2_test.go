package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/testenv"
)

// gitRepo builds a throwaway repository with one commit and a dirty file.
func gitRepo(t *testing.T) string {
	t.Helper()
	testenv.Binary(t, "git", "the git-backed tools and repository snapshots")
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func gitEnv(dir string) *Env {
	cfg := &config.Config{}
	cfg.VCS.Enabled = true
	return &Env{SessionID: "ses_1", Workdir: dir, Root: dir, Config: cfg}
}

func gitCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return (Git{}).Execute(context.Background(), env, raw)
}

func TestGitStatusDiffLog(t *testing.T) {
	dir := gitRepo(t)
	env := gitEnv(dir)

	res, err := gitCall(t, env, map[string]any{"op": "status"})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(res.Output, "main") || !strings.Contains(res.Output, "a.txt") {
		t.Fatalf("status = %q", res.Output)
	}

	res, err = gitCall(t, env, map[string]any{"op": "diff"})
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	if !strings.Contains(res.Output, "+two") {
		t.Fatalf("diff = %q", res.Output)
	}

	res, err = gitCall(t, env, map[string]any{"op": "log"})
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	if !strings.Contains(res.Output, "first") {
		t.Fatalf("log = %q", res.Output)
	}

	res, err = gitCall(t, env, map[string]any{"op": "show", "name": "HEAD"})
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	if !strings.Contains(res.Output, "first") {
		t.Fatalf("show = %q", res.Output)
	}
}

func TestGitCommitAndBranch(t *testing.T) {
	dir := gitRepo(t)
	env := gitEnv(dir)

	if _, err := gitCall(t, env, map[string]any{"op": "commit", "message": "second", "paths": []string{"a.txt"}}); err != nil {
		t.Fatalf("commit: %v", err)
	}
	res, err := gitCall(t, env, map[string]any{"op": "log"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "second") {
		t.Fatalf("log after commit = %q", res.Output)
	}
	// An empty message would be a git usage error; saying so here is clearer.
	if _, err := gitCall(t, env, map[string]any{"op": "commit", "message": "  "}); err == nil {
		t.Fatal("commit without a message must fail")
	}

	if _, err := gitCall(t, env, map[string]any{"op": "branch", "name": "feature"}); err != nil {
		t.Fatalf("branch: %v", err)
	}
	res, err = gitCall(t, env, map[string]any{"op": "branch"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "feature") {
		t.Fatalf("branch list = %q", res.Output)
	}

	// Commit a change on main, move to feature, and check the tree follows HEAD.
	if err := os.WriteFile(filepath.Join(dir, "main_only.txt"), []byte("m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := gitCall(t, env, map[string]any{"op": "commit", "message": "on main", "paths": []string{"main_only.txt"}}); err != nil {
		t.Fatalf("commit on main: %v", err)
	}
	if _, err := gitCall(t, env, map[string]any{"op": "checkout", "name": "feature"}); err != nil {
		t.Fatalf("checkout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "main_only.txt")); !os.IsNotExist(err) {
		t.Fatal("checkout left a main-only file behind")
	}
}

func TestGitRefusesBadArguments(t *testing.T) {
	dir := gitRepo(t)
	env := gitEnv(dir)

	// A value starting with a dash would reach git as an option, changing what the
	// command does; the tool has to say no before exec'ing anything.
	for _, v := range []map[string]any{
		{"op": "show", "name": "--help"},
		{"op": "diff", "path": "-rf"},
		{"op": "branch", "name": "-d"},
		{"op": "checkout", "name": "-f"},
		{"op": "commit", "message": "x", "paths": []string{"--amend"}},
	} {
		if _, err := gitCall(t, env, v); err == nil {
			t.Fatalf("want an error for %v", v)
		} else if !strings.Contains(err.Error(), "dash") {
			t.Fatalf("error for %v = %v", v, err)
		}
	}
	if _, err := gitCall(t, env, map[string]any{"op": "merge"}); err == nil {
		t.Fatal("unknown op must fail")
	}
	if _, err := gitCall(t, env, map[string]any{"op": "status", "limit": 300}); err != nil {
		t.Fatalf("limit is ignored, not fatal: %v", err)
	}
}

func TestGitOutsideRepository(t *testing.T) {
	dir := t.TempDir()
	env := gitEnv(dir)
	if _, err := gitCall(t, env, map[string]any{"op": "status"}); err == nil {
		t.Fatal("want an error outside a repository")
	} else if !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("err = %v", err)
	}

	cfg := &config.Config{}
	plain := &Env{SessionID: "ses_1", Workdir: dir, Root: dir, Config: cfg}
	if _, err := gitCall(t, plain, map[string]any{"op": "status"}); err == nil {
		t.Fatal("a disabled vcs must not run git")
	} else if !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("err = %v", err)
	}
}

func TestGitAuthorizationIsPerOp(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"op": "commit", "message": "x"})
	action, resources, err := (Git{}).Authorize(raw)
	if err != nil {
		t.Fatal(err)
	}
	if action != "git" || resources[0] != "git:commit" {
		t.Fatalf("action=%q resources=%v", action, resources)
	}
	if !(Git{}).Mutating() {
		t.Fatal("git must run in the serial batch, because it can write")
	}
}

// writeFixture puts a few files in a temp tree for the search tests.
func writeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"a.go":    "package main\n\nfunc Hello() {\n\tprintln(\"needle one\")\n}\n",
		"b/b.go":  "package b\n\nvar Needle = 2\n",
		"c.txt":   "nothing here\n",
		"sub.txt": "needle in a second file\n",
	}
	if err := os.MkdirAll(filepath.Join(dir, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func grepCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return (Grep{}).Execute(ctx, env, raw)
}

func envWith(dir string, ripgrep bool) *Env {
	cfg := &config.Config{}
	cfg.Grep.UseRipgrep = ripgrep
	return &Env{SessionID: "ses_1", Workdir: dir, Root: dir, Config: cfg}
}

func TestGrepBackendsAgree(t *testing.T) {
	dir := writeFixture(t)
	testenv.Binary(t, "rg", "the ripgrep search backend and its agreement with the built-in walker")
	for _, query := range []map[string]any{
		{"pattern": "needle"},
		{"pattern": "Needle", "caseSensitive": true},
		{"pattern": "func Hello"},
		{"pattern": "package", "include": "*.go"},
		{"pattern": "nothing here"},
	} {
		walk, err := grepCall(t, envWith(dir, false), query)
		if err != nil {
			t.Fatalf("walker %v: %v", query, err)
		}
		rg, err := grepCall(t, envWith(dir, true), query)
		if err != nil {
			t.Fatalf("ripgrep %v: %v", query, err)
		}
		if walk.Output != rg.Output {
			t.Fatalf("query %v disagrees:\nwalker:\n%s\nripgrep:\n%s", query, walk.Output, rg.Output)
		}
		pattern, _ := query["pattern"].(string)
		if !strings.Contains(strings.ToLower(walk.Output), strings.ToLower(pattern)) && !strings.Contains(walk.Output, "No matches") {
			t.Fatalf("query %v found nothing: %q", query, walk.Output)
		}
	}
}

func TestGrepRipgrepHonoursLimit(t *testing.T) {
	testenv.Binary(t, "rg", "the ripgrep search backend and its agreement with the built-in walker")
	dir := t.TempDir()
	var b strings.Builder
	for i := 0; i < 50; i++ {
		fmt.Fprintf(&b, "line %d needle\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, "many.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := grepCall(t, envWith(dir, true), map[string]any{"pattern": "needle", "limit": 7})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "limited to 7 matches") {
		t.Fatalf("output = %q", res.Output)
	}
	if lines := strings.Count(res.Output, "needle"); lines != 7 {
		t.Fatalf("want 7 matches, got %d in %q", lines, res.Output)
	}
}

func TestGrepRipgrepBadPatternFallsBack(t *testing.T) {
	testenv.Binary(t, "rg", "the ripgrep search backend and its agreement with the built-in walker")
	dir := writeFixture(t)
	// An unbalanced paren is invalid in both engines; whichever one answers, the
	// search must report a pattern problem instead of crashing the turn.
	res, err := grepCall(t, envWith(dir, true), map[string]any{"pattern": "("})
	if err == nil && !strings.Contains(res.Output, "ripgrep failed") {
		t.Fatalf("want a pattern error, got %q / %v", res.Output, err)
	}
}
