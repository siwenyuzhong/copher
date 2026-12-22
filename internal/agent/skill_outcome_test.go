package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"copher/internal/config"
	"copher/internal/skills"
)

// Outcome attribution closes the RSI loop: a turn that loaded a skill and then
// failed marks that skill harmful; a clean turn lets one mark heal. These tests
// drive the real Catalog against a real workdir, so the file the retro reads is
// the thing under test.

func outcomeTestCatalog(t *testing.T) (*Engine, *skills.Catalog, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	writeSkill(t, dir, "alpha", "description: Test skill.", "Body.\n")
	cat, err := skills.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{skills: cat}
	return e, cat, dir
}

func readOutcome(t *testing.T, dir, skill string) (count int, harmful int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".copher", "skills", "usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var u map[string]struct {
		Count   int `json:"count"`
		Harmful int `json:"harmful"`
	}
	if err := json.Unmarshal(data, &u); err != nil {
		t.Fatal(err)
	}
	return u[skill].Count, u[skill].Harmful
}

func TestFailedTurnMarksLoadedSkillHarmful(t *testing.T) {
	e, cat, dir := outcomeTestCatalog(t)
	if _, ok := cat.LoadBody("alpha"); !ok {
		t.Fatal("alpha did not load")
	}
	e.recordSkillLoad("s1", "alpha")

	// One failure writes one harmful mark; the usage count from the load stays.
	e.attributeSkillOutcome("s1", false)
	count, harmful := readOutcome(t, dir, "alpha")
	if count != 1 || harmful != 1 {
		t.Fatalf("count=%d harmful=%d, want 1/1", count, harmful)
	}

	// The drain clears the turn's list: attributing again would be a second
	// turn's business and must not double-mark this one.
	e.attributeSkillOutcome("s1", false)
	if _, harmful = readOutcome(t, dir, "alpha"); harmful != 1 {
		t.Fatalf("harmful=%d after drain, want still 1", harmful)
	}
}

func TestCleanTurnHealsOneMark(t *testing.T) {
	e, cat, dir := outcomeTestCatalog(t)
	if _, ok := cat.LoadBody("alpha"); !ok {
		t.Fatal("alpha did not load")
	}
	e.recordSkillLoad("s1", "alpha")
	e.attributeSkillOutcome("s1", false)
	e.recordSkillLoad("s1", "alpha")
	e.attributeSkillOutcome("s1", true) // clean turn heals one mark
	if _, harmful := readOutcome(t, dir, "alpha"); harmful != 0 {
		t.Fatalf("harmful=%d, want healed to 0", harmful)
	}
}

func TestRecordSkillLoadDeduplicatesWithinATurn(t *testing.T) {
	e, cat, dir := outcomeTestCatalog(t)
	if _, ok := cat.LoadBody("alpha"); !ok {
		t.Fatal("alpha did not load")
	}
	e.recordSkillLoad("s1", "alpha")
	e.recordSkillLoad("s1", "alpha") // the skill tool may fire twice in one turn
	e.attributeSkillOutcome("s1", false)
	if _, harmful := readOutcome(t, dir, "alpha"); harmful != 1 {
		t.Fatalf("harmful=%d, want 1 (deduplicated)", harmful)
	}
}

func TestAttributeWithoutCatalogIsNoop(t *testing.T) {
	e := &Engine{}
	e.recordSkillLoad("s1", "alpha") // must not panic with a nil map and nil catalog
	e.attributeSkillOutcome("s1", false)
}
