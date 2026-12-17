package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// fileLock is a coarse cross-process mutex backed by an O_EXCL lock file. SQLite
// serialises its own writers, but the decision log is a plain file rewritten with
// read-modify-write, so two sessions compacting at once could lose each other's
// decisions. The lock lives beside the file it guards and is held only for the
// brief rewrite.
type fileLock struct {
	path string
}

// acquireFileLock creates the lock exclusively, waiting up to timeout. A lock file
// older than stale is treated as abandoned (a process that died mid-write) and
// removed so the next writer can proceed. Returns a release function that must be
// called on every path after success.
func acquireFileLock(path string, timeout, stale time.Duration) (func(), error) {
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		// Stale lock from a crashed writer: reclaim it.
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > stale {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("file lock %s: timed out waiting", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func decisionLogLockPath(workdir string) string {
	return filepath.Join(workdir, ".copher", "decisions.md.lock")
}
