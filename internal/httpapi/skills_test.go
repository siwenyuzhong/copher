package httpapi_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	copherapp "copher/internal/app"
	"copher/internal/config"
)

type skillList struct {
	Skills []struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Builtin bool   `json:"builtin"`
	} `json:"skills"`
}

func (s skillList) has(name string) bool {
	for _, x := range s.Skills {
		if x.Name == name {
			return true
		}
	}
	return false
}

// A desktop user asks the agent to install a procedure and looks for it in the skills
// panel in the same breath. The list is read from disk on the request, so the panel is
// never showing a snapshot from before the file existed.
func TestSkillsListReadsDiskOnRequest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "http.db"))
	t.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Limits.TurnTimeout = 30 * time.Second
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()

	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	get := func() skillList {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/skills", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer secret")
		res, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/skills = %d", res.StatusCode)
		}
		var out skillList
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	before := get()
	if !before.has("audit-skill") {
		t.Fatalf("the shipped skills must be listed, got %d entries", len(before.Skills))
	}
	for _, s := range before.Skills {
		if s.Builtin && !strings.HasPrefix(s.Path, "builtin:skills/") {
			t.Fatalf("%s reported as builtin from %q", s.Name, s.Path)
		}
	}

	path := filepath.Join(cfg.Workdir, ".copher", "skills", "instep.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\ndescription: Installed mid-session\n---\nSteps.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after := get()
	if !after.has("instep") {
		t.Fatalf("a skill written after the process started must show up on the next request, got %v", names(after))
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if gone := get(); gone.has("instep") {
		t.Fatal("deleting the file takes the skill out of the list on the next request")
	}
}

func names(l skillList) []string {
	var out []string
	for _, s := range l.Skills {
		out = append(out, s.Name)
	}
	return out
}
