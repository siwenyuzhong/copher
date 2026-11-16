package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"copher/internal/workflow"
)

// SaveWorkflow inserts or updates a recipe. The id is the identity; created_at is
// preserved on an update because when a recipe first appeared is a fact about it.
func (s *SQLite) SaveWorkflow(ctx context.Context, def workflow.Definition) error {
	if def.ID == "" {
		return errors.New("store: workflow needs an id")
	}
	if def.Spec.Name == "" {
		return errors.New("store: workflow needs a name")
	}
	spec, err := json.Marshal(def.Spec)
	if err != nil {
		return fmt.Errorf("store: encoding workflow spec: %w", err)
	}
	now := time.Now().UTC()
	if def.CreatedAt.IsZero() {
		def.CreatedAt = now
	}
	def.UpdatedAt = now
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO workflows(id, project_id, name, description, spec, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   project_id=excluded.project_id, name=excluded.name,
		   description=excluded.description, spec=excluded.spec, updated_at=excluded.updated_at`,
		def.ID, def.ProjectID, def.Spec.Name, def.Spec.Description, spec,
		def.CreatedAt.UnixNano(), def.UpdatedAt.UnixNano())
	return err
}

// GetWorkflow loads one recipe by id or name. The name fallback is deliberate: a
// person types the name they wrote, and asking them to find an id first is a CLI
// obstacle rather than a safety property.
func (s *SQLite) GetWorkflow(ctx context.Context, id string) (workflow.Definition, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, spec, created_at, updated_at FROM workflows
		 WHERE id=? OR name=? ORDER BY CASE WHEN id=? THEN 0 ELSE 1 END LIMIT 1`,
		id, id, id)
	return scanWorkflow(row)
}

// ListWorkflows returns a project's recipes, newest first. An empty projectID means
// every tenant, which is what the CLI on a single-tenant machine wants.
func (s *SQLite) ListWorkflows(ctx context.Context, projectID string) ([]workflow.Definition, error) {
	query := `SELECT id, project_id, spec, created_at, updated_at FROM workflows`
	var args []any
	if projectID != "" {
		query += ` WHERE project_id=?`
		args = append(args, projectID)
	}
	query += ` ORDER BY name ASC, updated_at DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []workflow.Definition
	for rows.Next() {
		def, err := scanWorkflow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, def)
	}
	return out, rows.Err()
}

func scanWorkflow(row interface{ Scan(...any) error }) (workflow.Definition, error) {
	var (
		def     workflow.Definition
		raw     []byte
		created int64
		updated int64
	)
	if err := row.Scan(&def.ID, &def.ProjectID, &raw, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return workflow.Definition{}, ErrNotFound
		}
		return workflow.Definition{}, err
	}
	if err := json.Unmarshal(raw, &def.Spec); err != nil {
		return workflow.Definition{}, fmt.Errorf("store: decoding workflow %s: %w", def.ID, err)
	}
	def.CreatedAt = time.Unix(0, created).UTC()
	def.UpdatedAt = time.Unix(0, updated).UTC()
	return def, nil
}

// DeleteWorkflow removes a recipe. Its runs stay: a run is a record of what happened,
// not a child of the file that described it.
func (s *SQLite) DeleteWorkflow(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM workflows WHERE id=?`, id)
	return err
}

// SaveWorkflowRun records one execution. The step list is stored as JSON because a
// run is read as a whole: nobody queries the middle of a step's output.
func (s *SQLite) SaveWorkflowRun(ctx context.Context, run workflow.Run) error {
	if run.ID == "" {
		return errors.New("store: workflow run needs an id")
	}
	data, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("store: encoding workflow run: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO workflow_runs(id, workflow_id, project_id, name, status, started_at, finished_at, data)
		 VALUES(?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   status=excluded.status, finished_at=excluded.finished_at, data=excluded.data`,
		run.ID, run.WorkflowID, run.ProjectID, run.Name, run.Status,
		run.Started.UnixNano(), run.Finished.UnixNano(), data)
	return err
}

// ListWorkflowRuns returns a recipe's recent runs. An empty workflowID lists every
// run for the project, which is what "did anything fail overnight?" asks.
func (s *SQLite) ListWorkflowRuns(ctx context.Context, projectID, workflowID string, limit int) ([]workflow.Run, error) {
	query := `SELECT data FROM workflow_runs WHERE 1=1`
	var args []any
	if projectID != "" {
		query += ` AND project_id=?`
		args = append(args, projectID)
	}
	if workflowID != "" {
		query += ` AND workflow_id=?`
		args = append(args, workflowID)
	}
	query += ` ORDER BY started_at DESC, id DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []workflow.Run
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var run workflow.Run
		if err := json.Unmarshal(raw, &run); err != nil {
			return nil, fmt.Errorf("store: decoding workflow run: %w", err)
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// GetWorkflowRun loads one run by id.
func (s *SQLite) GetWorkflowRun(ctx context.Context, id string) (workflow.Run, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT data FROM workflow_runs WHERE id=?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return workflow.Run{}, ErrNotFound
	}
	if err != nil {
		return workflow.Run{}, err
	}
	var run workflow.Run
	if err := json.Unmarshal(raw, &run); err != nil {
		return workflow.Run{}, err
	}
	return run, nil
}
