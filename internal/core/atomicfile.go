package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// This file holds the two guarantees every on-disk edit in the product needs and
// neither os.WriteFile nor os.Rename provides on its own: a reader must never see a
// half-written file, and two processes must never fold their edits into the same
// file at the same time. Both matter most for the user-level config, which the TUI,
// a long-lived server, and the desktop shell all write.

// AtomicWrite replaces the contents of path through a temporary file in the same
// directory, synced to disk before the rename. A crash therefore leaves either the
// old file or the new one, never a truncated hybrid, and the temporary name is
// random so that two writers cannot overwrite each other's in-flight bytes — which
// a fixed "path.tmp" name does.
//
// mode is the file's permission; dirMode applies to any directory created on the
// way. The two differ because the user-level config holds sealed keys and wants
// 0700, while a workspace write must not lock the project's own directories down.
//
// The parent directory is synced too, best-effort: without it the rename itself can
// be the thing that a power loss forgets. Directory fsync has no portable success
// path (Windows refuses to open a directory for writing), so its failure is not an
// error here; the file contents are durable either way.
func AtomicWrite(path string, data []byte, mode, dirMode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".copher-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // a no-op once the rename below has succeeded
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// The temp file is created 0600 by CreateTemp; a config that holds sealed keys
	// stays 0600, and a caller that wants wider access says so here rather than
	// leaving whatever mode the temp file happened to have.
	if err := os.Chmod(tmpName, mode.Perm()); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// lockStaleAfter is how long a lock file may sit unclaimed before its holder is
// assumed dead. The number is deliberately far above any write this package does
// (milliseconds) and far below what a person would tolerate waiting on a locked
// config, so a killed process leaves at most this much delay behind.
const lockStaleAfter = 2 * time.Minute

// lockPoll and lockWait bound the patient path: a real concurrent writer finishes
// in milliseconds, so waiting is right — but waiting forever on a lock nobody will
// release is worse than reporting it.
const (
	lockPoll = 50 * time.Millisecond
	lockWait = 5 * time.Second
)

// ErrLocked reports that another process still holds the lock after lockWait.
var ErrLocked = errors.New("another process is writing this file")

// WithLock runs fn while holding an exclusive sidecar lock beside path.
//
// The lock is a file created with O_EXCL rather than flock: O_EXCL works the same on
// every platform this product ships to, needs no syscall build-tag matrix, and —
// unlike flock — survives a process that is killed between opening the file and
// writing it. The lock file carries the holder's pid, which is what makes a stale
// lock diagnosable from the outside.
//
// The whole read-modify-write must happen inside fn: the lock's purpose is to keep
// two processes from each reading the old file and then each writing their own
// merged version, in which case the second writer silently drops the first's keys.
func WithLock(path string, fn func() error) error {
	lock := path + ".lock"
	deadline := time.Now().Add(lockWait)
	stolen := false
	for {
		err := writeLock(lock)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if info, statErr := os.Stat(lock); statErr == nil && time.Since(info.ModTime()) > lockStaleAfter {
			// The holder is gone — most likely killed mid-write. Take over once; if
			// the replacement loses the race again, wait rather than steal twice, so
			// two live processes cannot both conclude the other is dead.
			if stolen {
				return fmt.Errorf("%w: %s", ErrLocked, lock)
			}
			stolen = true
			_ = os.Remove(lock)
			continue
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: %s", ErrLocked, lock)
		}
		time.Sleep(lockPoll)
	}
	defer os.Remove(lock)
	return fn()
}

func writeLock(lock string) error {
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// The pid is written for whoever inspects a stuck lock by hand; the failure to
	// write it does not make the lock unsound, so it is not returned.
	_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
	_ = f.Close()
	return nil
}
