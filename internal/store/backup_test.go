package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// A backup is here for the one case a copied file does not cover: the writes since the
// last checkpoint live in the -wal beside the database, so a copy of the .db alone is a
// database from somewhere in the past — or one that will not open. The tests below are
// that difference, kept honest by checking the -wal is actually there before the backup
// is taken.

func seedOneSession(t *testing.T, st *SQLite) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := core.Session{
		ID: "ses_backup", ProjectID: "prj_backup", Location: "/tmp", Title: "the one that matters",
		Agent: "build", Model: "fake/echo", Status: core.StatusIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 1, Type: core.EvSessionUpdated, Time: now, Data: sess,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTrigger(ctx, core.Trigger{
		ID: "trg_1", Source: "ci", Text: "build failed", Status: "received",
		Dedup: "run-42", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

// tableCounts reads the rows of every table this schema creates, which is the comparison
// a backup has to survive: not "the file opens" but "nothing in it is missing".
func tableCounts(t *testing.T, path string) map[string]int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	out := map[string]int64{}
	for _, n := range names {
		if !isBareIdentifier(n) {
			t.Fatalf("this schema has a table named %q, which this helper cannot count", n)
		}
		var c int64
		if err := db.QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&c); err != nil {
			t.Fatalf("counting %s: %v", n, err)
		}
		out[n] = c
	}
	return out
}

// isBareIdentifier keeps the quoted name above a name this schema actually wrote, rather
// than whatever a file claims.
func isBareIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			continue
		}
		return false
	}
	return true
}

func TestABackupHoldsTheWritesThatAreStillInTheWAL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "copher.db")
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	seedOneSession(t, st)
	// The scenario rather than a tidy one: a live database whose log has not been folded
	// back in. Were this file absent, the test would be about a copied file and not about
	// the tail a copied file loses.
	if _, err := os.Stat(path + "-wal"); err != nil {
		st.Close()
		t.Fatalf("the database has no -wal to miss, so there is nothing here to prove: %v", err)
	}

	// A directory that does not exist yet is the shape of a cron job pointed at
	// ~/backups/copher/ for the first time.
	dest := filepath.Join(dir, "nightly", "copher.db")
	if err := st.VacuumInto(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	wantVersion, err := st.userVersion()
	if err != nil {
		t.Fatal(err)
	}
	want := tableCounts(t, path)
	st.Close()

	if _, err := os.Stat(dest + "-wal"); err == nil {
		t.Fatal("the backup arrived with a -wal of its own, so it is not readable on its own")
	}
	if got := tableCounts(t, dest); len(want) > 0 && !sameCounts(want, got) {
		t.Fatalf("backup rows = %v, want the source's %v", got, want)
	}

	// The file has to open as a database this build reads, at the schema version it was
	// taken from: a backup that came out at user_version 0 would have migration 2 replayed
	// on it — an ALTER TABLE adding a column the backup already has — and would refuse to
	// start rather than restore.
	again, err := OpenSQLite(dest)
	if err != nil {
		t.Fatalf("the backup does not open: %v", err)
	}
	defer again.Close()
	if gotVersion, err := again.userVersion(); err != nil {
		t.Fatal(err)
	} else if gotVersion != wantVersion {
		t.Fatalf("backup user_version = %d, source was %d", gotVersion, wantVersion)
	}
	got, err := again.GetSession(context.Background(), "ses_backup")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "the one that matters" {
		t.Fatalf("restored session = %#v", got)
	}
}

func TestABackupRefusesToWriteOverABackup(t *testing.T) {
	dir := t.TempDir()
	st := openTestStore(t)
	seedOneSession(t, st)

	dest := filepath.Join(dir, "last-night.db")
	if err := os.WriteFile(dest, []byte(" somebody's file, not a database "), 0o600); err != nil {
		t.Fatal(err)
	}
	err := st.VacuumInto(context.Background(), dest)
	if err == nil {
		t.Fatal("a backup was written over a file that was already there")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want the plain reason rather than a SQLite message", err)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "not a database") {
		t.Fatalf("the file that was there got overwritten anyway: %q", raw)
	}
}

func TestABackupNamesAFailureForWhatItWasDoing(t *testing.T) {
	st := openTestStore(t)
	// The parent directories are created on the way, so an unreachable destination here is
	// one whose ancestor is a file: the write cannot be made, and the answer should still
	// say "backup" and name the path.
	root := t.TempDir()
	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(blocker, "one.db")
	err := st.VacuumInto(context.Background(), dest)
	if err == nil {
		t.Fatal("an impossible destination reported no error")
	}
	if !strings.HasPrefix(err.Error(), "backup: ") || !strings.Contains(err.Error(), "not-a-directory") {
		t.Fatalf("err = %v, want one naming the backup and the path it could not make", err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a failed backup left something at the destination")
	}
}

func sameCounts(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
