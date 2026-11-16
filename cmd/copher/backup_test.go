package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/store"
)

// What the backup command owes a person who is about to trust it with their only copy:
// the file it says it wrote is the file it wrote, it opens as a database of this build,
// and a database that is not there is reported rather than invented.

func seedDB(t *testing.T, path string) {
	t.Helper()
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := core.Session{
		ID: "ses_cli", ProjectID: "prj_cli", Location: "/tmp", Title: "worth keeping",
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
}

func TestABackupCommandCopiesTheDatabaseAndSaysWhere(t *testing.T) {
	env := newSecretEnv(t)
	t.Setenv("COPHER_DB", "")
	seedDB(t, env.db)

	// A directory that does not exist yet is the usual first run of a scheduled backup.
	dest := filepath.Join(t.TempDir(), "nightly", "copher.db")
	var out bytes.Buffer
	if err := backupCmd(&out, []string{"-dir", env.workdir, "-db", env.db, "-to", dest}); err != nil {
		t.Fatal(err)
	}
	report := out.String()
	if !strings.Contains(report, dest) {
		t.Fatalf("the report never names the file it wrote: %s", report)
	}
	if strings.Contains(report, "worth keeping") {
		t.Fatalf("the report quoted session content:\n%s", report)
	}
	// Before anything opens it: a copy that arrives needing a -wal beside it is not a
	// copy, and the first reader is the one that would find out.
	if _, err := os.Stat(dest + "-wal"); err == nil {
		t.Fatal("the copy came with a -wal of its own, so it is not a whole database")
	}
	// The copy has to be a database this build reads, holding the session the original had.
	st, err := store.OpenSQLite(dest)
	if err != nil {
		t.Fatalf("the copy is not a database this build reads: %v", err)
	}
	defer st.Close()
	got, err := st.GetSession(context.Background(), "ses_cli")
	if err != nil {
		t.Fatalf("the copy has no session in it: %v", err)
	}
	if got.Title != "worth keeping" {
		t.Fatalf("the copy holds %#v", got)
	}
}

func TestABackupCommandNamesItsOwnFileBesideTheDatabase(t *testing.T) {
	env := newSecretEnv(t)
	t.Setenv("COPHER_DB", "")
	seedDB(t, env.db)

	var out bytes.Buffer
	if err := backupCmd(&out, []string{"-dir", env.workdir, "-db", env.db}); err != nil {
		t.Fatal(err)
	}
	dest := backupPathFromReport(t, out.String())
	if filepath.Dir(dest) != filepath.Dir(env.db) {
		t.Fatalf("backup went to %s, want it beside %s", dest, env.db)
	}
	if !strings.HasPrefix(filepath.Base(dest), "copher-backup-") || !strings.HasSuffix(dest, ".db") {
		t.Fatalf("the default name %q does not say what it is", filepath.Base(dest))
	}

	// The same second twice is the one thing a stamped name cannot do, and the answer
	// should not read as a complaint about a name nobody typed.
	var again bytes.Buffer
	err := backupCmd(&again, []string{"-dir", env.workdir, "-db", env.db})
	if err == nil || !strings.Contains(err.Error(), "-to") {
		t.Fatalf("a second backup in one second answered %v, want one telling about -to", err)
	}
}

func TestABackupCommandReportsTheJSONOfWhatItWrote(t *testing.T) {
	env := newSecretEnv(t)
	t.Setenv("COPHER_DB", "")
	seedDB(t, env.db)
	dest := filepath.Join(t.TempDir(), "copher.db")

	var out bytes.Buffer
	if err := backupCmd(&out, []string{"-dir", env.workdir, "-db", env.db, "-to", dest, "-json"}); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Database string `json:"database"`
		Backup   string `json:"backup"`
		Bytes    int64  `json:"bytes"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("the -json output is not JSON (%v): %s", err, out.String())
	}
	if report.Backup != dest || report.Database != env.db {
		t.Fatalf("report = %+v", report)
	}
	if report.Bytes <= 0 {
		t.Fatalf("a database with a session in it reported %d bytes", report.Bytes)
	}
}

func TestABackupCommandRefusesToInventADatabase(t *testing.T) {
	env := newSecretEnv(t)
	t.Setenv("COPHER_DB", "")
	dest := filepath.Join(t.TempDir(), "copher.db")

	var out bytes.Buffer
	err := backupCmd(&out, []string{"-dir", env.workdir, "-db", env.db, "-to", dest})
	if err == nil || !strings.Contains(err.Error(), "nothing to back up") {
		t.Fatalf("err = %v, want the plain answer that there is no database here", err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a backup was written for a database that does not exist")
	}
	if _, err := os.Stat(env.db); err == nil {
		t.Fatal("the command created the empty database it was meant to back up")
	}
}

// backupPathFromReport pulls the written path back out of the text report, which is the
// only way a default name can be checked: the command chose it, not the test.
func backupPathFromReport(t *testing.T, report string) string {
	t.Helper()
	for _, line := range strings.Split(report, "\n") {
		if s := strings.TrimSpace(line); strings.HasPrefix(s, "backup:") {
			fields := strings.Fields(s)
			if len(fields) >= 2 {
				return fields[1]
			}
		}
	}
	t.Fatalf("no backup path in the report:\n%s", report)
	return ""
}
