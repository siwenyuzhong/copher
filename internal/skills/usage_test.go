package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readUsage reads the telemetry file a test just exercised.
func readUsage(t *testing.T, dir string) usageFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".copher", "skills", "usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := parseUsage(data)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestLoadBodyRecordsUsage(t *testing.T) {
	cfg, dir := skillEnv(t)
	skillsDir := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skillsDir, "alpha.md"), "---\ndescription: Flat file\n---\nBody.\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.LoadBody("alpha"); !ok {
		t.Fatal("alpha did not load")
	}
	if _, ok := cat.LoadBody("alpha"); !ok {
		t.Fatal("alpha did not load twice")
	}
	u := readUsage(t, dir)
	if u["alpha"].Count != 2 {
		t.Fatalf("count = %d, want 2", u["alpha"].Count)
	}
	if u["alpha"].Last == "" {
		t.Fatal("last load time not recorded")
	}
	// A name that never loaded must not appear in the file.
	if _, ok := u["ghost"]; ok {
		t.Fatal("unknown skill recorded")
	}
}

func TestIndexWithUsageManifestSortsAndKeeps(t *testing.T) {
	cfg, dir := skillEnv(t)
	skillsDir := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skillsDir, "aaa.md"), "---\ndescription: First\n---\nBody.\n")
	write(t, filepath.Join(skillsDir, "bbb.md"), "---\ndescription: Second\n---\nBody.\n")
	write(t, filepath.Join(skillsDir, "ccc.md"), "---\ndescription: Third\n---\nBody.\n")
	// bbb is the workhorse, ccc has one load, aaa never loaded.
	write(t, filepath.Join(skillsDir, "usage.json"),
		`{"bbb": {"count": 5, "last": "2026-01-01T00:00:00Z"}, "ccc": {"count": 1, "last": "2026-01-02T00:00:00Z"}}`)
	write(t, filepath.Join(skillsDir, "manifest.jsonc"),
		"// sort the index by what the model actually opens\n{\"sort\": \"usage\", \"keep\": 2}\n")

	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	idx := cat.Index()
	lines := strings.Split(strings.TrimSpace(idx), "\n")
	if len(lines) != 2 {
		t.Fatalf("index kept %d lines, want 2:\n%s", len(lines), idx)
	}
	if !strings.HasPrefix(lines[0], "- bbb:") {
		t.Fatalf("first line = %q, want bbb (most used)", lines[0])
	}
	if !strings.HasPrefix(lines[1], "- ccc:") {
		t.Fatalf("second line = %q, want ccc (one load beats none)", lines[1])
	}
}

func TestIndexWithoutManifestKeepsNameOrder(t *testing.T) {
	cfg, dir := skillEnv(t)
	skillsDir := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skillsDir, "aaa.md"), "---\ndescription: First\n---\nBody.\n")
	write(t, filepath.Join(skillsDir, "bbb.md"), "---\ndescription: Second\n---\nBody.\n")
	// usage.json exists but no manifest asks for it: the index must not move.
	write(t, filepath.Join(skillsDir, "usage.json"), `{"bbb": {"count": 9}}`)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	idx := cat.Index()
	// The compiled-in skills share this index, so assert order, not length:
	// "aaa" must lead in name order and "bbb" (9 uses, no manifest asking for
	// usage sorting) must still be present exactly where name order puts it.
	if !strings.HasPrefix(idx, "- aaa:") {
		t.Fatalf("default index does not lead with aaa:\n%.200s", idx)
	}
	if !strings.Contains(idx, "- bbb: Second") {
		t.Fatal("default index lost bbb")
	}
}

func TestStripJSONC(t *testing.T) {
	in := []byte("{\n// a whole line\n  \"sort\": \"usage\", // trailing\n  \"keep\": 3 // with \"quoted // slashes\"\n}\n")
	var m manifest
	if err := json.Unmarshal(stripJSONC(in), &m); err != nil {
		t.Fatal(err)
	}
	if m.Sort != "usage" || m.Keep != 3 {
		t.Fatalf("got %+v", m)
	}
}

func TestLoadManifestGarbageFallsBack(t *testing.T) {
	cfg, dir := skillEnv(t)
	skillsDir := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skillsDir, "manifest.jsonc"), `{not json at all`)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := cat.policy()
	if p.sort != "" || p.keep != 0 {
		t.Fatalf("garbage manifest changed policy: %+v", p)
	}
}

func TestRecordOutcomeClampsAtZero(t *testing.T) {
	cfg, dir := skillEnv(t)
	skillsDir := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skillsDir, "alpha.md"), "---\ndescription: Flat file\n---\nBody.\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cat.RecordOutcome("alpha", false)
	cat.RecordOutcome("alpha", false)
	if got := readUsage(t, dir)["alpha"].Harmful; got != 2 {
		t.Fatalf("harmful = %d, want 2", got)
	}
	cat.RecordOutcome("alpha", true)
	cat.RecordOutcome("alpha", true) // would go negative; must clamp
	if got := readUsage(t, dir)["alpha"].Harmful; got != 0 {
		t.Fatalf("harmful = %d, want 0 after clamp", got)
	}
}
