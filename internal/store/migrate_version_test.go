package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// withSteps stands in for the changelog during a test. The list is a package variable
// because migrateVersioned reads it the way it reads the statements above — as a property
// of this build — and a test that wants to watch the versioning has to write it, so the
// replacement is put back on the way out.
func withSteps(t *testing.T, steps ...migration) {
	t.Helper()
	previous := migrations
	migrations = steps
	t.Cleanup(func() { migrations = previous })
}

// rawVersion reads the header number through its own handle, because a test that asked the
// store would be asking the thing it is checking.
func rawVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func tableExists(t *testing.T, path, name string) bool {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got string
	err = db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return got == name
}

func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "schema.db")
}

// headVersion is the newest number this build knows, which is the number every fresh
// or upgraded database is expected to carry. It is read from the changelog rather than
// written down because a test that names 1 has to be edited the first time anybody adds
// a step, and a test that edits itself to pass proves nothing.
func headVersion() int {
	head := schemaBaseline
	for _, m := range migrations {
		if m.version > head {
			head = m.version
		}
	}
	return head
}

// TestAFreshDatabaseIsStampedOnce says the two things a version number is for: a new file
// ends up with the number rather than a zero nobody has to explain again, and opening it a
// second time changes nothing — which is the case every start of the program is.
func TestAFreshDatabaseIsStampedOnce(t *testing.T) {
	path := dbPath(t)
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if v := st.userVersionOrFail(t); v != headVersion() {
		t.Fatalf("a new database is at version %d, want %d", v, headVersion())
	}
	st.Close()

	again, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if v := again.userVersionOrFail(t); v != headVersion() {
		t.Fatalf("reopening moved the version to %d", v)
	}
}

func (s *SQLite) userVersionOrFail(t *testing.T) int {
	t.Helper()
	v, err := s.userVersion()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestADatabaseFromBeforeTheNumberIsStampedNotReplayed covers the old file: it has the
// shape the statements above declare and no version at all. Stamping the baseline is the
// whole step, and the additive path still has to have brought the tables forward, because
// the number arriving is not what makes the schema usable.
func TestADatabaseFromBeforeTheNumberIsStampedNotReplayed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// One table from one old build, and one row in it: enough that a replayed CREATE would
	// be a second copy of a schema, and enough that a migration that lost rows would show.
	if _, err := db.Exec(legacyJobsDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO jobs(id, cron, prompt, project_id, enabled, next_run, created_at)
		 VALUES('job_old', '0 9 * * *', 'standup', 'prj_a', 1, 100, 100)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("opening a database from before the version number: %v", err)
	}
	defer st.Close()
	if v := st.userVersionOrFail(t); v != headVersion() {
		t.Fatalf("version %d, want %d", v, headVersion())
	}
	job, err := st.GetJob(context.Background(), "job_old")
	if err != nil {
		t.Fatalf("the old row did not survive the stamp: %v", err)
	}
	if job.CatchUp != "" || job.MaxMissed != 0 {
		t.Fatalf("the columns the baseline adds came back filled in: %+v", job)
	}
	// The other table is not in the old file at all, so the statements above created it —
	// which is the half of the baseline that has to stay declarative.
	if !tableExists(t, path, "session_views") {
		t.Fatal("the baseline did not create the table the old database never had")
	}
}

// TestStepsRunInOrderAndOnceOnly is the reason the number exists: two steps are run oldest
// first on a database that has neither, and a step already recorded is not run again by the
// next build that opens the same file.
func TestStepsRunInOrderAndOnceOnly(t *testing.T) {
	path := dbPath(t)
	var ran []string
	mark := func(version int) migration {
		return migration{
			version: version,
			note:    fmt.Sprintf("marker %d", version),
			apply: func(_ *SQLite, tx *sql.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS marker (version INTEGER NOT NULL)`); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO marker(version) VALUES(?)`, version); err != nil {
					return err
				}
				ran = append(ran, fmt.Sprint(version))
				return nil
			},
		}
	}
	// Written in the order a changelog is written in, because a list that is not a
	// changelog is refused by pendingMigrations before any of it runs — see
	// TestTheChangelogCannotBeRenumbered.
	withSteps(t, mark(2), mark(3))

	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ran, ","); got != "2,3" {
		t.Fatalf("the steps ran in the order %q, oldest first was wanted", got)
	}
	if v := st.userVersionOrFail(t); v != 3 {
		t.Fatalf("version %d after both steps, want 3", v)
	}
	st.Close()

	if _, err := OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	if got := len(ran); got != 2 {
		t.Fatalf("a database already at version 3 ran %d steps on the way back in", got)
	}
}

// TestADatabaseFromANewerBuildIsRefused is the other side of the same promise: a file whose
// number is above every step known here was written by a build that knows something this one
// does not, and opening it additively is how the two take turns on one schema.
func TestADatabaseFromANewerBuildIsRefused(t *testing.T) {
	path := dbPath(t)
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	withSteps(t, migration{version: 2, note: "the only step this build knows"})

	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := OpenSQLite(path)
	if err == nil {
		again.Close()
		t.Fatal("a database at a version this build has no step for was opened anyway")
	}
	for _, want := range []string{"newer", "7", "2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
}

// TestAFailedStepLeavesNeitherEffectNorNumber holds the transaction together: a step that
// changes the schema and then fails must not be recorded, because the next open is what
// would have to run it — and a recorded failure is a step nobody will ever run again.
func TestAFailedStepLeavesNeitherEffectNorNumber(t *testing.T) {
	path := dbPath(t)
	boom := errors.New("the backfill found a row it cannot name")
	withSteps(t, migration{
		version: 2,
		note:    "the step that does not work out",
		apply: func(_ *SQLite, tx *sql.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE marker (version INTEGER NOT NULL)`); err != nil {
				return err
			}
			return boom
		},
	})

	st, err := OpenSQLite(path)
	if err != nil {
		if st != nil {
			st.Close()
		}
		if !errors.Is(err, boom) {
			t.Fatalf("the failure did not reach the caller as itself: %v", err)
		}
		// Both halves of the promise: the table it made is not there, and neither is the
		// number that would have said it was.
		if tableExists(t, path, "marker") {
			t.Fatal("the step's schema change survived its failure")
		}
		if v := rawVersion(t, path); v != schemaBaseline {
			t.Fatalf("the version is %d, want the %d it was before the step", v, schemaBaseline)
		}
		return
	}
	st.Close()
	t.Fatal("a step that failed opened the database anyway")
}

// TestTheChangelogCannotBeRenumbered is the guard against the one edit nobody notices: a
// step inserted with a number that is already in use, or out of order, is a step whose
// second half never runs. It fails at startup instead of failing a database.
func TestTheChangelogCannotBeRenumbered(t *testing.T) {
	named := func(v int, note string) migration { return migration{version: v, note: note} }
	for _, tc := range []struct {
		name  string
		steps []migration
		want  string
	}{
		{"a step at the baseline", []migration{named(schemaBaseline, "restates the baseline")}, "append-only"},
		{"a step out of order", []migration{named(4, "later"), named(3, "earlier")}, "append-only"},
		{"the same step twice", []migration{named(2, "once"), named(2, "again")}, "append-only"},
	} {
		if _, _, err := pendingMigrations(1, tc.steps); err == nil {
			t.Errorf("%s: the changelog was accepted", tc.name)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v does not say %q", tc.name, err, tc.want)
		}
	}
	// A list that is a changelog is not an error, and a database holding part of it is left
	// with exactly the steps above the number it carries.
	pending, latest, err := pendingMigrations(2, []migration{named(2, "second"), named(3, "third"), named(4, "fourth")})
	if err != nil {
		t.Fatal(err)
	}
	if latest != 4 {
		t.Fatalf("latest %d", latest)
	}
	var versions []int
	for _, m := range pending {
		versions = append(versions, m.version)
	}
	if got := fmt.Sprint(versions); got != "[3 4]" {
		t.Fatalf("pending %s, want [3 4]", got)
	}
}
