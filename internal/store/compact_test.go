package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// TestCompactShrinksFile proves why the button exists: DELETE alone leaves the
// file the same size because the freed pages stay in the freelist, and VACUUM
// is what actually returns them to the file system.
func TestCompactShrinksFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	// One session with enough event payload bytes to make the free space visible.
	sess := core.Session{
		ID: "ses_compact", ProjectID: "prj_test", Location: "/tmp", Title: "compact",
		Agent: "build", Model: "fake/echo", Status: core.StatusIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	blob := strings.Repeat("x", 8*1024)
	for i := 1; i <= 200; i++ {
		msg := core.Message{
			ID: "msg_" + string(rune(i)), SessionID: sess.ID, Role: core.RoleUser,
			Parts:     []*core.Part{{ID: "prt", Type: core.PartText, Text: blob, State: core.StateDone}},
			CreatedAt: now,
		}
		if err := st.AppendEvent(ctx, sess.ID, core.Event{
			Seq: uint64(i), Type: core.EvMessageUpdated, Time: now, Data: msg,
		}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// DELETE every event; file size stays put because auto_vacuum is off.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM events`); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if afterDelete.Size() < before.Size() {
		t.Fatalf("DELETE shrank the file from %d to %d without VACUUM", before.Size(), afterDelete.Size())
	}

	stats, err := st.Compact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The freed byte count is what the settings page shows next to the button:
	// it must actually reflect the pages the rebuild gave back.
	if stats.Freed <= 0 {
		t.Fatalf("Compact reported no freed space: %+v", stats)
	}
	afterVacuum, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if afterVacuum.Size() >= afterDelete.Size() {
		t.Fatalf("Compact did not shrink the file: %d -> %d", afterDelete.Size(), afterVacuum.Size())
	}
}
