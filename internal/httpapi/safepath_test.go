package httpapi

import (
	"os"
	"path/filepath"
	"testing"
)

// safePath is the check every file-shaped endpoint runs its argument through, so what it
// refuses is the security property and what it allows is the ordinary behaviour of people
// creating files. The cases below are both halves: a link out of the root is refused
// whether or not the leaf exists yet, and a create two levels into directories that do not
// exist still has to work, because that is what a new file in a new folder looks like.

func TestASymlinkOutOfTheRootIsRefused(t *testing.T) {
	base := t.TempDir()
	elsewhere := t.TempDir()
	plantFile(t, filepath.Join(elsewhere, "secret.txt"), "outside")

	link := filepath.Join(base, "link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Skipf("cannot make a symlink here: %v", err)
	}

	// The target exists, so this is the case the check answers directly.
	if got, err := safePath(base, filepath.Join("link", "secret.txt")); err == nil {
		t.Errorf("through the link: got %q, want refusal", got)
	}

	// The same link with a name that is not there yet: nothing at the leaf can be
	// resolved, which is exactly the hole the ancestor walk closes. Before it, this was
	// the write that went to /etc.
	if got, err := safePath(base, filepath.Join("link", "fresh.txt")); err == nil {
		t.Errorf("create through the link: got %q, want refusal", got)
	}

	// And the link itself, which resolves to a directory outside the root.
	if got, err := safePath(base, "link"); err == nil {
		t.Errorf("the link itself: got %q, want refusal", got)
	}
}

func TestADanglingLinkIsRefusedRatherThanWrittenTo(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "dangle")
	if err := os.Symlink(filepath.Join(t.TempDir(), "nowhere"), link); err != nil {
		t.Skipf("cannot make a symlink here: %v", err)
	}
	// EvalSymlinks reports not-exist for this one and Lstat says the name is there: the
	// write would land wherever the link points, and nothing has established that it is
	// inside the root.
	if got, err := safePath(base, "dangle"); err == nil {
		t.Errorf("got %q, want refusal of a link that leads nowhere", got)
	}
}

func TestACreateIntoDirectoriesThatDoNotExistYetStillWorks(t *testing.T) {
	base := t.TempDir()

	got, err := safePath(base, filepath.Join("a", "b", "c", "new.md"))
	if err != nil {
		t.Fatalf("a legal create refused: %v", err)
	}
	if got != filepath.Join(base, "a", "b", "c", "new.md") {
		t.Errorf("got %q, want the literal path under the root", got)
	}

	// A name whose parents exist and are ordinary is allowed too, resolved.
	plantFile(t, filepath.Join(base, "keep.md"), "inside")
	resolved, err := safePath(base, "keep.md")
	if err != nil {
		t.Fatalf("existing file inside the root refused: %v", err)
	}
	if real, rerr := filepath.EvalSymlinks(filepath.Join(base, "keep.md")); rerr == nil && resolved != real {
		t.Errorf("got %q, want the resolved form %q", resolved, real)
	}

	// A link that stays inside the root is not an escape, and refusing it would break
	// every project that keeps a directory of notes somewhere else in itself.
	inside := filepath.Join(base, "notes")
	plantFile(t, filepath.Join(inside, "one.md"), "inside")
	outLink := filepath.Join(base, "shortcut")
	if err := os.Symlink(inside, outLink); err != nil {
		t.Skipf("cannot make a symlink here: %v", err)
	}
	if _, err := safePath(base, filepath.Join("shortcut", "one.md")); err != nil {
		t.Errorf("a link within the root refused: %v", err)
	}
}

func TestTheOrdinaryEscapesAreStillRefused(t *testing.T) {
	base := t.TempDir()
	plantFile(t, filepath.Join(base, "keep.md"), "inside")

	for _, rel := range []string{
		"../outside.md",
		"keep.md/../../outside.md",
		"sub/../../../outside.md",
	} {
		if got, err := safePath(base, rel); err == nil {
			t.Errorf("%q: got %q, want refusal", rel, got)
		}
	}

	for _, abs := range []string{"/etc/hosts", filepath.Join(filepath.Dir(base), "outside.md")} {
		if got, err := safePath(base, abs); err == nil {
			t.Errorf("%q: got %q, want refusal", abs, got)
		}
	}

	// The root named a few ways is still the root, which the endpoints rely on.
	for _, rel := range []string{".", "", "sub/.."} {
		got, err := safePath(base, rel)
		if err != nil {
			t.Errorf("%q: refused the root: %v", rel, err)
			continue
		}
		if got != realPath(base) && got != filepath.Clean(filepath.Join(base, rel)) {
			t.Errorf("%q: got %q, want the root", rel, got)
		}
	}
}

// TestHomeExpansionHappensBeforeTheCheck locks where `~/…` is decided: safePath alone
// treats it as a directory literally called "~" inside the project, which is the answer
// that keeps a path written by a model from leaving the root at all.
func TestHomeExpansionHappensBeforeTheCheck(t *testing.T) {
	base := t.TempDir()
	got, err := safePath(base, "~/outside")
	if err != nil {
		t.Fatalf("safePath: %v", err)
	}
	if got != filepath.Join(base, "~", "outside") {
		t.Errorf("got %q, want the tilde directory inside the root", got)
	}
	if expandHome("~/outside") == filepath.Join(base, "~", "outside") {
		t.Error("expandHome left the tilde path alone")
	}
}

func plantFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
