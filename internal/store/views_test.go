package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"copher/internal/core"
)

func on(v bool) *bool { return &v }

func seedSession(t *testing.T, st *SQLite, sid, project string) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateSession(context.Background(), core.Session{
		ID: sid, ProjectID: project, Location: "/tmp/" + project, Title: sid,
		Agent: "build", Status: core.StatusIdle, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSetSessionViewKeepsTheFlagNobodyMentioned(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seedSession(t, st, "ses_a", "prj_a")

	if v, err := st.SetSessionView(ctx, "ses_a", on(true), nil); err != nil || !v.Pinned {
		t.Fatalf("pinning = %+v, %v", v, err)
	}
	// Archiving afterwards must not silently drop the pin: the second write said
	// nothing about pinning, and a nil pointer means "as it was".
	v, err := st.SetSessionView(ctx, "ses_a", nil, on(true))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Pinned || !v.Archived {
		t.Fatalf("the second write clobbered the first: %+v", v)
	}
	list, err := st.ListSessionViews(ctx, "prj_a")
	if err != nil || len(list) != 1 {
		t.Fatalf("want one mark, got %+v, %v", list, err)
	}
	if !list[0].Pinned || !list[0].Archived || list[0].SessionID != "ses_a" {
		t.Fatalf("read back: %+v", list[0])
	}
	if list[0].UpdatedAt.IsZero() {
		t.Fatal("a mark without a timestamp cannot be ordered")
	}
	// Turning a flag off is an ordinary write, not a delete of the row.
	off, err := st.SetSessionView(ctx, "ses_a", nil, on(false))
	if err != nil || off.Archived || !off.Pinned {
		t.Fatalf("unarchiving = %+v, %v", off, err)
	}
}

func TestSetSessionViewRefusesAGhost(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if _, err := st.SetSessionView(ctx, "ses_gone", on(true), nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("marking a session that was never stored = %v, want ErrNotFound", err)
	}
	// Nothing was left behind for the reader to trip over either.
	list, err := st.ListSessionViews(ctx, "")
	if err != nil || len(list) != 0 {
		t.Fatalf("the refused write left %+v, %v", list, err)
	}
}

func TestDeletingASessionTakesItsMarks(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seedSession(t, st, "ses_a", "prj_a")
	seedSession(t, st, "ses_b", "prj_a")
	if _, err := st.SetSessionView(ctx, "ses_a", on(true), on(true)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetSessionView(ctx, "ses_b", on(true), nil); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession(ctx, "ses_a"); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListSessionViews(ctx, "prj_a")
	if err != nil || len(list) != 1 || list[0].SessionID != "ses_b" {
		t.Fatalf("after the delete: %+v, %v", list, err)
	}
	// The row itself is gone, not merely hidden: a session id re-used later must
	// not inherit somebody else's archive.
	var left int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_views WHERE session_id='ses_a'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatal("the deleted mark is still in the table")
	}
}

func TestListSessionViewsIsScopedByTenant(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	seedSession(t, st, "ses_a", "prj_a")
	seedSession(t, st, "ses_b", "prj_b")
	if _, err := st.SetSessionView(ctx, "ses_a", on(true), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetSessionView(ctx, "ses_b", nil, on(true)); err != nil {
		t.Fatal(err)
	}
	mine, err := st.ListSessionViews(ctx, "prj_a")
	if err != nil || len(mine) != 1 || mine[0].SessionID != "ses_a" {
		t.Fatalf("one tenant sees %+v, %v", mine, err)
	}
	all, err := st.ListSessionViews(ctx, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("every tenant = %+v, %v", all, err)
	}
}
