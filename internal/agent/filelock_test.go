package agent

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAcquireFileLockMutualExclusion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.lock")
	a, err := acquireFileLock(path, time.Second, time.Minute)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	// A second acquire must fail while the first holds it (short timeout).
	if _, err := acquireFileLock(path, 50*time.Millisecond, time.Minute); err == nil {
		t.Fatal("second acquire should have timed out while locked")
	}
	a()

	// After release, acquisition succeeds again.
	b, err := acquireFileLock(path, time.Second, time.Minute)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	b()
}

func TestAppendDecisionLogConcurrent(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = appendDecisionLog(dir, "- decision number "+string(rune('a'+n))+"\n")
		}(i)
	}
	wg.Wait()
	data, err := os.ReadFile(decisionLogPath(dir))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if c := strings.Count(string(data), "\n- "); c != 8 {
		t.Fatalf("concurrent writers left %d decisions, want 8:\n%s", c, data)
	}
}
