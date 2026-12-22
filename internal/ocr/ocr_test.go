package ocr

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fixture is a picture whose only content is one line of text, so a reader that
// returns those words proves the pixels were read, not the file name.
func fixture(t *testing.T) string {
	t.Helper()
	return filepath.Join("testdata", "text.png")
}

func available(t *testing.T) {
	t.Helper()
	if _, _, err := Recognize(context.Background(), fixture(t)); err != nil {
		t.Skipf("no local OCR engine on this machine: %v", err)
	}
}

func TestRecognizeReadsTheWordsOutOfThePixels(t *testing.T) {
	available(t)
	text, engine, err := Recognize(context.Background(), fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "HELLO OCR 123") {
		t.Fatalf("the line in the picture should come back: %q", text)
	}
	if engine == "" {
		t.Fatal("the answer must name which engine read it")
	}
	if runtime.GOOS == "darwin" && engine != "macOS Vision" && engine != "tesseract" {
		t.Fatalf("unexpected engine %q", engine)
	}
}

func TestRecognizeSaysWhenNoEngineExists(t *testing.T) {
	// On a machine with an engine this test cannot exercise the refusal, so it
	// only asserts the error is honest where there is nothing to read with.
	if _, _, err := Recognize(context.Background(), fixture(t)); err != nil {
		if !strings.Contains(err.Error(), "no local OCR engine") {
			t.Fatalf("the refusal should name what is missing: %v", err)
		}
	}
}
