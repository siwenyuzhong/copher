package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/tool"
)

// builtinNames is what ships in the binary. It is written out rather than read from the
// bundle, so adding a skill to every prompt stays a decision somebody made on purpose.
var builtinNames = []string{
	"audit-skill",
	"author-skill",
	"design-direction",
	"docx",
	"fetch-repo",
	"find-skills",
	"humanize-zh",
	"pdf",
	"pptx",
	"retro",
	"self-improve",
	"skill-doctor",
	"topology",
	"ui-polish",
	"watch-task",
	"xlsx",
}

func TestBuiltinSkillsAreDiscovered(t *testing.T) {
	cfg, _ := skillEnv(t)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range cat.List() {
		if !s.Builtin {
			continue
		}
		got = append(got, s.Name)
		if p := filepath.ToSlash(s.Path); !strings.HasPrefix(p, "builtin:skills/"+s.Name+"/") {
			t.Fatalf("%s: path = %q, want it inside the skill's own folder", s.Name, p)
		}
		if d := filepath.ToSlash(s.Dir); !strings.HasPrefix(d, "builtin:skills/") {
			t.Fatalf("%s: dir = %q", s.Name, d)
		}
	}
	if strings.Join(got, ",") != strings.Join(builtinNames, ",") {
		t.Fatalf("builtins = %v, want %v", got, builtinNames)
	}
}

// The bundle is the lowest layer on purpose: shipping a procedure has to leave room for a
// project that disagrees with the version that was compiled in.
func TestUserDirectoryShadowsBuiltin(t *testing.T) {
	cfg, dir := skillEnv(t)
	write(t, filepath.Join(dir, ".copher", "skills", "author-skill", "SKILL.md"),
		"---\ndescription: This project's own way\n---\nOurs.\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := cat.Get("author-skill")
	if !ok {
		t.Fatalf("names = %v", names(cat.List()))
	}
	if s.Builtin {
		t.Fatalf("the file in the workspace must win over the compiled-in one: %q", s.Path)
	}
	if s.Description != "This project's own way" {
		t.Fatalf("description = %q", s.Description)
	}
	half := names(disk(cat))
	if len(half) != 1 || half[0] != "author-skill" {
		t.Fatalf("the shadowed builtin must vanish rather than double up, got %v", half)
	}
}

func TestEveryBundledSkillIsValid(t *testing.T) {
	cfg, _ := skillEnv(t)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, name := range tool.Catalog(nil).Names() {
		known[name] = true
	}
	// A skill written for another agent sends the model looking for a door that is not in
	// this wall, so a bundle that names one is a bug in the bundle.
	foreign := []string{"browser_use", "computer_use", "playwright", "read_file", "write_file", "str_replace", "openai", "anthropic"}
	for _, s := range cat.List() {
		if !s.Builtin {
			continue
		}
		body := s.Content
		if s.Description == "" || strings.ContainsAny(s.Description, "\n") {
			t.Errorf("%s: description must be one usable line, got %q", s.Name, s.Description)
		}
		// The description is what every prompt pays for the skill existing, so a bundle
		// that writes paragraphs there is charging for prose nobody reads.
		if len(s.Description) > 160 {
			t.Errorf("%s: description is %d bytes, want it to fit one look: %s", s.Name, len(s.Description), s.Description)
		}
		if !strings.HasPrefix(strings.TrimSpace(body), "# ") {
			t.Errorf("%s: the header was not cut from the body: %q", s.Name, truncate(body))
		}
		if len(body) < 400 {
			t.Errorf("%s: %d bytes of body is not a procedure", s.Name, len(body))
		}
		tools, ok := s.Metadata["tools"]
		if !ok {
			t.Fatalf("%s: metadata must list the tools the body uses", s.Name)
		}
		for _, name := range strings.Split(tools, ",") {
			name = strings.TrimSpace(name)
			if name != "" && !known[name] {
				t.Errorf("%s: metadata names %q, which copher does not have", s.Name, name)
			}
		}
		lower := strings.ToLower(body)
		for _, word := range foreign {
			if strings.Contains(lower, word) {
				t.Errorf("%s: body mentions %q", s.Name, word)
			}
		}
	}
}

// The whole point of reading disk again on a miss: an agent installs a procedure and uses
// it in the same breath, and a desktop app has no restart to ask for.
func TestMissOnLoadFindsNewSkillWithoutExplicitRescan(t *testing.T) {
	cfg, dir := skillEnv(t)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cat.autoRescan = 0
	if _, ok := cat.Get("late"); ok {
		t.Fatal("nothing is written yet")
	}
	path := filepath.Join(dir, ".copher", "skills", "late.md")
	write(t, path, "---\ndescription: Arrived after the scan\n---\nLate.\n")
	s, ok := cat.Get("late")
	if !ok {
		t.Fatalf("a miss must re-read the sources, have %v", names(disk(cat)))
	}
	if s.Description != "Arrived after the scan" {
		t.Fatalf("description = %q", s.Description)
	}
	if body, ok := cat.Load("late"); !ok || !strings.Contains(body, "Late.") {
		t.Fatalf("load = %q, %v", body, ok)
	}
	if !strings.Contains(cat.Index(), "late: Arrived after the scan") {
		t.Fatalf("the next prompt must carry it, index = %s", cat.Index())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A deletion is not a miss, so it waits for the next read of the whole list rather
	// than clearing at the name lookup: every turn rebuilds its index, which is that read.
	if got := names(disk(cat)); len(got) != 0 {
		t.Fatalf("a skill deleted from disk must not survive the next listing, got %v", got)
	}
}

// The window is what keeps a mistyped name from costing a disk read on every step: after
// one look, the next miss inside the window is answered from the snapshot.
func TestAutoRescanIsRateLimited(t *testing.T) {
	cfg, dir := skillEnv(t)
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cat.autoRescan = time.Hour
	write(t, filepath.Join(dir, ".copher", "skills", "fresh.md"), "here\n")
	if _, ok := cat.Get("fresh"); ok {
		t.Fatal("a skill written inside the window must not be found by a scan")
	}
	cat.autoRescan = 0
	if _, ok := cat.Get("fresh"); !ok {
		t.Fatal("the same name is there as soon as the window is closed")
	}
}

// A skill body ends with the directory it was read from, because the way to improve a
// skill is to edit that file. A builtin has no readable path, so it says nothing rather
// than pointing somewhere the tools cannot reach.
func TestLoadBodyNamesTheDirectoryItCameFrom(t *testing.T) {
	cfg, dir := skillEnv(t)
	write(t, filepath.Join(dir, ".copher", "skills", "keep", "SKILL.md"), "---\ndescription: D\n---\nBody.\n")
	cat, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body, ok := cat.LoadBody("keep")
	if !ok {
		t.Fatalf("names = %v", names(disk(cat)))
	}
	if want := "Skill files: " + filepath.Join(dir, ".copher", "skills", "keep"); !strings.Contains(body, want) {
		t.Fatalf("body = %q, want it to end at %q", body, want)
	}
	if plain, _ := cat.Load("keep"); strings.Contains(plain, "Skill files") {
		t.Fatal("Load stays the body on its own")
	}
	b, ok := cat.LoadBody("find-skills")
	if !ok {
		t.Fatalf("builtins load like any other skill, have %v", names(cat.List()))
	}
	if strings.Contains(b, "Skill files") {
		t.Fatalf("a builtin has no directory to hand over: %q", truncate(b))
	}
}

func truncate(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}
