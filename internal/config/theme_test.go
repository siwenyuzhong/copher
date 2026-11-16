package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadWith(t *testing.T, raw string) (*Config, error) {
	t.Helper()
	// Load reads the user's config too, so the home directories have to point at
	// an empty temporary one or a developer's own theme and keys leak in.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(dir)
}

// A palette override reaches lipgloss as written, so only the shape is checked
// here: a hex colour or a 256-colour index, and an empty value that keeps the
// built-in.
func TestThemeColorsAreChecked(t *testing.T) {
	cfg, err := loadWith(t, `{"theme":{"accent":"#10B981","muted":"241"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Theme.Accent != "#10B981" || cfg.Theme.Muted != "241" {
		t.Fatalf("theme lost its values: %+v", cfg.Theme)
	}
	if cfg.Theme.Warn != "" {
		t.Fatal("an unset colour must stay empty so the built-in survives")
	}
	for _, bad := range []string{"#10B98", "green", "256", "-1"} {
		if _, err := loadWith(t, `{"theme":{"accent":"`+bad+`"}}`); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	// Load trims what it reads, so blanks mean "leave the built-in alone".
	cfg, err = loadWith(t, `{"theme":{"accent":"   "}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Theme.Accent != "" {
		t.Fatalf("blanks were not normalized: %q", cfg.Theme.Accent)
	}
}

// A shortcut can only be aliased to an action the TUI knows.
func TestKeyActionsAreChecked(t *testing.T) {
	cfg, err := loadWith(t, `{"keys":{"thinking":"ctrl+t","yolo":"ctrl+y"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Keys["thinking"] != "ctrl+t" || cfg.Keys["yolo"] != "ctrl+y" {
		t.Fatalf("keys lost their values: %+v", cfg.Keys)
	}
	if _, err := loadWith(t, `{"keys":{"zoom":"ctrl+z"}}`); err == nil {
		t.Fatal("unknown action accepted")
	} else if !strings.Contains(err.Error(), "thinking") {
		t.Fatalf("the error should list what is available: %v", err)
	}
	if _, err := loadWith(t, `{"keys":{"quit":" "}}`); err == nil {
		t.Fatal("empty key accepted")
	}
}
