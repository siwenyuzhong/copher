package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"copher/internal/core"
)

// put writes a session and one durable event per sequence in seqs.
func put(t *testing.T, st *SQLite, sess core.Session, seqs ...uint64) {
	t.Helper()
	if err := st.SaveSession(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	for _, seq := range seqs {
		if err := st.AppendEvent(context.Background(), sess.ID, core.Event{
			Seq: seq, Type: core.EvNotice, Time: sess.UpdatedAt, Data: map[string]any{"seq": seq},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func eventSeqs(t *testing.T, st *SQLite, sessionID string) []uint64 {
	t.Helper()
	evs, err := st.Events(context.Background(), sessionID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	for _, e := range evs {
		seqs = append(seqs, e.Seq)
	}
	return seqs
}

func session(t *testing.T, id, project, status string, updated time.Time) core.Session {
	t.Helper()
	return core.Session{
		ID: id, ProjectID: project, Location: "/tmp", Agent: "build", Model: "fa/a",
		Status: status, CreatedAt: updated, UpdatedAt: updated,
	}
}

// A reconnect replays the events after the sequence it last saw; the window is what
// makes that cheap, and the numbers below are the whole contract.
func TestPruneEventsKeepsTheNewestWindowPerSession(t *testing.T) {
	st := openTestStore(t)
	now := time.Now().UTC()
	put(t, st, session(t, "ses_long", "prj_a", core.StatusIdle, now), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	put(t, st, session(t, "ses_short", "prj_a", core.StatusIdle, now), 1, 2, 3)

	n, err := st.PruneEvents(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	// Only the long session is old enough to lose anything: five of its ten events.
	if n != 5 {
		t.Fatalf("pruned %d events, want 5", n)
	}
	if got := eventSeqs(t, st, "ses_long"); len(got) != 5 || got[0] != 6 || got[4] != 10 {
		t.Fatalf("long session kept %v, want 6..10", got)
	}
	if got := eventSeqs(t, st, "ses_short"); len(got) != 3 {
		t.Fatalf("short session kept %v, want its three events", got)
	}
	// The sequence a client reconnects with still refers to a row that exists.
	last, err := st.LastSeq(context.Background(), "ses_long")
	if err != nil {
		t.Fatal(err)
	}
	if last != 10 {
		t.Fatalf("LastSeq = %d, want 10", last)
	}
}

func TestPruneEventsWithNoWindowPrunesNothing(t *testing.T) {
	st := openTestStore(t)
	put(t, st, session(t, "ses_a", "prj_a", core.StatusIdle, time.Now().UTC()), 1, 2, 3)
	for _, keep := range []int{0, -1} {
		n, err := st.PruneEvents(context.Background(), keep)
		if err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("keep=%d pruned %d events, want none", keep, n)
		}
	}
	if got := eventSeqs(t, st, "ses_a"); len(got) != 3 {
		t.Fatalf("events after a no-op prune: %v", got)
	}
}

// A session that is mid-turn is not an idle one: its updated_at is old precisely
// because the turn is long, and deleting it would delete the work in progress.
func TestPruneSessionsDeletesIdleHistoryAndSparesWhatIsRunning(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	ancient := time.Now().UTC().Add(-30 * 24 * time.Hour)
	fresh := time.Now().UTC()

	put(t, st, session(t, "ses_stale", "prj_a", core.StatusIdle, ancient), 1, 2)
	put(t, st, session(t, "ses_running", "prj_a", core.StatusRunning, ancient), 1)
	put(t, st, session(t, "ses_waiting", "prj_a", core.StatusWaiting, ancient), 1)
	put(t, st, session(t, "ses_recent", "prj_a", core.StatusIdle, fresh), 1)
	put(t, st, session(t, "ses_other", "prj_b", core.StatusIdle, ancient), 1)
	if err := st.AppendEvent(ctx, "ses_stale", core.Event{
		Seq: 99, Type: core.EvMessageUpdated, Time: ancient,
		Data: core.Message{
			ID: "msg_1", SessionID: "ses_stale", Role: core.RoleUser,
			Parts:     []*core.Part{{ID: "prt_1", Type: core.PartText, Text: "hello"}},
			CreatedAt: ancient,
		},
	}); err != nil {
		t.Fatal(err)
	}

	n, err := st.PruneSessions(ctx, fresh.Add(-time.Hour), "prj_a")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned %d sessions, want only ses_stale", n)
	}
	if _, err := st.GetSession(ctx, "ses_stale"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale session survived: %v", err)
	}
	// The rows that hang off the deleted conversation go with it, or the log grows
	// in proportion to what retention was supposed to remove.
	if got := eventSeqs(t, st, "ses_stale"); len(got) != 0 {
		t.Fatalf("events survived their session: %v", got)
	}
	msgs, err := st.Messages(ctx, "ses_stale")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("messages survived their session: %d", len(msgs))
	}
	for _, keep := range []string{"ses_running", "ses_waiting", "ses_recent", "ses_other"} {
		if _, err := st.GetSession(ctx, keep); err != nil {
			t.Fatalf("%s should have survived: %v", keep, err)
		}
	}
}

// An empty project means "every project this database holds", which is what a
// single-tenant installation wants; naming one must not sweep the neighbour.
func TestPruneSessionsWithoutAProjectCoversThemAll(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	ancient := time.Now().UTC().Add(-30 * 24 * time.Hour)
	put(t, st, session(t, "ses_a", "prj_a", core.StatusIdle, ancient), 1)
	put(t, st, session(t, "ses_b", "prj_b", core.StatusIdle, ancient), 1)

	n, err := st.PruneSessions(ctx, time.Now().UTC().Add(-time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("pruned %d sessions, want both projects", n)
	}
}
