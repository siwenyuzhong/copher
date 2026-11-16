package store

import (
	"context"
	"time"

	"copher/internal/core"
)

// PruneEvents keeps only the newest keep durable events of every session and reports
// how many rows went.
//
// The event log is what a client reconnects to: it replays from the sequence it last
// saw. A gap is a supported answer — the bus tells the client to resync from the
// projected messages — so keeping a window of recent events costs nothing a real client
// depends on, while keeping every event of a session that has had a hundred turns keeps
// bytes nobody will ever ask for again.
//
// keep <= 0 prunes nothing and reports zero: retention that is switched off has to be
// able to say so without a caller inventing a number.
func (s *SQLite) PruneEvents(ctx context.Context, keep int) (int, error) {
	if keep <= 0 {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM events WHERE rowid IN (
			SELECT rowid FROM (
				SELECT rowid, ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY seq DESC) AS rn
				FROM events
			) WHERE rn > ?
		)`, keep)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// PruneSessions deletes sessions with no activity since cutoff along with everything
// hanging off them, and reports how many sessions went. A project that was opened once
// for one question otherwise keeps its transcript forever, and the rows accumulate per
// conversation rather than per byte of work.
//
// Running and waiting sessions are never touched: a session that is mid-turn is not an
// idle one, and its updated_at can be old precisely because the turn is long.
func (s *SQLite) PruneSessions(ctx context.Context, cutoff time.Time, projectID string) (int, error) {
	// Every fragment below is a literal; only the values reach the driver, so a
	// caller-supplied project cannot widen the query.
	args := []any{cutoff.UnixNano(), core.StatusRunning, core.StatusWaiting}
	where := `updated_at < ? AND status NOT IN (?, ?)`
	if projectID != "" {
		where += ` AND project_id = ?`
		args = append(args, projectID)
	}
	var ids []string
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM sessions WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	deleted := 0
	for _, id := range ids {
		if err := s.DeleteSession(ctx, id); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
