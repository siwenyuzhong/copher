package httpapi_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"copher/internal/core"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// The Git page must show the repository of the session being viewed, not the
// daemon's startup directory. This is the exact case the desktop app hits when
// it serves one workspace and the person opens a session in another one.
func TestVCSStatusUsesSessionLocation(t *testing.T) {
	a := newJobAPI(t, nil)
	// The daemon's own directory is deliberately not a repository.
	if _, err := os.Stat(filepath.Join(a.app.Cfg.Workdir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("fixture workdir unexpectedly has .git: %v", err)
	}

	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "config", "user.email", "test@example.com")
	gitIn(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "a.txt")
	gitIn(t, repo, "commit", "-qm", "init")

	var s core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{"location": repo}, &s)

	// Without ?session the server still reports its startup repo.
	code, body := a.call(http.MethodGet, "/api/vcs/status", a.owner, nil)
	if code != http.StatusConflict {
		t.Fatalf("unscoped status = %d %s, want 409 for the non-repo workdir", code, body)
	}

	var st struct {
		Branch string `json:"branch"`
		Clean  bool   `json:"clean"`
	}
	a.must(http.MethodGet, fmt.Sprintf("/api/vcs/status?session=%s", s.ID), a.owner, nil, &st)
	if st.Branch == "" {
		t.Fatal("status from the session repo has no branch")
	}
	if !st.Clean {
		t.Fatal("status from the session repo is not clean")
	}

	// log also follows the session, and reaches the commit made in its repo.
	var logOut struct {
		Commits []struct {
			Subject string `json:"subject"`
		} `json:"commits"`
	}
	a.must(http.MethodGet, fmt.Sprintf("/api/vcs/log?session=%s", s.ID), a.owner, nil, &logOut)
	if len(logOut.Commits) != 1 || logOut.Commits[0].Subject != "init" {
		t.Fatalf("log from the session repo = %+v, want the single init commit", logOut.Commits)
	}
}
