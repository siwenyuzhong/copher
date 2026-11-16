package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"copher/internal/config"
)

// The catalogue reads the operator's own skill directories before the project's, so a
// test that left HOME alone would pass or fail depending on what the machine running
// it happens to hold.
func skillEnv(t *testing.T) (*config.Config, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := t.TempDir()
	cfg := &config.Config{Workdir: dir, Root: dir}
	return cfg, dir
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(out []Skill) []string {
	var n []string
	for _, s := range out {
		n = append(n, s.Name)
	}
	return n
}

// The binary ships skills of its own, so a test about what a directory contributes says
// which half of the catalog it means.
func disk(cat *Catalog) []Skill {
	var out []Skill
	for _, s := range cat.List() {
		if !s.Builtin {
			out = append(out, s)
		}
	}
	return out
}

func TestFindsSkillsInEveryShape(t *testing.T) {
	cfg, dir := skillEnv(t)
	skills := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skills, "alpha.md"), "---\ndescription: Flat file\n---\nBody.\n")
	write(t, filepath.Join(skills, "beta", "SKILL.md"), "---\ndescription: In a folder\n---\nBody.\n")
	write(t, filepath.Join(skills, "gamma", "skill.md"), "---\ndescription: Lowercase alt\n---\nBody.\n")
	// Neither of these is a skill, and neither may show up as one: the folder holds no
	// instruction file and the file is not markdown.
	write(t, filepath.Join(skills, "delta", "README.md"), "# Not a skill\n")
	write(t, filepath.Join(skills, "notes.txt"), "loose text\n")
	// A case-folded extension is still markdown.
	write(t, filepath.Join(skills, "epsilon.MD"), "---\ndescription: Uppercase extension\n---\nBody.\n")

	cat, err := Load(cfg)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := strings.Join(names(disk(cat)), ",")
	if got != "alpha,beta,epsilon,gamma" {
		t.Fatalf("discovered %q", got)
	}
	for _, want := range []string{"Flat file", "In a folder", "Lowercase alt", "Uppercase extension"} {
		if !strings.Contains(cat.Index(), want) {
			t.Fatalf("index is missing %q:\n%s", want, cat.Index())
		}
	}
}

func TestFrontmatterNamesDescribesAndCutsTheBody(t *testing.T) {
	cfg, dir := skillEnv(t)
	write(t, filepath.Join(dir, ".copher", "skills", "folder", "SKILL.md"),
		"---\nname: renamed\ndescription: Says what it does\nmetadata:\n  stage: beta\n---\n# Heading\n\nThe instructions.\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := cat.Get("renamed")
	if !ok {
		t.Fatalf("the frontmatter name must win over the folder name, have %v", names(cat.List()))
	}
	// The folder name is still the path-derived ID: it is what a person types
	// after @ and what stays stable if the display name is edited later.
	byID, ok := cat.Get("folder")
	if !ok || byID.Name != "renamed" {
		t.Fatalf("the folder name must remain an alias for the display name, got %+v", byID)
	}
	if s.ID != "folder" {
		t.Fatalf("ID = %q, want the folder name", s.ID)
	}
	if len(names(disk(cat))) != 1 {
		t.Fatalf("the alias must not double up the index, got %v", names(disk(cat)))
	}
	if s.Description != "Says what it does" {
		t.Fatalf("description = %q", s.Description)
	}
	if s.Metadata["stage"] != "beta" {
		t.Fatalf("metadata = %v", s.Metadata)
	}
	if strings.Contains(s.Content, "---") || strings.Contains(s.Content, "name: renamed") {
		t.Fatalf("content still carries the header: %q", s.Content)
	}
	if !strings.HasPrefix(s.Content, "# Heading") {
		t.Fatalf("content = %q", s.Content)
	}
	if s.Dir != filepath.Join(dir, ".copher", "skills", "folder") {
		t.Fatalf("dir = %q, want the folder the skill was read from", s.Dir)
	}
}

// A skill with no usable header is still a skill: naming it after the file and
// describing it with its first paragraph is what keeps the index from listing an
// entry the model cannot tell the difference between.
func TestNameAndDescriptionFallBackToTheFile(t *testing.T) {
	cfg, dir := skillEnv(t)
	skills := filepath.Join(dir, ".copher", "skills")
	write(t, filepath.Join(skills, "plain.md"), "# Paper review\n\nSummarise the attached paper.\n\nSecond paragraph.\n")
	// Unparseable frontmatter must not drop the skill: the body is the instruction and
	// it was read off a file the operator wrote on purpose.
	write(t, filepath.Join(skills, "broken.md"), "---\nname: [unclosed\n---\n# Still here\n")

	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	plain, ok := cat.Get("plain")
	if !ok {
		t.Fatalf("names = %v", names(cat.List()))
	}
	if plain.Description != "Paper review" {
		t.Fatalf("description = %q, want the first paragraph without its heading marker", plain.Description)
	}
	if !strings.Contains(plain.Content, "Second paragraph") {
		t.Fatalf("the whole body must be kept, got %q", plain.Content)
	}
	broken, ok := cat.Get("broken")
	if !ok {
		t.Fatalf("a file whose header will not parse must still load, names = %v", names(cat.List()))
	}
	if !strings.Contains(broken.Content, "# Still here") {
		t.Fatalf("broken content = %q", broken.Content)
	}
}

func TestLongDescriptionIsCutWhereItStopsBeingUseful(t *testing.T) {
	cfg, dir := skillEnv(t)
	write(t, filepath.Join(dir, ".copher", "skills", "long.md"), strings.Repeat("x", 400)+"\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := cat.Get("long")
	if !strings.HasSuffix(s.Description, "…") || len(s.Description) != 303 {
		t.Fatalf("description = %q, want 300 bytes of text and an ellipsis", s.Description)
	}
	// The same cut on Chinese text must not land in the middle of a character: the
	// description goes into every prompt, and a broken rune there is a permanent cost.
	write(t, filepath.Join(dir, ".copher", "skills", "cjk.md"), strings.Repeat("語", 200)+"\n")
	if err := cat.Rescan(); err != nil {
		t.Fatal(err)
	}
	cjk, _ := cat.Get("cjk")
	if !utf8.ValidString(cjk.Description) {
		t.Fatalf("description is not valid UTF-8: %q", cjk.Description)
	}
	if utf8.RuneCountInString(cjk.Description) != 101 {
		t.Fatalf("description holds %d characters, want 100 and the ellipsis", utf8.RuneCountInString(cjk.Description))
	}
}

// The order the directories are read in is the precedence: a project skill overrides
// the operator's skill of the same name, and an explicitly configured directory
// overrides both.
func TestLaterDirectoryShadowsEarlierOne(t *testing.T) {
	cfg, dir := skillEnv(t)
	home := os.Getenv("HOME")
	write(t, filepath.Join(home, ".copher", "skills", "shared.md"), "user level\n")
	write(t, filepath.Join(dir, ".copher", "skills", "shared.md"), "project level\n")
	override := t.TempDir()
	cfg.Skills = []string{override}
	write(t, filepath.Join(override, "shared.md"), "configured level\n")

	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(disk(cat)) != 1 {
		t.Fatalf("one skill must survive the shadowing, got %v", names(disk(cat)))
	}
	s, _ := cat.Get("shared")
	if strings.TrimSpace(s.Content) != "configured level" {
		t.Fatalf("content = %q", s.Content)
	}
}

// A relative path in the configuration is resolved against the workspace, so the same
// config file works from every checkout — and a directory listed twice is scanned
// once.
func TestConfiguredPathsAreRelativeToTheWorkspace(t *testing.T) {
	cfg, dir := skillEnv(t)
	write(t, filepath.Join(dir, "extra", "rel.md"), "from a relative path\n")
	cfg.Skills = []string{"extra", filepath.Join(dir, "extra")}
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(disk(cat)); len(got) != 1 || got[0] != "rel" {
		t.Fatalf("names = %v", got)
	}
}

func TestRescanPicksUpWhatWASWrittenAndWhatWasDeleted(t *testing.T) {
	cfg, dir := skillEnv(t)
	path := filepath.Join(dir, ".copher", "skills", "gone.md")
	write(t, path, "here for a moment\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(disk(cat)) != 1 {
		t.Fatalf("names = %v", names(disk(cat)))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, ".copher", "skills", "new.md"), "arrived\n")
	if err := cat.Rescan(); err != nil {
		t.Fatalf("Rescan: %v", err)
	}
	if got := names(disk(cat)); len(got) != 1 || got[0] != "new" {
		t.Fatalf("after Rescan names = %v, want the deleted skill gone and the new one present", got)
	}
	if strings.Contains(cat.Index(), "gone") {
		t.Fatalf("index still lists a skill that is not on disk:\n%s", cat.Index())
	}
}

// A SKILL.md over a megabyte is either a mistake or a way to make every prompt carry
// a document. Skipping it says which.
func TestOversizedSkillIsSkipped(t *testing.T) {
	cfg, dir := skillEnv(t)
	write(t, filepath.Join(dir, ".copher", "skills", "huge.md"), strings.Repeat("y", (1<<20)+1))
	write(t, filepath.Join(dir, ".copher", "skills", "small.md"), "fine\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(disk(cat)); len(got) != 1 || got[0] != "small" {
		t.Fatalf("names = %v", got)
	}
}

// Nothing on disk is not an error: the layers that do not exist are skipped, the skills
// compiled into the binary still describe themselves, and a name outside both answers
// false rather than retrying a scan or blocking on a directory that never appears.
func TestEmptyCatalogSaysNothing(t *testing.T) {
	cfg, _ := skillEnv(t)
	start := time.Now()
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(disk(cat)); len(got) != 0 {
		t.Fatalf("no directory was written, so the disk half must be empty, got %v", got)
	}
	if _, ok := cat.Get("nothing"); ok {
		t.Fatal("Get on a missing skill must be false")
	}
	if body, ok := cat.Load("nothing"); ok || body != "" {
		t.Fatal("Load on a missing skill must be empty and false")
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("scanning nonexistent directories must not retry or block")
	}
}
