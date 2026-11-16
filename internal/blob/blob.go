// Package blob keeps the full bytes of output that was truncated for the model.
package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Store writes content-addressed blobs into one directory.
type Store struct {
	dir string
}

// New returns a store rooted at dir. An empty dir disables it: every call
// reports not-in-use so callers keep the pre-blob behaviour.
func New(dir string) *Store {
	if dir == "" {
		return nil
	}
	return &Store{dir: dir}
}

// Dir is the directory blobs land in.
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// Put writes data and returns its SHA-256 and the path it landed on. Writing the
// same bytes again is a no-op, so a repeated truncated command does not grow the
// state directory.
func (s *Store) Put(data []byte) (hash, path string, err error) {
	if s == nil {
		return "", "", fmt.Errorf("blob store is not configured")
	}
	sum := sha256.Sum256(data)
	h := hex.EncodeToString(sum[:])
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", "", err
	}
	p := filepath.Join(s.dir, h[:2], h)
	if _, err := os.Stat(p); err == nil {
		return h, p, nil
	}
	tmp, err := os.CreateTemp(s.dir, ".blob-*")
	if err != nil {
		return "", "", err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", "", err
	}
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", "", err
	}
	if err := os.Rename(name, p); err != nil {
		return "", "", err
	}
	return h, p, nil
}

// PutFile adds a file that already exists on disk, which is how a long command's
// output reaches the store: the bytes are streamed, so spilling them costs no more
// memory than keeping them did. The caller keeps ownership of src.
func (s *Store) PutFile(src string) (hash, path string, err error) {
	if s == nil {
		return "", "", fmt.Errorf("blob store is not configured")
	}
	h, err := hashFile(src)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, h[:2]), 0o700); err != nil {
		return "", "", err
	}
	p := filepath.Join(s.dir, h[:2], h)
	out, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return h, p, nil
		}
		return "", "", err
	}
	in, err := os.Open(src)
	if err != nil {
		out.Close()
		os.Remove(p)
		return "", "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		in.Close()
		out.Close()
		os.Remove(p)
		return "", "", err
	}
	in.Close()
	if err := out.Close(); err != nil {
		os.Remove(p)
		return "", "", err
	}
	return h, p, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Get reads a blob back by its hash. The hash arrives from outside the package —
// an HTTP path segment, a record — so it is checked before it becomes a path.
func (s *Store) Get(hash string) ([]byte, error) {
	if s == nil {
		return nil, fmt.Errorf("blob store is not configured")
	}
	if len(hash) != sha256.Size*2 {
		return nil, fmt.Errorf("invalid blob hash %q", hash)
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return nil, fmt.Errorf("invalid blob hash %q", hash)
	}
	// The shard directory is derived from the hash, which this function has just checked
	// to be 64 hex characters, so the path cannot leave the store.
	path := filepath.Join(s.dir, hash[:2], hash)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Prune decides on mtime, and a file that is only ever read would look untouched from
	// the day it was written however often it came back. The touch is best effort: a store
	// on a read-only mount still answers the read, and the worst outcome is the one this
	// file already had.
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	return data, nil
}

// Prune deletes blobs that have been neither written nor read for olderThan and reports
// what freed up. A spill file is the full text behind a truncated tool result: the
// transcript keeps the preview, and the bytes are only ever wanted by someone
// reading back a result that is still on screen. Past the retention window the
// window is closed and the directory is the only thing that remembers.
//
// Content addressing means a re-put of the same bytes is a no-op, so pruning
// cannot corrupt a file another transcript still points at — it can only make
// the offer stale, which Get reports as a missing file rather than as wrong
// content.
func (s *Store) Prune(olderThan time.Duration, now time.Time) (files int, bytes int64, err error) {
	if s == nil || olderThan <= 0 {
		return 0, 0, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := now.Add(-olderThan)
	walkErr := filepath.WalkDir(s.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil // vanished between the listing and the stat
		}
		if info.ModTime().After(cutoff) {
			return nil
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		files++
		bytes += info.Size()
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.ErrNotExist) {
		return files, bytes, walkErr
	}
	// The shard directories are content-addressed names that can never be
	// reused for anything else, so an empty one is worth nothing but an
	// entry in the listing.
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return files, bytes, nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.dir, e.Name())
		if empty, err := os.ReadDir(dir); err == nil && len(empty) == 0 {
			os.Remove(dir)
		}
	}
	return files, bytes, nil
}
