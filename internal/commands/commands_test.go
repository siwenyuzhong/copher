package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

func catalog(t *testing.T, files map[string]string) *Catalog {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	work := t.TempDir()
	for name, body := range files {
		p := filepath.Join(work, ".copher", "commands", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Workdir: work, Root: work}
	c, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDiscoveryAndTemplate(t *testing.T) {
	c := catalog(t, map[string]string{
		"review.md": "---\nname: review\ndescription: review a file\nargument-hint: <path>\nagent: build\nmodel: gpt-4\n---\nLook at $1 carefully.\nFull list: $ARGUMENTS\n",
		"plain.md":  "Summarise the repository.",
	})
	cmd, ok := c.Get("review")
	if !ok {
		t.Fatalf("review not discovered: %+v", c.List())
	}
	if cmd.Description != "review a file" || cmd.Argument != "<path>" || cmd.Agent != "build" || cmd.Model != "gpt-4" {
		t.Fatalf("frontmatter parsed wrong: %+v", cmd)
	}
	got, _, ok := c.Expand("review", "src/a.go and src/b.go")
	if !ok {
		t.Fatal("expand failed")
	}
	want := "Look at src/a.go carefully.\nFull list: src/a.go and src/b.go"
	if strings.TrimSpace(got) != want {
		t.Fatalf("template:\n got %q\nwant %q", got, want)
	}
	// A body without a placeholder still receives the arguments.
	plain, _, _ := c.Expand("plain", "quickly")
	if plain != "Summarise the repository.\n\nquickly" {
		t.Fatalf("append: %q", plain)
	}
	if noArgs, _, _ := c.Expand("plain", ""); noArgs != "Summarise the repository." {
		t.Fatalf("bare body changed: %q", noArgs)
	}
	// A missing positional argument expands to nothing rather than "$2".
	if partial, _, _ := c.Expand("review", "one"); strings.TrimSpace(partial) != "Look at one carefully.\nFull list: one" {
		t.Fatalf("missing slot: %q", partial)
	}
	list := c.List()
	if len(list) != 2 || list[0].Name != "plain" || list[1].Name != "review" {
		t.Fatalf("list order: %+v", list)
	}
}

func TestMissingAndShadowed(t *testing.T) {
	c := catalog(t, map[string]string{
		"help.md":  "override attempt",
		"notes.md": "---\ndescription: from the first line\n---\n# real title\nbody\n",
	})
	if _, ok := c.Get("absent"); ok {
		t.Fatal("unknown command resolved")
	}
	// The file name wins over the header-less body, and a frontmatter without a
	// name keeps the file name.
	cmd, ok := c.Get("notes")
	if !ok {
		t.Fatalf("notes missing: %+v", c.List())
	}
	if cmd.Description != "from the first line" {
		t.Fatalf("description: %q", cmd.Description)
	}
	if _, ok := c.Get("help"); !ok {
		t.Fatal("help should still be discovered; the TUI decides it is shadowed")
	}
}

func TestRescanPicksUpChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	work := t.TempDir()
	cfg := &config.Config{Workdir: work, Root: work}
	c, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.List()) != 0 {
		t.Fatalf("unexpected commands %+v", c.List())
	}
	p := filepath.Join(work, ".copher", "commands", "added.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Rescan(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get("added"); !ok {
		t.Fatal("rescan missed the new file")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := c.Rescan(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get("added"); ok {
		t.Fatal("rescan kept a deleted file")
	}
}
