package docsmetrics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDocsOnlyExistingFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"README.md", "docs/manual.md", "docs/agent-architecture.md"} {
		if err := os.WriteFile(filepath.Join(root, rel), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := Docs(root)
	want := map[string]bool{"README.md": true, "docs/manual.md": true, "docs/agent-architecture.md": true}
	if len(got) != len(want) {
		t.Fatalf("Docs = %v, want %v", got, want)
	}
	for _, d := range got {
		if !want[d] {
			t.Fatalf("unexpected doc %q", d)
		}
	}
}

func TestVerifyMarkers(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte(
		"hooks <!-- metrics:hook_events=15 -->\nlines <!-- metrics:go_lines=123 -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := Verify(root, map[string]int{"hook_events": 15, "go_lines": 999}, []string{"README.md"})
	if len(got) != 1 {
		t.Fatalf("expected one mismatch, got %v", got)
	}
	clean := Verify(root, map[string]int{"hook_events": 15, "go_lines": 123}, []string{"README.md"})
	if len(clean) != 0 {
		t.Fatalf("expected clean, got %v", clean)
	}
}

func TestComputeFromRepo(t *testing.T) {
	root := filepath.Join("..", "..")
	if got := Docs(root); len(got) < 3 {
		t.Fatalf("expected at least README + manual + agent architecture, got %v", got)
	}
	m, err := Compute(root)
	if err != nil {
		t.Fatal(err)
	}
	if m["hook_events"] < 15 {
		t.Fatalf("hook_events = %d, expected the expanded lifecycle", m["hook_events"])
	}
	if m["hook_config_buckets"] != m["hook_events"] {
		t.Fatalf("config buckets %d != events %d", m["hook_config_buckets"], m["hook_events"])
	}
	if m["go_lines"] < 10000 {
		t.Fatalf("go_lines implausible: %d", m["go_lines"])
	}
}
