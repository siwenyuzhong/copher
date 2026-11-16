package app

import (
	"path/filepath"
	"testing"

	"copher/internal/config"
)

// newTestApp builds an application over a throwaway database.
//
// DBPath is process-wide (COPHER_DB, then XDG_DATA_HOME, then the user's config
// directory), so a test that calls New without redirecting it writes its fixtures
// into the developer's real session store — dozens of "task task task" conversations
// that then show up in the history picker. Every app test that needs an app goes
// through here.
func newTestApp(t *testing.T, cfg *config.Config) *App {
	t.Helper()
	t.Setenv("COPHER_DB", filepath.Join(t.TempDir(), "app.db"))
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	a, err := New(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}
