package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLastModelRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if got := readLastModel(dir); got != "" {
		t.Fatalf("empty directory read %q, want \"\"", got)
	}
	saveLastModel(dir, "anthropic/claude")
	if got := readLastModel(dir); got != "anthropic/claude" {
		t.Fatalf("read %q, want %q", got, "anthropic/claude")
	}
	saveLastModel(dir, "openai/gpt-4o-mini")
	if got := readLastModel(dir); got != "openai/gpt-4o-mini" {
		t.Fatalf("overwrite read %q, want the newest pick", got)
	}
	if info, err := os.Stat(lastModelPath(dir)); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
}

func TestLastModelIgnoresUnusableState(t *testing.T) {
	dir := t.TempDir()
	// A half-written or hand-edited file must not stop the TUI from starting.
	if err := os.WriteFile(lastModelPath(dir), []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readLastModel(dir); got != "" {
		t.Fatalf("blank state read %q, want \"\"", got)
	}
	saveLastModel("", "openai/gpt-4o-mini")
	saveLastModel(dir, "")
	if got := readLastModel(dir); got != "" {
		t.Fatalf("empty save wrote %q, want nothing", got)
	}
}
