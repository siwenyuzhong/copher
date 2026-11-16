package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sha256sum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestPutAndGet(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "blobs"))
	data := []byte("the full output of a very noisy command")

	h, p, err := s.Put(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 64 || filepath.Base(p) != h {
		t.Fatalf("hash=%q path=%q", h, p)
	}
	// Two levels of fan-out keep a directory from holding every blob.
	if filepath.Base(filepath.Dir(p)) != h[:2] {
		t.Fatalf("path is not sharded: %q", p)
	}
	got, err := s.Get(h)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatalf("round trip = %q", got)
	}

	before := statSize(t, p)
	h2, p2, err := s.Put(data)
	if err != nil {
		t.Fatal(err)
	}
	if h2 != h || p2 != p || statSize(t, p) != before {
		t.Fatal("putting the same bytes again must be a no-op")
	}

	other, _, err := s.Put([]byte("different"))
	if err != nil {
		t.Fatal(err)
	}
	if other == h {
		t.Fatal("different bytes must not collide")
	}
}

func TestPutFileMatchesPutAndKeepsTheSource(t *testing.T) {
	dir := t.TempDir()
	s := New(filepath.Join(dir, "blobs"))
	src := filepath.Join(dir, "command-output")
	data := []byte("the full output of a very noisy command")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}

	h, p, err := s.PutFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256sum(data); h != want {
		t.Fatalf("hash = %q, want %q", h, want)
	}
	if got, _ := os.ReadFile(src); string(got) != string(data) {
		t.Fatal("PutFile must not consume the caller's file")
	}
	if fi, err := os.Stat(p); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Fatalf("blob mode = %v, want 0600", fi.Mode().Perm())
	}

	h2, p2, err := s.PutFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if h2 != h || p2 != p || statSize(t, p) != int64(len(data)) {
		t.Fatal("adding the same file again must be a no-op")
	}

	var nilStore *Store
	if _, _, err := nilStore.PutFile(src); err == nil {
		t.Fatal("a nil store must refuse rather than panic")
	}
	if _, _, err := s.PutFile(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("a missing source must be an error")
	}
}

func statSize(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func TestDisabledStore(t *testing.T) {
	if New("") != nil {
		t.Fatal("an empty directory must disable the store")
	}
	var s *Store
	if _, _, err := s.Put([]byte("x")); err == nil {
		t.Fatal("a nil store must refuse to write rather than panic")
	}
	if _, err := s.Get("abc"); err == nil {
		t.Fatal("a nil store must refuse to read")
	}
	if s.Dir() != "" {
		t.Fatal("Dir on a nil store must be empty")
	}
}

func TestGetRejectsForeignHashes(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "blobs"))
	// The hash reaches Get from outside the package, so it can never become a path
	// that escapes the blob directory.
	for _, bad := range []string{"", "../../etc/passwd", strings.Repeat("z", 64), strings.Repeat("g", 64), "a/b" + strings.Repeat("0", 62)} {
		if _, err := s.Get(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// putAged writes a spill file and backdates it, which is how a test reaches a
// directory that looks like one from last week.
func putAged(t *testing.T, s *Store, body string, age time.Duration) (hash, path string) {
	t.Helper()
	h, p, err := s.Put([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
	return h, p
}

func TestPruneRemovesOnlyWhatIsOlderThanTheWindow(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "blobs"))
	now := time.Now()
	stale, stalePath := putAged(t, s, "output of a run nobody will read again", 48*time.Hour)
	fresh, _ := putAged(t, s, "output still on somebody's screen", time.Minute)
	staleSize := statSize(t, stalePath)

	files, bytes, err := s.Prune(6*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 {
		t.Fatalf("pruned %d files, want the one stale blob", files)
	}
	if bytes != staleSize {
		t.Fatalf("reported %d bytes freed, want %d", bytes, staleSize)
	}
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("stale blob survived: %v", err)
	}
	if _, err := s.Get(stale); err == nil {
		t.Fatal("a pruned blob must read back as missing, not as empty")
	}
	if _, err := s.Get(fresh); err != nil {
		t.Fatalf("the recent blob was removed: %v", err)
	}
}

// The window is measured from the last time the bytes were wanted, not from the day they
// were written. A transcript that keeps paging one long tool result back is not an
// abandoned file, and mtime is the only thing here that can tell the two apart.
func TestABlobThatIsReadAgainIsNotOld(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "blobs"))
	read, readPath := putAged(t, s, "still on the screen, two days after it spilled", 48*time.Hour)
	_, gonePath := putAged(t, s, "nobody asked for this one either", 48*time.Hour)

	if _, err := s.Get(read); err != nil {
		t.Fatal(err)
	}
	files, bytes, err := s.Prune(6*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if files != 1 || bytes == 0 {
		t.Fatalf("pruned %d files / %d bytes, want the one blob that was not read", files, bytes)
	}
	if _, err := os.Stat(readPath); err != nil {
		t.Fatalf("reading a blob did not save it: %v", err)
	}
	if _, err := os.Stat(gonePath); !os.IsNotExist(err) {
		t.Fatalf("the unread blob survived: %v", err)
	}
}

// A window of zero means the retention switch is off, and an off switch must not
// touch the directory.
func TestPruneWithNoWindowKeepsEverything(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "blobs"))
	h, _ := putAged(t, s, "years old", 365*24*time.Hour)
	files, bytes, err := s.Prune(0, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if files != 0 || bytes != 0 {
		t.Fatalf("a disabled window freed %d files / %d bytes", files, bytes)
	}
	if _, err := s.Get(h); err != nil {
		t.Fatalf("a disabled window deleted data: %v", err)
	}
}

// A store that has never been written to has no directory at all; that is not an
// error for a policy that runs on a timer. Empty shards go with their last file so
// the tree does not fill with two-character names.
func TestPruneToleratesAnUnwrittenStoreAndLeavesNoEmptyShards(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "blobs")
	fresh := New(dir)
	if _, _, err := fresh.Prune(time.Hour, time.Now()); err != nil {
		t.Fatalf("pruning a store with no directory: %v", err)
	}

	s := New(dir)
	// Two blobs from the same era so both shards become empty at once.
	putAged(t, s, "first old output", 48*time.Hour)
	putAged(t, s, "second old output", 48*time.Hour)
	if _, _, err := s.Prune(6*time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("empty shard %s left behind", e.Name())
		}
	}
	var s2 *Store
	if _, _, err := s2.Prune(time.Hour, time.Now()); err != nil {
		t.Fatal("a nil store must report nothing freed rather than panic")
	}
}
