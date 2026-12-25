package store

import (
	"context"
	"fmt"
)

// Hidden commits are a view preference on the Git page, scoped to the tenant and
// repository: deleting a log row never rewrites the repository itself. A hash is
// the identity here because a commit's full hash names one commit globally; a
// short hash is only what the UI shows.

func (s *SQLite) HideVcsCommit(ctx context.Context, projectID, repoRoot, hash string) error {
	if hash == "" {
		return fmt.Errorf("store: hidden commit needs a hash")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO hidden_vcs_commits(project_id, repo_root, hash) VALUES(?,?,?)`,
		projectID, repoRoot, hash)
	return err
}

func (s *SQLite) UnhideVcsCommit(ctx context.Context, projectID, repoRoot, hash string) error {
	if hash == "" {
		return fmt.Errorf("store: hidden commit needs a hash")
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM hidden_vcs_commits WHERE project_id=? AND repo_root=? AND hash=?`,
		projectID, repoRoot, hash)
	return err
}

func (s *SQLite) ListHiddenVcsCommits(ctx context.Context, projectID, repoRoot string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT hash FROM hidden_vcs_commits WHERE project_id=? AND repo_root=?`, projectID, repoRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		out[hash] = true
	}
	return out, rows.Err()
}
