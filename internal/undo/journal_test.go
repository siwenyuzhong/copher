package undo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"copher/internal/config"
	"copher/internal/store"
)

func journal(t *testing.T) (*Journal, string) {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Default()
	cfg.Undo = config.Undo{Enabled: true, MaxBytes: 1 << 20, Depth: 5}
	dir := t.TempDir()
	return New(st, cfg), dir
}

func seed(t *testing.T, dir, name, text string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "<absent>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A group records the batch's net effect, so one undo restores the first reading
// of every file it touched and one redo replays the last.
func TestUndoRedoRoundTrip(t *testing.T) {
	j, dir := journal(t)
	ctx := context.Background()
	a := seed(t, dir, "a.txt", "one")

	b := j.Begin("s", dir, "write two files")
	if note := b.Before([]string{"a.txt", "b.txt"}); note != "" {
		t.Fatalf("unexpected skip note: %q", note)
	}
	if err := os.WriteFile(a, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	seed(t, dir, "b.txt", "created")
	if err := b.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	res, err := j.Undo(ctx, "s", false)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "one" || read(t, filepath.Join(dir, "b.txt")) != "<absent>" {
		t.Fatalf("undo did not roll back: a=%q", read(t, a))
	}
	if len(res.Files) != 2 || res.Label != "write two files" {
		t.Fatalf("unexpected result %+v", res)
	}
	if _, err := j.Undo(ctx, "s", false); !errors.Is(err, ErrNothing) {
		t.Fatalf("second undo should find nothing, got %v", err)
	}

	if _, err := j.Redo(ctx, "s", false); err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "two" || read(t, filepath.Join(dir, "b.txt")) != "created" {
		t.Fatalf("redo did not replay: a=%q b=%q", read(t, a), read(t, filepath.Join(dir, "b.txt")))
	}
	if _, err := j.Redo(ctx, "s", false); !errors.Is(err, ErrNothing) {
		t.Fatalf("redo past the newest group should find nothing, got %v", err)
	}
}

// A file the batch deletes comes back; a file it never changed is not journaled.
func TestDeleteAndNoop(t *testing.T) {
	j, dir := journal(t)
	ctx := context.Background()
	gone := seed(t, dir, "gone.txt", "content")
	keep := seed(t, dir, "keep.txt", "same")

	b := j.Begin("s", dir, "delete one file")
	b.Before([]string{"gone.txt", "keep.txt"})
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := b.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := j.Undo(ctx, "s", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 {
		t.Fatalf("an unchanged file was journaled: %+v", res.Files)
	}
	if read(t, gone) != "content" {
		t.Fatalf("deleted file was not restored: %q", read(t, gone))
	}
	if read(t, keep) != "same" {
		t.Fatalf("the untouched file moved: %q", read(t, keep))
	}
}

// Two writes to the same file in one group must collapse: before from the first,
// after from the last.
func TestSamePathTwice(t *testing.T) {
	j, dir := journal(t)
	ctx := context.Background()
	p := seed(t, dir, "x.txt", "v1")

	b := j.Begin("s", dir, "edit twice")
	b.Before([]string{"x.txt"})
	os.WriteFile(p, []byte("v2"), 0o644)
	b.Before([]string{"x.txt"})
	os.WriteFile(p, []byte("v3"), 0o644)
	if err := b.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Undo(ctx, "s", false); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != "v1" {
		t.Fatalf("undo skipped the earliest snapshot: %q", read(t, p))
	}
	if _, err := j.Redo(ctx, "s", false); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != "v3" {
		t.Fatalf("redo skipped the latest snapshot: %q", read(t, p))
	}
}

// A file edited by hand since the group landed is not silently overwritten; force
// is the escape hatch.
func TestExternalModificationRefuses(t *testing.T) {
	j, dir := journal(t)
	ctx := context.Background()
	p := seed(t, dir, "x.txt", "v1")

	b := j.Begin("s", dir, "edit")
	b.Before([]string{"x.txt"})
	os.WriteFile(p, []byte("v2"), 0o644)
	if err := b.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte("hand edited"), 0o644)

	if _, err := j.Undo(ctx, "s", false); !errors.Is(err, ErrExternal) {
		t.Fatalf("want ErrExternal, got %v", err)
	}
	if read(t, p) != "hand edited" {
		t.Fatalf("refused undo still wrote: %q", read(t, p))
	}
	if _, err := j.Undo(ctx, "s", true); err != nil {
		t.Fatalf("forced undo failed: %v", err)
	}
	if read(t, p) != "v1" {
		t.Fatalf("forced undo did not apply: %q", read(t, p))
	}
}

// Oversized files are written but not journaled, and the batch says so.
func TestOversizedFileIsSkipped(t *testing.T) {
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Undo = config.Undo{Enabled: true, MaxBytes: 8, Depth: 5}
	dir := t.TempDir()
	j := New(st, cfg)
	p := seed(t, dir, "big.txt", "way more than eight bytes")

	b := j.Begin("s", dir, "write big")
	note := b.Before([]string{"big.txt"})
	if note == "" {
		t.Fatal("the batch stayed quiet about the unundoable file")
	}
	os.WriteFile(p, []byte("even bigger"), 0o644)
	if err := b.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Undo(context.Background(), "s", false); !errors.Is(err, ErrNothing) {
		t.Fatalf("oversized file was journaled: %v", err)
	}
}

// Depth prunes the oldest groups so the journal cannot grow without bound.
func TestDepthPrunes(t *testing.T) {
	j, dir := journal(t)
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		p := filepath.Join(dir, "f.txt")
		b := j.Begin("s", dir, "group")
		b.Before([]string{"f.txt"})
		os.WriteFile(p, []byte{byte('a' + i)}, 0o644)
		if err := b.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	turns, err := j.st.UndoTurns(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 5 {
		t.Fatalf("depth did not prune: %v", turns)
	}
	// Walking back further than the retained groups must stop, not error.
	for i := 0; i < 6; i++ {
		if _, err := j.Undo(ctx, "s", false); err != nil {
			if errors.Is(err, ErrNothing) {
				return
			}
			t.Fatalf("undo %d: %v", i, err)
		}
	}
	t.Fatal("undo walked past the pruning limit")
}

// A disabled journal must not record, and its batch must stay nil-safe.
func TestDisabled(t *testing.T) {
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Undo.Enabled = false
	j := New(st, cfg)
	b := j.Begin("s", "/tmp", "label")
	if b != nil {
		t.Fatal("a disabled journal opened a batch")
	}
	if note := b.Before([]string{"x"}); note != "" {
		t.Fatal("nil batch spoke")
	}
	if err := b.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Undo(context.Background(), "s", false); err == nil {
		t.Fatal("a disabled journal moved")
	}
}
