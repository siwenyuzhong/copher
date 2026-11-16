package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAtomicWriteKeepsTheFileReadableAndPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "copher.json")
	if err := AtomicWrite(path, []byte(`{"a":1}`), 0o600, 0o700); err != nil {
		t.Fatalf("AtomicWrite: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":1}` {
		t.Errorf("contents = %q", got)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("perm = %v, want 0600 (CreateTemp would have left 0600 either way, the writer must not widen it)", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".copher-") {
			t.Errorf("the temp file %s survived the write", e.Name())
		}
	}
}

func TestAtomicWriteReplacesInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "copher.json")
	if err := AtomicWrite(path, []byte("first"), 0o600, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(path, []byte("second"), 0o600, 0o700); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "second" {
		t.Errorf("contents = %q, want the whole replacement", got)
	}
}

func TestWithLockSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "copher.json")
	var mu sync.Mutex
	var inside int
	var maxInside int
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each holder sleeps, which only shows as overlap if the lock is absent.
			if err := WithLock(path, func() error {
				mu.Lock()
				inside++
				if inside > maxInside {
					maxInside = inside
				}
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				inside--
				mu.Unlock()
				return nil
			}); err != nil {
				t.Errorf("WithLock: %v", err)
			}
		}()
	}
	wg.Wait()
	if maxInside != 1 {
		t.Errorf("%d writers were inside at once, want exactly 1", maxInside)
	}
	if _, err := os.Stat(path + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lock file outlived its holder")
	}
}

func TestWithLockRunsBothEditsIntoOneFile(t *testing.T) {
	// This is the failure the lock exists to prevent: two processes each read the
	// old file, merge their own key, and write — and the second write drops the
	// first's key when the tmp names collide or the reads interleave.
	path := filepath.Join(t.TempDir(), "copher.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	add := func(key string) error {
		return WithLock(path, func() error {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return AtomicWrite(path, []byte(strings.TrimSuffix(string(raw), "}")+`,"`+key+`":1}`), 0o600, 0o700)
		})
	}
	var wg sync.WaitGroup
	for _, k := range []string{"one", "two", "three", "four"} {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			if err := add(k); err != nil {
				t.Errorf("add %s: %v", k, err)
			}
		}(k)
	}
	wg.Wait()
	got, _ := os.ReadFile(path)
	for _, k := range []string{"one", "two", "three", "four"} {
		if !strings.Contains(string(got), `"`+k+`"`) {
			t.Errorf("the edit for %s was lost: %s", k, got)
		}
	}
}

func TestWithLockStealsAStaleLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "copher.json")
	dead := path + ".lock"
	if err := os.WriteFile(dead, []byte("99999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-lockStaleAfter - time.Minute)
	if err := os.Chtimes(dead, old, old); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- WithLock(path, func() error { return nil })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a lock left by a dead process should be taken over, got %v", err)
		}
	case <-time.After(lockWait + time.Second):
		t.Fatal("WithLock waited on a stale lock forever")
	}
}

func TestWithLockReportsABusyLockInsteadOfDeadlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "copher.json")
	hold := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		_ = WithLock(path, func() error {
			close(hold)
			time.Sleep(lockWait + 2*time.Second)
			return nil
		})
	}()
	<-hold
	start := time.Now()
	errCh <- WithLock(path, func() error { return nil })
	err := <-errCh
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("got %v, want ErrLocked", err)
	}
	if elapsed := time.Since(start); elapsed > lockWait+3*time.Second {
		t.Errorf("gave up after %v, want about %v", elapsed, lockWait)
	}
}
