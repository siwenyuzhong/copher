package httpapi_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/core"
)

func writeFile(dir, name, content string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
}

func trimHash(out string) string {
	return strings.TrimSpace(out)
}

func TestDeleteSentryEventRemovesOneTrailRow(t *testing.T) {
	a := newJobAPI(t, nil)
	first := core.SentryEvent{ID: "evt_1", ProjectID: a.app.Cfg.Project, SessionID: "ses_1", Kind: core.SentryNudged, Round: 1}
	second := core.SentryEvent{ID: "evt_2", ProjectID: a.app.Cfg.Project, SessionID: "ses_2", Kind: core.SentryResolved}
	if err := a.app.Store.SaveSentryEvent(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := a.app.Store.SaveSentryEvent(t.Context(), second); err != nil {
		t.Fatal(err)
	}

	if code, body := a.call(http.MethodDelete, "/api/sentry/events/evt_1", a.owner, nil); code != http.StatusOK {
		t.Fatalf("delete sentry event = %d %s", code, body)
	}

	var out struct {
		Events []core.SentryEvent `json:"events"`
	}
	a.must(http.MethodGet, "/api/sentry", a.owner, nil, &out)
	if len(out.Events) != 1 || out.Events[0].ID != "evt_2" {
		t.Fatalf("events after delete = %+v, want only evt_2", out.Events)
	}
}

func TestDeleteVcsCommitHidesOnlyTheLogEntry(t *testing.T) {
	a := newJobAPI(t, nil)
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "config", "user.email", "test@example.com")
	gitIn(t, repo, "config", "user.name", "Test")
	if err := writeFile(repo, "a.txt", "one\n"); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "a.txt")
	gitIn(t, repo, "commit", "-qm", "first")
	hash := trimHash(gitIn(t, repo, "rev-parse", "HEAD"))
	if err := writeFile(repo, "a.txt", "two\n"); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "a.txt")
	gitIn(t, repo, "commit", "-qm", "second")

	var s core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{"location": repo}, &s)
	path := "/api/vcs/log?session=" + s.ID
	var before struct {
		Commits []struct {
			Hash    string `json:"hash"`
			Subject string `json:"subject"`
		} `json:"commits"`
	}
	a.must(http.MethodGet, path, a.owner, nil, &before)
	if len(before.Commits) != 2 {
		t.Fatalf("log before delete = %+v, want 2 commits", before.Commits)
	}

	if code, body := a.call(http.MethodDelete, "/api/vcs/log?session="+s.ID, a.owner, map[string]any{"hash": hash}); code != http.StatusOK {
		t.Fatalf("delete vcs log entry = %d %s", code, body)
	}
	var after struct {
		Commits []struct {
			Hash    string `json:"hash"`
			Subject string `json:"subject"`
		} `json:"commits"`
	}
	a.must(http.MethodGet, path, a.owner, nil, &after)
	if len(after.Commits) != 1 || after.Commits[0].Subject != "second" {
		t.Fatalf("log after delete = %+v, want only second", after.Commits)
	}
	// The repository itself is untouched: the commit is still there, and hiding
	// is only a view preference for this tenant and repo.
	if got := trimHash(gitIn(t, repo, "rev-parse", "HEAD~1")); got != hash {
		t.Fatalf("git history changed: HEAD~1 = %s, want %s", got, hash)
	}
}
