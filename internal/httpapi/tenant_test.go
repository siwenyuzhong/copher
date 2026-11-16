package httpapi_test

import (
	"net/http"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// The tenant line is drawn by the key, not by the request: a session that belongs to
// another project does not exist for you, and the one endpoint shape that is not a
// listing — read by id — is where a boundary usually leaks.

func createSessionAs(a *jobAPI, token string) core.Session {
	a.t.Helper()
	var s core.Session
	a.must(http.MethodPost, "/api/sessions", token, map[string]any{}, &s)
	if s.ID == "" {
		a.t.Fatal("no session id came back")
	}
	return s
}

func TestAScopedKeyCannotReachAnotherTenantsSession(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{
			{Token: "tenant-a", Project: "prj_a"},
			{Token: "tenant-b", Project: "prj_b"},
		}
	})
	mine := createSessionAs(a, "tenant-a")
	theirs := createSessionAs(a, "tenant-b")
	if mine.ProjectID != "prj_a" || theirs.ProjectID != "prj_b" {
		t.Fatalf("the keys did not create in their own tenants: %q / %q", mine.ProjectID, theirs.ProjectID)
	}

	for _, path := range []string{
		"/api/sessions/" + theirs.ID,
		"/api/sessions/" + theirs.ID + "/messages",
		"/api/sessions/" + theirs.ID + "/events",
		"/api/sessions/" + theirs.ID + "/permissions",
	} {
		if code, _ := a.call(http.MethodGet, path, "tenant-a", nil); code != http.StatusNotFound {
			t.Fatalf("GET %s -> %d, want 404", path, code)
		}
	}
	// The mutating half of the same surface, including the two handlers that go
	// straight to the store rather than through an Actor.
	if code, _ := a.call(http.MethodPatch, "/api/sessions/"+theirs.ID, "tenant-a", map[string]any{"title": "yours now"}); code != http.StatusNotFound {
		t.Fatalf("PATCH -> %d, want 404", code)
	}
	if code, _ := a.call(http.MethodPost, "/api/sessions/"+theirs.ID+"/fork", "tenant-a", map[string]any{"messageIndex": 0}); code != http.StatusNotFound {
		t.Fatalf("fork -> %d, want 404", code)
	}
	if code, _ := a.call(http.MethodDelete, "/api/sessions/"+theirs.ID, "tenant-a", nil); code != http.StatusNotFound {
		t.Fatalf("delete -> %d, want 404", code)
	}

	// The tenant's own session is untouched, and its owner still reaches everything:
	// the master token carries no scope, which is what "the owner" means here.
	if code, _ := a.call(http.MethodGet, "/api/sessions/"+theirs.ID, a.owner, nil); code != http.StatusOK {
		t.Fatalf("the owner reading another project's session -> %d, want 200", code)
	}
	var list struct {
		Sessions []core.Session `json:"sessions"`
	}
	a.must(http.MethodGet, "/api/sessions", "tenant-a", nil, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].ID != mine.ID {
		t.Fatalf("tenant a lists %+v", list.Sessions)
	}
	if code, _ := a.call(http.MethodDelete, "/api/sessions/"+mine.ID, "tenant-a", nil); code != http.StatusNoContent {
		t.Fatalf("a tenant deleting its own session -> %d, want 204", code)
	}
}
