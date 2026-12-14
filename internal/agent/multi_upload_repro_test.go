package agent_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/core"
)

// Several uploads in one prompt must all land in the workspace, even when the
// first one is big enough to spend the prompt's whole text-inlining budget. The
// budget limits what the model reads inline; it must not decide which files get
// copied to disk for the tools. This is the "only the first file landed" bug.
func TestEveryUploadLandsOnDiskRegardlessOfTextBudget(t *testing.T) {
	h := newHarness(t)
	files := []struct{ name, body string }{
		{"one.txt", strings.Repeat("A", 250<<10)}, // bigger than the 200KB text budget
		{"two.txt", "second upload body"},
		{"three.txt", "third upload body"},
		{"four.txt", "fourth upload body"},
	}
	atts := make([]core.Attachment, 0, len(files))
	for _, f := range files {
		atts = append(atts, core.Attachment{
			Type: "file", Name: f.name, Mime: "text/plain",
			Data: base64.StdEncoding.EncodeToString([]byte(f.body)),
		})
	}
	runIn(t, h, h.cfg.Workdir, core.Prompt{Text: "analyse these", Attachments: atts})

	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(h.cfg.Workdir, ".copher", "uploads", f.name))
		if err != nil {
			t.Errorf("file %q did not land on disk: %v", f.name, err)
		} else if string(got) != f.body {
			t.Errorf("file %q holds %q, want %q", f.name, got, f.body)
		}
	}
}
