package httpapi_test

import (
	"net/http"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// The sidebar's per-workspace "+" creates a session naming that workspace's directory
// while the sidecar serves another one. The session must land in the named directory's
// project — the same project it would get if the sidecar were serving it — or it lists
// under the wrong tenant and groups with the workspace the user clicked away from.
func TestCreateSessionInAnotherWorkspaceLandsInItsProject(t *testing.T) {
	a := newJobAPI(t, nil)
	other := t.TempDir()

	var s core.Session
	a.must(http.MethodPost, "/api/sessions", a.owner, map[string]any{"location": other}, &s)
	if s.Location != other {
		t.Fatalf("location = %q, want %q", s.Location, other)
	}
	want := config.ProjectID(config.ProjectRoot(other))
	if s.ProjectID != want {
		t.Fatalf("project = %q, want %q (the named directory's own project)", s.ProjectID, want)
	}
	if s.ProjectID == a.app.Cfg.Project {
		t.Fatal("the session stayed in the serving workspace's project")
	}
}

// A scoped key creates in its own tenant whatever the body asks for; naming another
// workspace's directory must not hand it a session outside that tenant.
func TestScopedKeyCannotEscapeItsTenantViaLocation(t *testing.T) {
	a := newJobAPI(t, func(cfg *config.Config) {
		cfg.Server.Keys = []config.APIKey{{Token: "tenant-a", Project: "prj_a"}}
	})

	var s core.Session
	a.must(http.MethodPost, "/api/sessions", "tenant-a", map[string]any{"location": t.TempDir()}, &s)
	if s.ProjectID != "prj_a" {
		t.Fatalf("project = %q, want the key's own tenant prj_a", s.ProjectID)
	}
}
