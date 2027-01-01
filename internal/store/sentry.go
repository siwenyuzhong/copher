package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
)

// The sentry trail. It is append-only on purpose: the bot works while nobody is
// watching, so its record has to be something a person reads afterwards rather
// than something the session itself would have to still exist to explain. That is
// also why a row carries the session's title: a conversation deleted from the
// sidebar leaves the row standing, and a row pointing at nothing is not a record.

// SaveSentryEvent appends one row.
func (s *SQLite) SaveSentryEvent(ctx context.Context, e core.SentryEvent) error {
	if e.ID == "" {
		return fmt.Errorf("store: sentry event needs an id")
	}
	if e.SessionID == "" {
		return fmt.Errorf("store: sentry event needs a session")
	}
	open, err := json.Marshal(e.Open)
	if err != nil {
		return fmt.Errorf("store: encoding sentry tasks: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sentry_events(id, project_id, session_id, session_title, kind, open_tasks, text, round, created_at, user_id)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		e.ID, e.ProjectID, e.SessionID, e.SessionTitle, e.Kind, string(open), e.Text, e.Round,
		secOf(e.CreatedAt), e.UserID)
	return err
}

// ListSentryEvents returns the trail newest first. An empty projectID lists every
// tenant, matching ListAudit; a limit <= 0 means the caller takes everything this
// build will draw.
func (s *SQLite) ListSentryEvents(ctx context.Context, projectID, userID string, limit int) ([]core.SentryEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	query := `SELECT id, project_id, session_id, session_title, kind, open_tasks, text, round, created_at
	          FROM sentry_events`
	args := []any{}
	where := []string{}
	if projectID != "" {
		where = append(where, `project_id=?`)
		args = append(args, projectID)
	}
	// 任务按用户隔离：登录账号只看自己会话的哨兵记录与无主记录。
	if userID != "" {
		where = append(where, `(user_id=? OR user_id='')`)
		args = append(args, userID)
	}
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.SentryEvent{}
	for rows.Next() {
		var (
			e    core.SentryEvent
			open string
			sec  int64
		)
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.SessionID, &e.SessionTitle, &e.Kind, &open, &e.Text, &e.Round, &sec); err != nil {
			return nil, err
		}
		if open != "" {
			if err := json.Unmarshal([]byte(open), &e.Open); err != nil {
				return nil, fmt.Errorf("store: decoding sentry tasks for %s: %w", e.ID, err)
			}
		}
		e.CreatedAt = unixSec(sec)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SentrySessionRound counts the nudges already spent on one session, which is how
// the bot stays bounded across restarts: the number lives in the trail rather than
// in the memory of a process that may not be the one that started the watch.
func (s *SQLite) SentrySessionRound(ctx context.Context, sessionID string) (int, time.Time, error) {
	var (
		round int
		last  int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(round),0), COALESCE(MAX(created_at),0)
		 FROM sentry_events WHERE session_id=? AND kind=?`, sessionID, core.SentryNudged).
		Scan(&round, &last)
	if err != nil && err != sql.ErrNoRows {
		return 0, time.Time{}, err
	}
	return round, unixSec(last), nil
}

// DeleteSentryEvent removes one trail row within the tenant's scope. Deleting a
// row also frees the session from the nudge count it contributed, which is what
// a person expects when they clear a stale record.
func (s *SQLite) DeleteSentryEvent(ctx context.Context, projectID, id string) error {
	if id == "" {
		return fmt.Errorf("store: sentry event needs an id")
	}
	if projectID == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM sentry_events WHERE id=?`, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM sentry_events WHERE project_id=? AND id=?`, projectID, id)
	return err
}
