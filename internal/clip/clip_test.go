package clip

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The helper writes the picture to a file and this reads it back. Half a PNG is not
// an image, so a file over the cap has to be refused whole rather than handed back
// truncated — and the refusal has to say what the cap was.
func TestReadRefusesWhatItCannotFit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.png")
	if err := os.WriteFile(path, []byte("a real image"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := read(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(raw) != "a real image" {
		t.Fatalf("read = %q", raw)
	}

	// A sparse file: the size is what is checked, and writing 25 MB to prove it would
	// only make the suite slow.
	if err := os.Truncate(path, MaxBytes+1); err != nil {
		t.Fatal(err)
	}
	raw, err = read(path)
	if err == nil {
		t.Fatalf("a %d byte clipboard image was accepted", MaxBytes+1)
	}
	if raw != nil {
		t.Fatalf("the refusal still returned %d bytes", len(raw))
	}
	if !strings.Contains(err.Error(), "cap") {
		t.Fatalf("error = %q, want it to name the cap", err)
	}
}

// An empty file means the clipboard held no picture. That is a different answer from
// "no clipboard program on this desktop", and the caller has to be able to say which
// one it hit.
func TestReadEmptyIsErrEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clip.png")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(path); !errors.Is(err, ErrEmpty) {
		t.Fatalf("read of an empty file = %v, want ErrEmpty", err)
	}
	if _, err := read(filepath.Join(t.TempDir(), "missing.png")); errors.Is(err, ErrEmpty) {
		t.Fatal("a missing file is not an empty clipboard")
	}
}

// The helper's own complaint is the useful half of its output. A helper that died
// without saying anything still has to produce a sentence, not an empty error.
func TestFirstLineReportsTheHelper(t *testing.T) {
	if got := firstLine("  xcrun: error\nhidden detail\n"); got != "xcrun: error" {
		t.Fatalf("firstLine = %q", got)
	}
	if got := firstLine(""); got == "" || !strings.Contains(got, "said nothing") {
		t.Fatalf("firstLine of silence = %q", got)
	}
	if got := firstLine("one line"); got != "one line" {
		t.Fatalf("firstLine = %q", got)
	}
}
