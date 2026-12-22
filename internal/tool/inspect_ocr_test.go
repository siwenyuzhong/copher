package tool

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/ocr"
)

// With no vision model configured and no way to delegate, the machine's own OCR
// is the reader of last resort — and the answer says it was OCR, not a model.
func TestInspectFallsBackToLocalOCR(t *testing.T) {
	p, err := filepath.Abs(filepath.Join("..", "ocr", "testdata", "text.png"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ocr.Recognize(context.Background(), p); err != nil {
		t.Skipf("no local OCR engine on this machine: %v", err)
	}
	cfg := inspectConfig()
	delete(cfg.Providers, "vis")
	env := &Env{Workdir: t.TempDir(), Root: t.TempDir(), Config: cfg}
	res, err := inspectCall(t, env, map[string]any{"path": p})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "local OCR") {
		t.Fatalf("the answer must say a local engine read it: %q", res.Output)
	}
	if !strings.Contains(res.Output, "HELLO OCR 123") {
		t.Fatalf("the words in the picture should reach the answer: %q", res.Output)
	}
}
