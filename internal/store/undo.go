package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Undo file kinds. The two existence flags are what gets stored; the kind is
// derived, so "the file did not exist yet" stays distinguishable from "the file
// existed and was empty".
const (
	UndoModify = "modify"
	UndoCreate = "create"
	UndoDelete = "delete"
)

// UndoFile is one file's recorded before and after inside a group. A nil Before
// means the file did not exist when the group started; a nil After means it does
// not exist now.
type UndoFile struct {
	Path   string
	Kind   string
	Before []byte
	After  []byte
	Mode   uint32
}

// UndoGroup is every file one mutating batch touched. Undoing a group rewrites
// every Before; redoing it rewrites every After.
type UndoGroup struct {
	SessionID string
	Turn      int64
	Label     string
	CreatedAt time.Time
	Files     []UndoFile
}

func undoKind(before, after bool) string {
	switch {
	case !before && after:
		return UndoCreate
	case before && !after:
		return UndoDelete
	default:
		return UndoModify
	}
}

// RecordUndo upserts one group and moves the head to it, because a fresh write
// is by definition the newest applied state. Files recorded twice in the same
// group keep the earliest Before and the latest After, so one undo step reverts
// the group's net effect rather than its last edit. depth keeps the newest groups
// and drops the rest; depth <= 0 disables pruning.
func (s *SQLite) RecordUndo(ctx context.Context, g UndoGroup, depth int) error {
	if g.SessionID == "" || len(g.Files) == 0 {
		return nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO undo_meta(session_id, next_turn, head) VALUES(?,?,0)
		 ON CONFLICT(session_id) DO NOTHING`, g.SessionID, int64(1)); err != nil {
		return err
	}
	var turn int64
	if err := tx.QueryRowContext(ctx,
		`SELECT next_turn FROM undo_meta WHERE session_id=?`, g.SessionID).Scan(&turn); err != nil {
		return err
	}
	if g.Turn != 0 {
		turn = g.Turn
	}
	now := g.CreatedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for _, f := range g.Files {
		exb, exa := f.Before != nil, f.After != nil
		mode := f.Mode
		if mode == 0 {
			mode = 0o644
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO undo_files(session_id, turn, path, existed_before, existed_after,
			                       before_blob, after_blob, mode, label, created_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?)
			 ON CONFLICT(session_id, turn, path) DO UPDATE SET
			   existed_before=excluded.existed_before,
			   existed_after=excluded.existed_after,
			   before_blob=CASE WHEN undo_files.existed_before=1
			                    THEN undo_files.before_blob ELSE excluded.before_blob END,
			   after_blob=excluded.after_blob,
			   mode=excluded.mode,
			   label=excluded.label,
			   created_at=excluded.created_at`,
			g.SessionID, turn, f.Path, bit(exb), bit(exa),
			nullBytes(f.Before), nullBytes(f.After), mode, g.Label, now.UnixNano())
		if err != nil {
			return err
		}
	}
	// Groups the store has never seen take the number they were given; a recorded
	// group always becomes the newest applied one.
	if _, err := tx.ExecContext(ctx,
		`UPDATE undo_meta SET next_turn=MAX(next_turn, ?+1), head=? WHERE session_id=?`,
		turn, turn, g.SessionID); err != nil {
		return err
	}
	if depth > 0 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM undo_files WHERE session_id=? AND turn <=
			   (SELECT MAX(turn) FROM undo_files WHERE session_id=?) - ?`,
			g.SessionID, g.SessionID, depth); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// nullBytes keeps "empty file" and "no file" apart on the way in: a non-nil slice,
// even empty, is a blob.
func nullBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}

// UndoHead returns the newest group still applied; 0 means everything recorded has
// been undone or nothing was ever recorded.
func (s *SQLite) UndoHead(ctx context.Context, sessionID string) (int64, error) {
	var head int64
	err := s.db.QueryRowContext(ctx, `SELECT head FROM undo_meta WHERE session_id=?`, sessionID).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return head, err
}

// SetUndoHead moves the applied pointer without touching any file.
func (s *SQLite) SetUndoHead(ctx context.Context, sessionID string, head int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO undo_meta(session_id, next_turn, head) VALUES(?,?,?)
		 ON CONFLICT(session_id) DO UPDATE SET head=excluded.head`, sessionID, head+1, head)
	return err
}

// UndoTurns lists every recorded group, oldest first.
func (s *SQLite) UndoTurns(ctx context.Context, sessionID string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT turn FROM undo_files WHERE session_id=? ORDER BY turn ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var t int64
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UndoGroupAt loads one group. ErrNotFound when the group was pruned.
func (s *SQLite) UndoGroupAt(ctx context.Context, sessionID string, turn int64) (UndoGroup, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, existed_before, existed_after, before_blob, after_blob, mode, label, created_at
		 FROM undo_files WHERE session_id=? AND turn=? ORDER BY rowid ASC`, sessionID, turn)
	if err != nil {
		return UndoGroup{}, err
	}
	defer rows.Close()
	g := UndoGroup{SessionID: sessionID, Turn: turn}
	for rows.Next() {
		var f UndoFile
		var eb, ea int
		// A NULL blob scans as nil, which is how "no file" stays distinct from an
		// empty file (a zero-length blob).
		var before, after []byte
		var mode uint32
		var nano int64
		if err := rows.Scan(&f.Path, &eb, &ea, &before, &after, &mode, &g.Label, &nano); err != nil {
			return UndoGroup{}, err
		}
		f.Mode = mode
		if eb == 1 {
			f.Before = before
			if f.Before == nil {
				f.Before = []byte{}
			}
		}
		if ea == 1 {
			f.After = after
			if f.After == nil {
				f.After = []byte{}
			}
		}
		f.Kind = undoKind(eb == 1, ea == 1)
		g.CreatedAt = time.Unix(0, nano).UTC()
		g.Files = append(g.Files, f)
	}
	if err := rows.Err(); err != nil {
		return UndoGroup{}, err
	}
	if len(g.Files) == 0 {
		return UndoGroup{}, ErrNotFound
	}
	return g, rows.Err()
}

// UndoCount reports the recorded groups and files, for tests and for a future
// /undo --status.
func (s *SQLite) UndoCount(ctx context.Context, sessionID string) (groups, files int, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT turn), COUNT(*) FROM undo_files WHERE session_id=?`, sessionID).Scan(&groups, &files)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return groups, files, err
}
