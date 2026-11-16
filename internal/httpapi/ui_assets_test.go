package httpapi

import (
	"io/fs"
	"strings"
	"testing"
)

// The desktop bundle carries this binary and this embed together, so whatever
// ships the /api/sessions/{id}/tasks route must also ship the front end that
// calls it. A stale ui/ — built before the resync fix — would replay events
// again and reopen the CLI-versus-desktop task mismatch, and no Go test of the
// route itself would notice. So the asset tree is searched for the fetch.

func TestEmbeddedUIShipsTheTasksFetch(t *testing.T) {
	shell, err := fs.ReadFile(uiFS, "ui/index.html")
	if err != nil {
		t.Fatalf("reading the embedded shell: %v", err)
	}
	if !strings.Contains(string(shell), "_next/") {
		t.Fatal("the embedded ui/ is not a web build (no _next/ references in index.html)")
	}
	calls := 0
	err = fs.WalkDir(uiFS, "ui", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".js") {
			return err
		}
		data, err := uiFS.ReadFile(path)
		if err != nil {
			return err
		}
		// The template literal survives minification as "/api/sessions/" …
		// "/tasks"; matching both halves pins the route rather than any random
		// string that happens to end in tasks.
		if strings.Contains(string(data), "/api/sessions/") && strings.Contains(string(data), "/tasks") {
			calls++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the embedded assets: %v", err)
	}
	if calls == 0 {
		t.Fatal("the embedded web build never fetches /api/sessions/{id}/tasks — ui/ is stale, run `cd web && npm run build`")
	}
}
