package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"copher/internal/core"
)

// The audit trail records the decisions that needed weighing: a rule that denied
// something, and an answer a human or an automated policy gave when a rule had no
// opinion. A plain local allow is left out on purpose — in a configuration that
// allows everything, writing a row per tool call would make the table a copy of the
// transcript and the things worth reading would be buried in it.
//
// Remote commands are the exception, and they are recorded whole: a machine nobody
// is standing in front of is the one place the promise "everything done here is in
// the trail" has to hold, including the read-only ones that asked nobody anything.
// See internal/session Actor.Ask, which writes the row a rule allowed, and
// internal/policy.IsRemoteAction for which actions that covers.
//
// Rows are kept until they are deleted: a schedule has no business deciding a
// retention policy for somebody else's compliance rules.
//
// A row is written when the decision is made and finished when the work is. What a
// command returned is attached to the same row by SetAuditOutcome, keyed by the tool
// call id the gate was handed, because a trail that stopped at "allowed" cannot answer
// the question an operator actually asks afterwards, which is whether it worked.

// SaveAudit records one decision. The resource is clipped because it can carry a
// whole command line, and a trail nobody can read is not a trail.
func (s *SQLite) SaveAudit(ctx context.Context, a core.Audit) error {
	if a.ID == "" || a.Action == "" {
		return errors.New("store: an audit row needs an id and an action")
	}
	if a.Decision == "" {
		return errors.New("store: an audit row needs a decision")
	}
	at := a.CreatedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit (id, project_id, session_id, action, resource, decision, origin, host,
		                   agent, model, call_id, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
			project_id=excluded.project_id, session_id=excluded.session_id, action=excluded.action,
			resource=excluded.resource, decision=excluded.decision, origin=excluded.origin,
			host=excluded.host, agent=excluded.agent, model=excluded.model,
			call_id=excluded.call_id, created_at=excluded.created_at`,
		a.ID, a.ProjectID, a.SessionID, a.Action, clipAudit(a.Resource), a.Decision, a.Origin,
		strings.TrimSpace(a.Host), a.Agent, a.Model, a.CallID, at.UnixNano())
	return err
}

// SetAuditOutcome writes what happened onto the row the decision was recorded on,
// which is the half of the trail that only exists once the tool has run: whether the
// command reported back, and where its bytes are if it ran on a live session.
//
// The tool call id is the key because it is the one string both sides know: the
// permission layer is handed it before the work starts, and the engine has it when the
// work ends. The session is named alongside it so one conversation cannot write onto
// another's row by guessing its id. A row that never got a call id — a decision no tool
// call was stamped with — matches nothing here, which is the honest end of it: there is
// no outcome to attach.
func (s *SQLite) SetAuditOutcome(ctx context.Context, sessionID, callID string, o core.AuditOutcome) error {
	if strings.TrimSpace(callID) == "" {
		return errors.New("store: an audit outcome needs the call it belongs to")
	}
	var code any
	if o.ExitCode != nil {
		code = *o.ExitCode
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE audit SET exit_code=?, terminal_id=?, offset_start=?, offset_end=?,
		          host_log=?, snapshot_id=?, snapshot_note=?, remote_session=?
		 WHERE session_id=? AND call_id=?`,
		code, o.TerminalID, o.OffsetStart, o.OffsetEnd,
		strings.TrimSpace(o.HostLog), strings.TrimSpace(o.SnapshotID),
		strings.TrimSpace(o.SnapshotNote), strings.TrimSpace(o.RemoteSession),
		sessionID, callID)
	return err
}

// ListAudit reads the newest decisions for one project. An empty projectID lists
// every tenant, and limit 0 means a page of two hundred.
func (s *SQLite) ListAudit(ctx context.Context, projectID string, limit int) ([]core.Audit, error) {
	return s.listAudit(ctx, projectID, "", 0, limit)
}

// ListAuditHost reads the trail of one machine. An empty host answers "everything
// done on any server", which is the question the trail exists to be able to answer
// at all; a named one is the same question about prod-web.
//
// Only rows carrying a host are returned when no host is named, so this is not a
// second view of the local trail.
func (s *SQLite) ListAuditHost(ctx context.Context, projectID, host string, limit int) ([]core.Audit, error) {
	if host = strings.TrimSpace(host); host != "" {
		return s.listAudit(ctx, projectID, host, hostOne, limit)
	}
	return s.listAudit(ctx, projectID, "", hostAll, limit)
}

// hostMode is why an empty host means two different things to the two readers: the
// trail's whole shape, and the one question "what happened on the servers".
const (
	hostAny = 0 // no host filter: every row, local included
	hostOne = 1 // the named machine
	hostAll = 2 // every machine, and no local rows
)

const auditColumns = `SELECT id, project_id, session_id, action, resource, decision, origin, host,
		         agent, model, call_id, exit_code, terminal_id, offset_start, offset_end,
		         host_log, snapshot_id, snapshot_note, remote_session, created_at
		  FROM audit`

func (s *SQLite) listAudit(ctx context.Context, projectID, host string, mode int, limit int) ([]core.Audit, error) {
	if limit <= 0 {
		limit = 200
	}
	query := auditColumns
	var where []string
	args := []any{}
	if projectID != "" {
		where = append(where, `project_id=?`)
		args = append(args, projectID)
	}
	switch {
	case mode == hostAll:
		where = append(where, `host<>''`)
	case host != "":
		where = append(where, `host=?`)
		args = append(args, host)
	}
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAuditRows(rows)
}

// scanAuditRows reads the trail columns into their row. exit_code is the one column
// that may be absent rather than empty, and a value that has to hold both of those is
// read through the null wrapper rather than guessed at from zero.
func scanAuditRows(rows *sql.Rows) ([]core.Audit, error) {
	var out []core.Audit
	for rows.Next() {
		var a core.Audit
		var nano int64
		var code sql.NullInt64
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.SessionID, &a.Action, &a.Resource,
			&a.Decision, &a.Origin, &a.Host, &a.Agent, &a.Model, &a.CallID, &code,
			&a.TerminalID, &a.OffsetStart, &a.OffsetEnd,
			&a.HostLog, &a.SnapshotID, &a.SnapshotNote, &a.RemoteSession, &nano); err != nil {
			return nil, err
		}
		if code.Valid {
			n := int(code.Int64)
			a.ExitCode = &n
		}
		a.CreatedAt = time.Unix(0, nano).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListSnapshots reads the writes that left a copy behind, newest first. It is the
// question a restore starts from — "what is there to go back to on this machine" — and
// it is answered from the trail rather than from a second table, because a snapshot that
// is not tied to the decision that caused it is an unexplained file.
func (s *SQLite) ListSnapshots(ctx context.Context, projectID, host string, limit int) ([]core.Audit, error) {
	if limit <= 0 {
		limit = 200
	}
	query := auditColumns + ` WHERE snapshot_id<>''`
	args := []any{}
	if projectID != "" {
		query += ` AND project_id=?`
		args = append(args, projectID)
	}
	if host = strings.TrimSpace(host); host != "" {
		query += ` AND host=?`
		args = append(args, host)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAuditRows(rows)
}

// SnapshotByHash finds the decision one copy belongs to. The hash arrives from a
// request path, so it is treated as untrusted input and used only as a value, never as
// part of the statement; a hash that is nobody's snapshot is reported as not found
// rather than as a failure, because the restore path has to be able to say so.
func (s *SQLite) SnapshotByHash(ctx context.Context, hash string) (core.Audit, error) {
	hash = strings.TrimSpace(hash)
	if !snapshotHashPattern(hash) {
		return core.Audit{}, ErrNotFound
	}
	rows, err := s.db.QueryContext(ctx,
		auditColumns+` WHERE snapshot_id=? ORDER BY created_at DESC, id DESC LIMIT 1`, hash)
	if err != nil {
		return core.Audit{}, err
	}
	defer rows.Close()
	list, err := scanAuditRows(rows)
	if err != nil {
		return core.Audit{}, err
	}
	if len(list) == 0 {
		return core.Audit{}, ErrNotFound
	}
	return list[0], nil
}

// snapshotHashPattern is the shape of the handle this store writes: a bare sha256. A
// caller that hands back anything else — a path, a quoted string, a glob — is answered
// as not found rather than being run at all.
func snapshotHashPattern(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

// DeleteAuditBefore trims the trail up to a moment, and reports how many rows went.
// The caller decides what an audit trail is worth keeping; the store only obeys.
func (s *SQLite) DeleteAuditBefore(ctx context.Context, projectID string, before time.Time) (int, error) {
	query := `DELETE FROM audit WHERE created_at<?`
	args := []any{before.UnixNano()}
	if projectID != "" {
		query += ` AND project_id=?`
		args = append(args, projectID)
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// clipAudit keeps a resource readable in a table row: what a command was, not the
// whole shell invocation with its heredoc.
func clipAudit(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 240 {
		return string(r[:240]) + "…"
	}
	return s
}
