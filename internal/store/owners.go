package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SessionOwner reads the cross-process claim on a session's turn: the pid of
// the process running it and the last heartbeat it wrote. ErrNotFound means
// nobody claims the session — either no turn is in flight or the owner
// released the claim on its way out.
func (s *SQLite) SessionOwner(ctx context.Context, sessionID string) (int, time.Time, error) {
	var pid int
	var beat int64
	err := s.db.QueryRowContext(ctx,
		`SELECT pid, heartbeat FROM session_owners WHERE session_id=?`, sessionID).Scan(&pid, &beat)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, ErrNotFound
	}
	if err != nil {
		return 0, time.Time{}, err
	}
	return pid, time.Unix(0, beat).UTC(), nil
}

// SaveSessionOwner writes the claim, taking it or refreshing its heartbeat.
// The caller decides whether it may take the claim (see session.claimTurn);
// this is the plain upsert both taking and heartbeating use.
func (s *SQLite) SaveSessionOwner(ctx context.Context, sessionID string, pid int, beat time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO session_owners(session_id, pid, heartbeat) VALUES(?,?,?)
		 ON CONFLICT(session_id) DO UPDATE SET pid=excluded.pid, heartbeat=excluded.heartbeat`,
		sessionID, pid, beat.UnixNano())
	return err
}

// ReleaseSessionOwner drops the claim, but only while pid still holds it: a
// late release from a turn that already lost the claim to another process
// must not unlock that process's turn.
func (s *SQLite) ReleaseSessionOwner(ctx context.Context, sessionID string, pid int) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM session_owners WHERE session_id=? AND pid=?`, sessionID, pid)
	return err
}
