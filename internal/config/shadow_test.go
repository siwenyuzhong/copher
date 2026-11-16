package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolatedPair makes a home whose global directory holds both kinds of file, and hands
// back the project directory to load plus the paths to write.
func isolatedPair(t *testing.T) (dir, handPath, progPath string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	global := filepath.Join(home, "config", "copher")
	if err := os.MkdirAll(global, 0o700); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	return dir, filepath.Join(global, "copher.jsonc"), filepath.Join(global, "copher.json")
}

func plant(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAValueWrittenIntoBothFilesNamesTheOneThatDoesNotWork
func TestAValueWrittenIntoBothFilesNamesTheOneThatDoesNotWork(t *testing.T) {
	dir, hand, prog := isolatedPair(t)
	plant(t, hand, `{
		// the address I meant
		"providers": {"alpha": {"baseURL": "https://hand.example"}},
	}`)
	plant(t, prog, `{"providers": {"alpha": {"baseURL": "https://program.example"}}}`)

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 1 {
		t.Fatalf("want exactly one warning, got %v", cfg.Warnings)
	}
	w := cfg.Warnings[0]
	if !strings.Contains(w, "providers/alpha/baseURL") || !strings.Contains(w, "copher.jsonc") ||
		!strings.Contains(w, "copher.json") {
		t.Fatalf("the warning does not name what it cost: %q", w)
	}
	// The merge itself is unchanged by the report: the later file wins, as it always did.
	if got := cfg.Providers["alpha"].BaseURL; got != "https://program.example" {
		t.Fatalf("baseURL = %q, want the value from the file that loads last", got)
	}
}

// An identical value in both files costs nothing today, and a list that merely puts the
// same entries in another order costs nothing either. Both stay quiet, because a warning
// that fires on harmless duplication is how the harmful one gets ignored.
func TestDuplicationThatCostsNothingSaysNothing(t *testing.T) {
	dir, hand, prog := isolatedPair(t)
	plant(t, hand, `{"providers": {"alpha": {"models": [{"id": "one"}, {"id": "two"}]}}}`)
	plant(t, prog, `{"providers": {"alpha": {"models": [{"id": "two"}, {"id": "one"}]}}}`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("a reordered list was reported: %v", cfg.Warnings)
	}

	plant(t, prog, `{"providers": {"alpha": {"models": [{"id": "two"}]}}}`)
	cfg, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "providers/alpha/models") {
		t.Fatalf("a dropped entry was not reported: %v", cfg.Warnings)
	}
}

// One file of the pair is the ordinary case, and layering a project file over a global
// one is the design: neither is a conflict, and neither may be reported as one.
func TestLayeringThatIsNotAConflictSaysNothing(t *testing.T) {
	dir, _, prog := isolatedPair(t)
	plant(t, prog, `{"providers": {"alpha": {"baseURL": "https://program.example"}}}`)
	plant(t, filepath.Join(dir, "copher.jsonc"), `{"providers": {"beta": {"baseURL": "https://project.example"}}}`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 0 {
		t.Fatalf("the layering was reported as a conflict: %v", cfg.Warnings)
	}
	if cfg.Providers["alpha"].BaseURL != "https://program.example" || cfg.Providers["beta"].BaseURL != "https://project.example" {
		t.Fatalf("both files should have contributed their own provider: %v", cfg.Providers)
	}
}

// TestTheDeleteGuardNamesTheFileThatWouldBringTheModelBack
func TestTheDeleteGuardNamesTheFileThatWouldBringTheModelBack(t *testing.T) {
	dir, hand, prog := isolatedPair(t)
	plant(t, hand, `{"providers": {"alpha": {"models": [{"id": "kept"}]}}}`)
	plant(t, prog, `{"providers": {"alpha": {"baseURL": "https://program.example", "models": [{"id": "kept"}, {"id": "mine"}]}}}`)

	if path, found := ShadowedByJSONC(dir, "alpha", "mine"); found {
		t.Fatalf("a model only the JSON file defines was reported as shadowed by %s", path)
	}
	path, found := ShadowedByJSONC(dir, "alpha", "kept")
	if !found {
		t.Fatal("the hand-authored file that still defines the model was not found")
	}
	if path != hand {
		t.Fatalf("found it in %s, want %s", path, hand)
	}
	if _, found := ShadowedByJSONC(dir, "beta", "kept"); found {
		t.Fatal("a provider nobody declares was reported as shadowed")
	}
}
