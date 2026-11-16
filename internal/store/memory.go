package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"copher/internal/memory"
)

// SaveMemory inserts or updates one durable note. The id is the identity: a caller
// that revised a note keeps the same id, and the created_at column is left alone.
func (s *SQLite) SaveMemory(ctx context.Context, m memory.Memory) error {
	m.Normalize()
	if m.ID == "" {
		return errors.New("store: memory needs an id")
	}
	if err := m.Validate(); err != nil {
		return err
	}
	tags := "[]"
	if len(m.Tags) > 0 {
		b, err := json.Marshal(m.Tags)
		if err != nil {
			return fmt.Errorf("store: encoding memory tags: %w", err)
		}
		tags = string(b)
	}
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	pinned := 0
	if m.Pinned {
		pinned = 1
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO memories(id, project_id, scope, kind, text, tags, source, pinned, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   project_id=excluded.project_id, scope=excluded.scope, kind=excluded.kind,
		   text=excluded.text, tags=excluded.tags, source=excluded.source,
		   pinned=excluded.pinned, updated_at=excluded.updated_at`,
		m.ID, m.ProjectID, m.Scope, m.Kind, m.Text, tags, m.Source, pinned,
		m.CreatedAt.UnixNano(), m.UpdatedAt.UnixNano())
	return err
}

// ListMemories returns a project's notes. includeGlobal adds the notes that follow
// the person rather than the repository; limit <= 0 means every note.
//
// A global note keeps the project it was written in as its origin, so a filter that
// only compared project_id would leak every global note into the listing of the
// project that happened to write it. The scope is compared explicitly for that reason.
func (s *SQLite) ListMemories(ctx context.Context, projectID string, includeGlobal bool, limit int) ([]memory.Memory, error) {
	query := `SELECT id, project_id, scope, kind, text, tags, source, pinned, created_at, updated_at
		FROM memories WHERE project_id=? AND scope=?`
	args := []any{projectID, memory.ScopeProject}
	if includeGlobal {
		query = `SELECT id, project_id, scope, kind, text, tags, source, pinned, created_at, updated_at
			FROM memories WHERE (project_id=? AND scope=?) OR scope=?`
		args = append(args, memory.ScopeGlobal)
	}
	query += ` ORDER BY pinned DESC, updated_at DESC, id ASC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []memory.Memory
	for rows.Next() {
		var (
			m       memory.Memory
			tags    string
			pinned  int
			created int64
			updated int64
		)
		if err := rows.Scan(&m.ID, &m.ProjectID, &m.Scope, &m.Kind, &m.Text, &tags,
			&m.Source, &pinned, &created, &updated); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tags), &m.Tags); err != nil {
			return nil, fmt.Errorf("store: decoding tags for memory %s: %w", m.ID, err)
		}
		m.Pinned = pinned != 0
		m.CreatedAt = time.Unix(0, created).UTC()
		m.UpdatedAt = time.Unix(0, updated).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteMemory removes one note. A note that is already gone is not an error: the
// caller asked for it not to be there, and it is not there.
func (s *SQLite) DeleteMemory(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM memories WHERE id=?`, id)
	return err
}

// MemoryByText finds a note with the same text in the same scope. It is the dedup
// check an add makes before inserting: a model that re-learns the same fact every
// session should update one note, not grow a list of paraphrases.
func (s *SQLite) MemoryByText(ctx context.Context, projectID, scope, text string) (memory.Memory, bool, error) {
	var (
		m       memory.Memory
		tags    string
		pinned  int
		created int64
		updated int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, scope, kind, text, tags, source, pinned, created_at, updated_at
		 FROM memories WHERE project_id=? AND scope=? AND text=? ORDER BY updated_at DESC LIMIT 1`,
		projectID, scope, text).
		Scan(&m.ID, &m.ProjectID, &m.Scope, &m.Kind, &m.Text, &tags, &m.Source,
			&pinned, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return memory.Memory{}, false, nil
	}
	if err != nil {
		return memory.Memory{}, false, err
	}
	if err := json.Unmarshal([]byte(tags), &m.Tags); err != nil {
		return memory.Memory{}, false, err
	}
	m.Pinned = pinned != 0
	m.CreatedAt = time.Unix(0, created).UTC()
	m.UpdatedAt = time.Unix(0, updated).UTC()
	return m, true, nil
}
