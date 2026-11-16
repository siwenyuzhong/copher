package httpapi_test

import (
	"net/http"
	"testing"

	"copher/internal/config"
	"copher/internal/store"
)

type viewList struct {
	Views []store.SessionView `json:"views"`
}

// A mark is a write to another project's row the moment the session is not yours,
// so the pin button inherits the same boundary as delete and fork: the session
// does not exist for you.
func TestSessionViewsStopAtTheTenantLine(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "tenant-a", Project: "prj_a"},
			{Token: "tenant-b", Project: "prj_b"},
			{Token: "watcher", Project: "prj_a", ReadOnly: true},
		}
	})
	mine := createSessionAs(a, "tenant-a")
	theirs := createSessionAs(a, "tenant-b")

	if code, _ := a.call(http.MethodPatch, "/api/sessions/"+theirs.ID+"/view", "tenant-a", map[string]any{"pinned": true}); code != http.StatusNotFound {
		t.Fatalf("marking another tenant's session -> %d, want 404", code)
	}
	// Marking is a write, whatever the read-only key was told it may do.
	if code, _ := a.call(http.MethodPatch, "/api/sessions/"+mine.ID+"/view", "watcher", map[string]any{"pinned": true}); code != http.StatusForbidden {
		t.Fatalf("a read-only key pinning -> %d, want 403", code)
	}
	if code, _ := a.call(http.MethodPatch, "/api/sessions/"+mine.ID+"/view", "tenant-a", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("a patch that names no flag -> %d, want 400", code)
	}
	if code, _ := a.call(http.MethodPatch, "/api/sessions/nope/view", a.owner, map[string]any{"pinned": true}); code != http.StatusNotFound {
		t.Fatalf("marking a session that was never created -> %d, want 404", code)
	}
}

func TestSessionViewMarksRoundTrip(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{{Token: "tenant-a", Project: "prj_a"}}
	})
	mine := createSessionAs(a, "tenant-a")

	var pinned store.SessionView
	a.must(http.MethodPatch, "/api/sessions/"+mine.ID+"/view", "tenant-a", map[string]any{"pinned": true}, &pinned)
	if pinned.SessionID != mine.ID || !pinned.Pinned || pinned.Archived {
		t.Fatalf("pinning returned %+v", pinned)
	}
	if pinned.UpdatedAt.IsZero() {
		t.Fatal("a mark without a timestamp cannot be ordered")
	}
	// The second button says nothing about the first, so the first stays.
	var both store.SessionView
	a.must(http.MethodPatch, "/api/sessions/"+mine.ID+"/view", "tenant-a", map[string]any{"archived": true}, &both)
	if !both.Pinned || !both.Archived {
		t.Fatalf("archiving clobbered the pin: %+v", both)
	}

	var list viewList
	a.must(http.MethodGet, "/api/session-views", "tenant-a", nil, &list)
	if len(list.Views) != 1 || list.Views[0].SessionID != mine.ID {
		t.Fatalf("the tenant lists %+v", list.Views)
	}
	// The owner carries no scope, so it names the project it wants to see.
	var all viewList
	a.must(http.MethodGet, "/api/session-views?projectID=*", a.owner, nil, &all)
	if len(all.Views) != 1 {
		t.Fatalf("every tenant = %+v", all.Views)
	}

	a.must(http.MethodDelete, "/api/sessions/"+mine.ID, "tenant-a", nil, nil)
	var gone viewList
	a.must(http.MethodGet, "/api/session-views", "tenant-a", nil, &gone)
	if gone.Views == nil {
		t.Fatal("an empty list must serialise as [], a client should not special-case null")
	}
	if len(gone.Views) != 0 {
		t.Fatalf("the marks outlived the session: %+v", gone.Views)
	}
}
