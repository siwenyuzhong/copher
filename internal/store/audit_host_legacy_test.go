package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// legacyAuditDDL is the audit table as every build before the remote trail wrote it.
// A CREATE TABLE IF NOT EXISTS leaves an existing database in exactly that shape, so
// the host column can only arrive through ensureColumn — and an index over a column
// that is not there yet is not a warning: it is a hard failure at Open, which means a
// server with any history at all refuses to start.
const legacyAuditDDL = `CREATE TABLE audit (
	id         TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	action     TEXT NOT NULL,
	resource   TEXT NOT NULL DEFAULT '',
	decision   TEXT NOT NULL,
	origin     TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0
)`

func TestAnOldAuditDatabaseStillOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacyAuditDDL); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	if _, err := db.Exec(
		`INSERT INTO audit(id, project_id, action, decision, created_at)
		 VALUES('aud_old', 'prj_a', 'edit', 'allow', ?)`, at.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("a database whose audit table predates the host column refused to open: %v", err)
	}
	list, err := st.ListAudit(ctx, "prj_a", 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListAudit = %+v, %v", list, err)
	}
	// A row written before the column existed was made on this machine, which is what
	// an empty host already means, so the legacy row must read back unchanged.
	if list[0].Host != "" {
		t.Fatalf("legacy row host = %q, want the local empty", list[0].Host)
	}
	if err := st.SaveAudit(ctx, remoteAudit("aud_prod", "prj_a", "prod-web", "shell_remote", at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListAuditHost(ctx, "prj_a", "prod-web", 0)
	if err != nil || len(got) != 1 {
		t.Fatalf("host trail = %+v, %v", got, err)
	}
	// The index is the statement that needs the column, so it is also the statement
	// that proves the order migrate() works in.
	var indexed int
	if err := st.db.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='idx_audit_host'`).Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	if indexed != 1 {
		t.Fatal("the host trail has no index of its own on an upgraded database")
	}
	st.Close()

	// migrate runs on every open, and ALTER TABLE cannot be re-run: the second open is
	// what proves the check, not the first.
	again, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopening the upgraded database: %v", err)
	}
	defer again.Close()
	if l, err := again.ListAudit(ctx, "prj_a", 0); err != nil || len(l) != 2 {
		t.Fatalf("after a second open = %+v, %v", l, err)
	}
}
