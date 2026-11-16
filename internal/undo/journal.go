// Package undo journals the files a mutating batch touches, so an agent's edit
// can be rolled back without depending on git or on a clean working tree.
package undo

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"copher/internal/config"
	"copher/internal/store"
)

// ErrNothing is returned when the journal has nothing left in the requested
// direction. It is a normal state, not a failure the caller should log.
var ErrNothing = errors.New("nothing to undo")

// ErrExternal means a journaled file no longer holds the content the journal
// expects, so rolling back would discard work the agent did not make.
var ErrExternal = errors.New("changed outside the journal")

// Journal records groups and moves a session's head pointer over them.
type Journal struct {
	st  store.Store
	cfg config.Undo
}

// New builds a journal from configuration; with undo.enabled false every method
// becomes inert.
func New(st store.Store, cfg *config.Config) *Journal {
	return &Journal{st: st, cfg: cfg.Undo}
}

// Enabled reports whether the journal records and reverts at all.
func (j *Journal) Enabled() bool { return j != nil && j.st != nil && j.cfg.Enabled }

// Batch collects the before and after of one mutating batch. Every method is
// nil-safe, so a caller holding a disabled journal needs no branch.
type Batch struct {
	j         *Journal
	sessionID string
	workdir   string
	label     string

	order  []string
	seen   map[string]bool
	before map[string]state
	skip   map[string]int64
}

type state struct {
	exists bool
	data   []byte
	mode   os.FileMode
}

// Begin opens a batch for a session. label is shown when the group is reverted.
func (j *Journal) Begin(sessionID, workdir, label string) *Batch {
	if !j.Enabled() {
		return nil
	}
	return &Batch{
		j: j, sessionID: sessionID, workdir: workdir, label: label,
		seen:   map[string]bool{},
		before: map[string]state{},
		skip:   map[string]int64{},
	}
}

// Before snapshots every path the batch is about to write. It must run before the
// tool touches the disk, and it keeps the first reading of a path: undoing a group
// reverts the batch's net effect, not its last edit. The return value names the
// files that are too large to journal, so the tool output can warn about them.
func (b *Batch) Before(paths []string) string {
	if b == nil {
		return ""
	}
	var over []string
	for _, raw := range paths {
		p := b.resolve(raw)
		if p == "" || b.seen[p] {
			continue
		}
		b.seen[p] = true
		st, size := readState(p)
		b.before[p] = st
		b.order = append(b.order, p)
		if size > b.j.cfg.MaxBytes {
			b.skip[p] = size
			over = append(over, filepath.Base(p))
		}
	}
	if len(over) == 0 {
		return ""
	}
	return fmt.Sprintf("not undoable (over %s): %s", human(b.j.cfg.MaxBytes), strings.Join(over, ", "))
}

// Commit stores the group. Files that changed size class mid-batch keep their
// original before snapshot; the after snapshot is whatever is on disk now.
func (b *Batch) Commit(ctx context.Context) error {
	if b == nil || len(b.order) == 0 {
		return nil
	}
	g := store.UndoGroup{SessionID: b.sessionID, Label: b.label}
	for _, p := range b.order {
		if _, ok := b.skip[p]; ok {
			continue
		}
		bf := b.before[p]
		af, _ := readState(p)
		// Nothing happened to this file: recording it would only make /undo revert
		// something the batch never changed.
		if bf.exists == af.exists && shaOf(bf.data) == shaOf(af.data) {
			continue
		}
		var data []byte
		if bf.exists {
			data = bf.data
		}
		g.Files = append(g.Files, store.UndoFile{
			Path: p, Kind: kindOf(bf.exists, af.exists),
			Before: data, After: present(af), Mode: uint32(modeOf(bf, af)),
		})
	}
	if len(g.Files) == 0 {
		return nil
	}
	return b.j.st.RecordUndo(ctx, g, b.j.cfg.Depth)
}

// present separates "no file" (nil) from "empty file" (non-nil, zero length).
func present(s state) []byte {
	if !s.exists {
		return nil
	}
	if s.data == nil {
		return []byte{}
	}
	return s.data
}

func modeOf(before, after state) os.FileMode {
	if after.exists {
		return after.mode
	}
	return before.mode
}

func kindOf(before, after bool) string {
	switch {
	case !before && after:
		return store.UndoCreate
	case before && !after:
		return store.UndoDelete
	default:
		return store.UndoModify
	}
}

func readState(p string) (state, int64) {
	info, err := os.Stat(p)
	if err != nil {
		return state{}, 0
	}
	if info.IsDir() {
		return state{}, info.Size()
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return state{}, info.Size()
	}
	return state{exists: true, data: data, mode: info.Mode().Perm()}, int64(len(data))
}

func shaOf(data []byte) string {
	if data == nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Result describes what a revert applied.
type Result struct {
	Turn  int64    `json:"turn"`
	Label string   `json:"label"`
	Files []string `json:"files"`
}

// Direction distinguishes the two ways a group can be moved.
type Direction int

const (
	// Back rolls the newest applied group.
	Back Direction = iota
	// Forward re-applies the next undone group.
	Forward
)

// Undo steps one group back; Redo steps one forward. force skips the check that
// the files still hold what the journal expects.
func (j *Journal) Undo(ctx context.Context, sessionID string, force bool) (Result, error) {
	return j.move(ctx, sessionID, Back, force)
}

// Redo re-applies a group previously undone.
func (j *Journal) Redo(ctx context.Context, sessionID string, force bool) (Result, error) {
	return j.move(ctx, sessionID, Forward, force)
}

func (j *Journal) move(ctx context.Context, sessionID string, dir Direction, force bool) (Result, error) {
	if !j.Enabled() {
		return Result{}, errors.New("undo is disabled")
	}
	turns, err := j.st.UndoTurns(ctx, sessionID)
	if err != nil {
		return Result{}, err
	}
	if len(turns) == 0 {
		return Result{}, ErrNothing
	}
	head, err := j.st.UndoHead(ctx, sessionID)
	if err != nil {
		return Result{}, err
	}
	target, next, err := pick(turns, head, dir)
	if err != nil {
		return Result{}, err
	}
	g, err := j.st.UndoGroupAt(ctx, sessionID, target)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Result{}, ErrNothing
		}
		return Result{}, err
	}
	// Check the whole group before writing anything: a half-applied revert is worse
	// than no revert.
	if !force {
		var moved []string
		for _, f := range g.Files {
			want := shaOf(f.After)
			if dir == Forward {
				want = shaOf(f.Before)
			}
			cur, _ := readState(f.Path)
			if shaOf(present(cur)) != want {
				moved = append(moved, filepath.Base(f.Path))
			}
		}
		if len(moved) > 0 {
			return Result{}, fmt.Errorf("%w: %s changed outside the journal; pass force to overwrite them",
				ErrExternal, strings.Join(moved, ", "))
		}
	}
	var done []string
	for _, f := range g.Files {
		content := f.After
		if dir == Back {
			content = f.Before
		}
		// A nil side of the record is the "file did not exist" marker, so reverting
		// onto it deletes the file again.
		if err := restore(f.Path, content, os.FileMode(f.Mode), content == nil); err != nil {
			return Result{Turn: target, Label: g.Label, Files: done}, err
		}
		done = append(done, f.Path)
	}
	if err := j.st.SetUndoHead(ctx, sessionID, next); err != nil {
		return Result{Turn: target, Label: g.Label, Files: done}, err
	}
	return Result{Turn: target, Label: g.Label, Files: done}, nil
}

// pick returns the group to move to and the head to leave behind. Groups pruned by
// depth are simply absent, so the newest stored group on the right side of head is
// the one to act on.
func pick(turns []int64, head int64, dir Direction) (int64, int64, error) {
	if dir == Back {
		var target int64
		var found bool
		for _, t := range turns {
			if t <= head {
				target, found = t, true
			}
		}
		if !found {
			return 0, 0, ErrNothing
		}
		var prev int64
		for _, t := range turns {
			if t < target {
				prev = t
			}
		}
		return target, prev, nil
	}
	for _, t := range turns {
		if t > head {
			return t, t, nil
		}
	}
	return 0, 0, ErrNothing
}

func restore(path string, data []byte, mode os.FileMode, remove bool) error {
	if remove {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if mode == 0 {
		mode = 0o644
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".undo-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (b *Batch) resolve(p string) string {
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(b.workdir, p)
	}
	return filepath.Clean(p)
}

func human(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n/1024)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}
