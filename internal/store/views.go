package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SessionView is the sidebar's opinion about one session: pinned above the rest,
// archived out of the way. It deliberately is not a field of core.Session — the
// session row is one json blob its actor writes whole, so a flag living there
// would need the actor started (which reads the entire transcript into memory)
// and would be wiped by the next unrelated save of that blob.
//
// A row exists only once something has been marked. No row means neither pinned
// nor archived, so the absence of a session here is a default rather than an error.
type SessionView struct {
	SessionID string    `json:"sessionID"`
	Pinned    bool      `json:"pinned"`
	Archived  bool      `json:"archived"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SetSessionView writes one flag and returns the whole view. A nil pointer leaves
// that flag as it was, so unpinning cannot silently archive.
func (s *SQLite) SetSessionView(ctx context.Context, sessionID string, pinned, archived *bool) (SessionView, error) {
	var (
		view       = SessionView{SessionID: sessionID}
		nano       int64
		hadPinned  int
		hadArchive int
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT pinned, archived, updated_at FROM session_views WHERE session_id=?`, sessionID).
		Scan(&hadPinned, &hadArchive, &nano)
	if errors.Is(err, sql.ErrNoRows) {
		// Never marked — which is also what a deleted session looks like from here.
		// Tell the two apart: nothing but DeleteSession removes these rows, so an
		// orphan would outlive every chance of being cleaned up.
		if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id=?`, sessionID).Scan(new(int)); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return SessionView{}, ErrNotFound
			}
			return SessionView{}, err
		}
	} else if err != nil {
		return SessionView{}, err
	}
	view.Pinned, view.Archived = hadPinned != 0, hadArchive != 0
	if pinned != nil {
		view.Pinned = *pinned
	}
	if archived != nil {
		view.Archived = *archived
	}
	view.UpdatedAt = time.Now().UTC()
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO session_views(session_id, pinned, archived, updated_at)
		 VALUES(?,?,?,?)
		 ON CONFLICT(session_id) DO UPDATE SET
		   pinned=excluded.pinned, archived=excluded.archived, updated_at=excluded.updated_at`,
		sessionID, bitOf(view.Pinned), bitOf(view.Archived), view.UpdatedAt.UnixNano())
	if err != nil {
		return SessionView{}, err
	}
	return view, nil
}

// ListSessionViews reads the marks for one project; an empty projectID lists every
// tenant, matching ListAudit. The join means a mark can never be reported for a
// session that no longer exists.
func (s *SQLite) ListSessionViews(ctx context.Context, projectID string) ([]SessionView, error) {
	query := `SELECT v.session_id, v.pinned, v.archived, v.updated_at
		          FROM session_views v JOIN sessions s ON s.id = v.session_id`
	args := []any{}
	if projectID != "" {
		query += ` WHERE s.project_id=?`
		args = append(args, projectID)
	}
	query += ` ORDER BY v.updated_at DESC, v.session_id DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionView
	for rows.Next() {
		var (
			v        SessionView
			pinned   int
			archived int
			nano     int64
		)
		if err := rows.Scan(&v.SessionID, &pinned, &archived, &nano); err != nil {
			return nil, err
		}
		v.Pinned, v.Archived, v.UpdatedAt = pinned != 0, archived != 0, time.Unix(0, nano).UTC()
		out = append(out, v)
	}
	return out, rows.Err()
}

// bitOf stores a flag the way the jobs table does: an integer, so the read back is
// a number the driver has always known how to scan.
func bitOf(on bool) int {
	if on {
		return 1
	}
	return 0
}
