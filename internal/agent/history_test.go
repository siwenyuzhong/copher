package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/core"
)

func TestHistoryArchivePersistsFoldsAndIndexesThem(t *testing.T) {
	dir := t.TempDir()
	if ptr := historyArchivePointer(dir); ptr != "" {
		t.Fatalf("fresh workdir pointer = %q, want empty", ptr)
	}
	folded := []*core.Message{
		{Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "the original objective"}}},
		{Role: core.RoleAssistant, Parts: []*core.Part{{Type: core.PartText, Text: "an early answer"}}},
	}
	rel1, err := appendHistoryArchive(dir, "sess1", folded, "OBJECTIVE\nthe original objective", 2)
	if err != nil {
		t.Fatal(err)
	}
	rel2, err := appendHistoryArchive(dir, "sess1", folded, "second summary", 3)
	if err != nil {
		t.Fatal(err)
	}
	if rel1 == rel2 {
		t.Fatalf("two folds wrote the same archive path %q", rel1)
	}
	data, err := os.ReadFile(filepath.Join(dir, rel1))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Summary", "the original objective", "## Folded transcript", "an early answer", "sess1"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("archive missing %q:\n%s", want, data)
		}
	}
	if lines := historyIndexLines(dir); len(lines) != 2 {
		t.Fatalf("index lines = %d, want 2", len(lines))
	}
	ptr := historyArchivePointer(dir)
	for _, want := range []string{"<context_archive>", "2 folds", filepath.Base(rel1), filepath.Base(rel2)} {
		if !strings.Contains(ptr, want) {
			t.Fatalf("pointer missing %q:\n%s", want, ptr)
		}
	}
	if strings.Contains(ptr, "an early answer") {
		t.Fatal("the resident pointer carries archive bodies instead of an index")
	}
}

func TestHistoryPointerShowsOnlyRecentFolds(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 8; i++ {
		if _, err := appendHistoryArchive(dir, "s", nil, fmt.Sprintf("summary %d", i), 0); err != nil {
			t.Fatal(err)
		}
	}
	ptr := historyArchivePointer(dir)
	if !strings.Contains(ptr, "8 folds") || !strings.Contains(ptr, "-008.md") {
		t.Fatalf("pointer missing the newest fold:\n%s", ptr)
	}
	if strings.Contains(ptr, "-001.md") || strings.Contains(ptr, "-002.md") {
		t.Fatalf("pointer carries more than the six newest folds:\n%s", ptr)
	}
}
