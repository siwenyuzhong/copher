package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"copher/internal/core"
)

func task(id, session string, pos int, subject string) core.Task {
	now := time.Now().UTC()
	return core.Task{
		ID: id, SessionID: session, Subject: subject,
		Status: core.TaskPending, Position: pos, CreatedAt: now, UpdatedAt: now,
	}
}

func TestSaveTaskUpsertsAndLists(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Three inserts that all claim position 7 are what one parallel tool batch
	// produces: the store assigns the position, so they still land in order.
	for _, want := range []struct{ id, subject string }{
		{"tsk_c", "third"}, {"tsk_a", "first"}, {"tsk_b", "second"},
	} {
		if err := st.SaveTask(ctx, task(want.id, "ses_1", 7, want.subject)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveTask(ctx, task("tsk_x", "ses_2", 1, "other session")); err != nil {
		t.Fatal(err)
	}

	got, err := st.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("list = %+v", got)
	}
	for i, want := range []string{"tsk_c", "tsk_a", "tsk_b"} {
		if got[i].ID != want || got[i].Position != i+1 {
			t.Fatalf("row %d = %+v, want %s at position %d", i, got[i], want, i+1)
		}
	}

	before := got[2].CreatedAt
	update := got[2]
	update.Status = core.TaskDone
	update.Subject = "second, revised"
	update.Position = 99
	update.CreatedAt = update.CreatedAt.Add(time.Hour) // must not be rewritten
	if err := st.SaveTask(ctx, update); err != nil {
		t.Fatal(err)
	}
	got, err = st.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("an update must not add a row: %+v", got)
	}
	if got[2].ID != "tsk_b" || got[2].Position != 3 {
		t.Fatalf("an update moved the row: %+v", got)
	}
	if got[2].Status != core.TaskDone || got[2].Subject != "second, revised" {
		t.Fatalf("update did not land: %+v", got[2])
	}
	if !got[2].CreatedAt.Equal(before) {
		t.Fatalf("created_at drifted: %v then %v", before, got[2].CreatedAt)
	}
	if got[2].UpdatedAt.Before(before) {
		t.Fatal("updated_at went backwards")
	}

	other, err := st.ListTasks(ctx, "ses_2")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 1 || other[0].ID != "tsk_x" {
		t.Fatalf("sessions share a list: %+v", other)
	}

	empty, err := st.ListTasks(ctx, "ses_none")
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("unknown session = %+v", empty)
	}
}

func TestSaveTaskNeedsIdentity(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveTask(ctx, task("", "ses_1", 1, "no id")); err == nil {
		t.Fatal("a task without an id must not be stored")
	}
	if err := st.SaveTask(ctx, task("tsk_1", "", 1, "no session")); err == nil {
		t.Fatal("a task without a session must not be stored")
	}
}

func TestTaskBlockersRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	withNone := task("tsk_a", "ses_1", 1, "no blockers")
	if err := st.SaveTask(ctx, withNone); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	// A step that never had blockers comes back with none, not with an empty
	// list that every caller would have to length-check.
	if len(got[0].BlockedBy) != 0 {
		t.Fatalf("blockers = %v, want none", got[0].BlockedBy)
	}

	waiting := task("tsk_b", "ses_1", 2, "waits")
	waiting.BlockedBy = []string{"tsk_a", "tsk_c"}
	if err := st.SaveTask(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	got, err = st.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got[1].BlockedBy) != 2 || got[1].BlockedBy[0] != "tsk_a" || got[1].BlockedBy[1] != "tsk_c" {
		t.Fatalf("blockers did not survive in order: %v", got[1].BlockedBy)
	}

	// Clearing a dependency is an edit like any other: leaving the old list in the
	// row would keep a finished step waiting on something it no longer cares about.
	cleared := got[1]
	cleared.BlockedBy = nil
	if err := st.SaveTask(ctx, cleared); err != nil {
		t.Fatal(err)
	}
	got, err = st.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got[1].BlockedBy) != 0 {
		t.Fatalf("an update kept the old blockers: %v", got[1].BlockedBy)
	}
}

// legacyTasksDDL is the tasks table as the build before dependencies created it.
// Every database written before then has exactly this shape on disk, and CREATE
// TABLE IF NOT EXISTS leaves it that way — which is what ensureColumn exists for.
const legacyTasksDDL = `CREATE TABLE tasks (
	id          TEXT PRIMARY KEY,
	session_id  TEXT NOT NULL,
	subject     TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	status      TEXT NOT NULL DEFAULT 'pending',
	position    INTEGER NOT NULL DEFAULT 0,
	created_at  INTEGER NOT NULL DEFAULT 0,
	updated_at  INTEGER NOT NULL DEFAULT 0
)`

func TestAnOldTasksTableGainsTheBlockerColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacyTasksDDL); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().UnixNano()
	if _, err := db.Exec(
		`INSERT INTO tasks(id, session_id, subject, status, position, created_at, updated_at)
		 VALUES('tsk_old', 'ses_1', 'written before blockers', 'done', 1, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("opening a database whose tasks table predates the blocker column: %v", err)
	}
	old, err := st.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	// The added column defaults to the empty list, which is the truth about a step
	// saved before anything could wait: it waited on nothing.
	if len(old) != 1 || old[0].Status != core.TaskDone || len(old[0].BlockedBy) != 0 {
		t.Fatalf("the legacy row came back changed: %+v", old)
	}

	fresh := task("tsk_new", "ses_1", 2, "waits on the old one")
	fresh.BlockedBy = []string{"tsk_old"}
	if err := st.SaveTask(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// migrate runs on every open, and ALTER TABLE cannot be re-run: the second open
	// is what proves the check, not the first.
	again, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopening the upgraded database: %v", err)
	}
	defer again.Close()
	got, err := again.ListTasks(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got[1].BlockedBy) != 1 || got[1].BlockedBy[0] != "tsk_old" {
		t.Fatalf("a second migrate lost the dependency: %+v", got)
	}
}
