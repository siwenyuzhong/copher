package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// legacyJobsDDL is the jobs table as the build before catch-up policies created it.
// Every database written before then has exactly this shape on disk, and CREATE
// TABLE IF NOT EXISTS leaves it that way — which is what ensureColumn exists for.
const legacyJobsDDL = `CREATE TABLE jobs (
	id          TEXT PRIMARY KEY,
	cron        TEXT NOT NULL,
	prompt      TEXT NOT NULL,
	session_id  TEXT NOT NULL DEFAULT '',
	mode        TEXT NOT NULL DEFAULT '',
	agent       TEXT NOT NULL DEFAULT '',
	project_id  TEXT NOT NULL DEFAULT '',
	workdir     TEXT NOT NULL DEFAULT '',
	enabled     INTEGER NOT NULL DEFAULT 1,
	next_run    INTEGER NOT NULL DEFAULT 0,
	last_run    INTEGER NOT NULL DEFAULT 0,
	last_result TEXT NOT NULL DEFAULT '',
	lease_owner TEXT NOT NULL DEFAULT '',
	lease_until INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL DEFAULT 0
)`

func TestAnOldJobsTableGainsTheAddedColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacyJobsDDL); err != nil {
		t.Fatal(err)
	}
	planned := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	if _, err := db.Exec(
		`INSERT INTO jobs(id, cron, prompt, project_id, enabled, next_run, created_at)
		 VALUES('job_old', '0 9 * * *', 'standup', 'prj_a', 1, ?, ?)`,
		planned.Unix(), planned.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("opening a database whose jobs table predates the policy columns: %v", err)
	}
	old, err := st.GetJob(ctx, "job_old")
	if err != nil {
		t.Fatal(err)
	}
	// The added columns default to exactly what the code used to hard-code, so an old
	// row means "no policy of my own" rather than "some policy nobody chose", and no
	// model rather than a model invented on the way past.
	if old.CatchUp != "" || old.MaxMissed != 0 || old.Model != "" || !old.NextRun.Equal(planned) {
		t.Fatalf("the legacy row came back changed: %+v", old)
	}

	j := newJob("job_new", "prj_a", "*/10 * * * *", "look at the queue", planned.Add(time.Hour))
	j.CatchUp = "all"
	j.MaxMissed = 5
	j.Model = "anthropic/claude"
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob(ctx, "job_new")
	if err != nil {
		t.Fatal(err)
	}
	if got.CatchUp != "all" || got.MaxMissed != 5 || got.Model != "anthropic/claude" {
		t.Fatalf("the policy did not survive the round trip: %+v", got)
	}
	// An upsert that leaves the policy out would be a schedule edit silently resetting
	// it, so the write path has to carry these two like every other field.
	j.CatchUp = "last"
	j.MaxMissed = 0
	j.Model = ""
	if err := st.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetJob(ctx, "job_new"); err != nil {
		t.Fatal(err)
	} else if got.CatchUp != "last" || got.MaxMissed != 0 || got.Model != "" {
		t.Fatalf("an update kept the old policy: %+v", got)
	}
	list, err := st.ListJobs(ctx, "prj_a")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("ListJobs returned %d jobs", len(list))
	}
	st.Close()

	// migrate runs on every open, and ALTER TABLE cannot be re-run: the second open
	// is what proves the check, not the first.
	again, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopening the upgraded database: %v", err)
	}
	defer again.Close()
	if got, err := again.GetJob(ctx, "job_new"); err != nil {
		t.Fatal(err)
	} else if got.CatchUp != "last" {
		t.Fatalf("a second migrate lost the policy: %+v", got)
	}
}
