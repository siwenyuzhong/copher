package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
)

// Events from outside, and what became of them: the row is written at intake and
// moved at the outcome, so the pair of tests below is really one question — does
// a record survive being updated, and can a reader find it again.

func newTrigger(id, source, thread string, at time.Time) core.Trigger {
	// created_at holds whole seconds, so a comparison has to start at that
	// granularity — the same rounding job.New does for its schedule times.
	return core.Trigger{
		ID: id, Source: source, Thread: thread, Text: "build failed on main",
		Status: core.TriggerReceived, CreatedAt: at.UTC().Truncate(time.Second),
	}
}

func TestSaveTriggerRoundTripAndUpsert(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	at := time.Now().UTC()

	tr := newTrigger("trg_1", "ci", "build-7", at)
	tr.Meta = map[string]string{"repo": "copher", "sha": "abc123"}
	if err := st.SaveTrigger(ctx, tr); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want the one event back, got %d", len(list))
	}
	got := list[0]
	if got.Text != tr.Text || got.Thread != "build-7" || got.Status != core.TriggerReceived ||
		!got.CreatedAt.Equal(tr.CreatedAt) {
		t.Fatalf("round trip lost something: %+v", got)
	}
	if got.Meta["repo"] != "copher" || got.Meta["sha"] != "abc123" {
		t.Fatalf("meta did not survive: %+v", got.Meta)
	}

	// The outcome pass writes the same id: status, reason and session move, and
	// the event itself — the text a stranger posted — stays exactly as received.
	tr.Status = core.TriggerActed
	tr.SessionID = "ses_1"
	tr.Reason = "构建失败，值得查"
	tr.Text = "someone tried to rewrite the event"
	if err := st.SaveTrigger(ctx, tr); err != nil {
		t.Fatal(err)
	}
	list, err = st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("an upsert added a row: %d", len(list))
	}
	got = list[0]
	if got.Status != core.TriggerActed || got.SessionID != "ses_1" || got.Reason == "" {
		t.Fatalf("the update did not land: %+v", got)
	}
	if got.Text != "build failed on main" {
		t.Fatalf("the event text moved on an outcome write: %q", got.Text)
	}
}

func TestListTriggersFiltersAndOrders(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)
	seed := []core.Trigger{
		newTrigger("trg_ci_old", "ci", "", base.Add(-2*time.Hour)),
		newTrigger("trg_alert", "alert", "", base.Add(-time.Hour)),
		newTrigger("trg_ci_new", "ci", "", base),
	}
	for _, tr := range seed {
		if err := st.SaveTrigger(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}

	mine, err := st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 2 || mine[0].ID != "trg_ci_new" || mine[1].ID != "trg_ci_old" {
		t.Fatalf("want one source's events newest first, got %+v", mine)
	}
	all, err := st.ListTriggers(ctx, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].ID != "trg_ci_new" || all[2].ID != "trg_ci_old" {
		t.Fatalf("the empty source lists every lane newest first: %+v", all)
	}
	// The limit is what keeps a flood of events from becoming a flood of rows in
	// one response; the newest are the ones an operator is asking about.
	page, err := st.ListTriggers(ctx, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || page[0].ID != "trg_ci_new" {
		t.Fatalf("limit=1 should be the newest one: %+v", page)
	}
}

func TestLatestTriggerSessionOnlyKnowsActedDeliveries(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second)

	seed := []core.Trigger{
		// acted, older: the fallback answer.
		{ID: "trg_a1", Source: "ci", Thread: "build-7", Text: "x",
			Status: core.TriggerActed, SessionID: "ses_old", CreatedAt: base.Add(-2 * time.Hour)},
		// acted, newest: the answer.
		{ID: "trg_a2", Source: "ci", Thread: "build-7", Text: "x",
			Status: core.TriggerActed, SessionID: "ses_new", CreatedAt: base.Add(-time.Hour)},
		// acted with no session: there was no delivery to reuse.
		{ID: "trg_a3", Source: "ci", Thread: "build-7", Text: "x",
			Status: core.TriggerActed, CreatedAt: base},
		// ignored with a session id that should never be sticky.
		{ID: "trg_i1", Source: "ci", Thread: "build-7", Text: "x",
			Status: core.TriggerIgnored, SessionID: "ses_nope", CreatedAt: base.Add(time.Minute)},
		// same source, other thread: the group must not cross.
		{ID: "trg_t2", Source: "ci", Thread: "build-8", Text: "x",
			Status: core.TriggerActed, SessionID: "ses_other", CreatedAt: base.Add(time.Minute)},
	}
	for _, tr := range seed {
		if err := st.SaveTrigger(ctx, tr); err != nil {
			t.Fatal(err)
		}
	}

	sid, err := st.LatestTriggerSession(ctx, "ci", "build-7")
	if err != nil {
		t.Fatal(err)
	}
	if sid != "ses_new" {
		t.Fatalf("want the newest acted delivery, got %q", sid)
	}
	// An unknown thread — or an unknown source — is the empty string, not an
	// error: the first event on a lane is not a missing record.
	if sid, err := st.LatestTriggerSession(ctx, "ci", "build-99"); err != nil || sid != "" {
		t.Fatalf("unknown thread = %q, %v", sid, err)
	}
	if sid, err := st.LatestTriggerSession(ctx, "nope", ""); err != nil || sid != "" {
		t.Fatalf("unknown source = %q, %v", sid, err)
	}
	// The other thread's session belongs to the other thread.
	if sid, err := st.LatestTriggerSession(ctx, "ci", "build-8"); err != nil || sid != "ses_other" {
		t.Fatalf("build-8 = %q, %v", sid, err)
	}
}

func TestSaveTriggerRefusesAnIncompleteRow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	if err := st.SaveTrigger(ctx, core.Trigger{Source: "ci", Text: "x"}); err == nil {
		t.Fatal("an event without an id stored anyway")
	}
	if err := st.SaveTrigger(ctx, core.Trigger{ID: "trg_x", Text: "x"}); err == nil {
		t.Fatal("an event without a source stored anyway")
	}
}

// The dedup key is a promise from the sender, and the storage is what makes it one:
// the tests below are the two halves — a repeated key is the row that already stands,
// even when the postings raced each other — and no key at all is the ordinary case
// that must never be constrained by an index meant for the other one.

func TestADedupKeyIsAnsweredWithTheRowThatStands(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	first := newTrigger("trg_1", "ci", "build-7", time.Now().UTC())
	first.Dedup = "delivery-99"
	got, existed, err := st.InsertTriggerIfAbsent(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if existed || got.ID != "trg_1" {
		t.Fatalf("the first posting reported existed=%v id=%q", existed, got.ID)
	}

	// The retry: another id, the same key the sender names.
	again := newTrigger("trg_2", "ci", "build-7", time.Now().UTC())
	again.Dedup = "delivery-99"
	got, existed, err = st.InsertTriggerIfAbsent(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	if !existed || got.ID != "trg_1" {
		t.Fatalf("the retry = id %q existed=%v, want the first row", got.ID, existed)
	}
	list, err := st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("the retry wrote a second row: %d rows", len(list))
	}

	// A different source may use the same key: what is unique is the sender's event,
	// and two senders that both call theirs "1" are two events.
	other := newTrigger("trg_3", "alert", "node-3", time.Now().UTC())
	other.Dedup = "delivery-99"
	if _, existed, err := st.InsertTriggerIfAbsent(ctx, other); err != nil || existed {
		t.Fatalf("a second source with the same key: existed=%v err=%v, want a new event", existed, err)
	}
}

func TestPostingsOfOneEventRacingStillMakeOneRow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	const postings = 8
	var wg sync.WaitGroup
	wrote := make([]bool, postings)
	for i := 0; i < postings; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tr := newTrigger(fmt.Sprintf("trg_%d", i), "ci", "build-7", time.Now().UTC())
			tr.Dedup = "the-same-event"
			_, existed, err := st.InsertTriggerIfAbsent(ctx, tr)
			if err != nil {
				t.Errorf("posting %d: %v", i, err)
				return
			}
			wrote[i] = !existed
		}(i)
	}
	wg.Wait()

	// The count is the assertion: a store that checked for the row and then wrote it
	// would let several of these through, and each one that got through is a session
	// the sender was promised would not exist.
	var fresh int
	for _, w := range wrote {
		if w {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("%d postings wrote a new row, want exactly 1", fresh)
	}
	list, err := st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("%d rows for one event", len(list))
	}
}

func TestAnEventWithNoKeyIsNeverHeldBackByOne(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// The ordinary webhook, which says nothing about identity: every posting is a
	// new event, and the partial index must not touch it. A unique index over an
	// empty key would make this second insert the failure.
	for i := 0; i < 3; i++ {
		tr := newTrigger(fmt.Sprintf("trg_%d", i), "ci", "", time.Now().UTC())
		if _, existed, err := st.InsertTriggerIfAbsent(ctx, tr); err != nil || existed {
			t.Fatalf("posting %d with no key: existed=%v err=%v", i, existed, err)
		}
	}
	list, err := st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("%d rows, want the three postings", len(list))
	}
	// The round trip carries the key out again for a reader that looks.
	keyed := newTrigger("trg_keyed", "ci", "", time.Now().UTC())
	keyed.Dedup = "d-1"
	if _, _, err := st.InsertTriggerIfAbsent(ctx, keyed); err != nil {
		t.Fatal(err)
	}
	one, err := st.ListTriggers(ctx, "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, tr := range one {
		if tr.ID == "trg_keyed" {
			found = tr.Dedup == "d-1"
		}
	}
	if !found {
		t.Fatal("the dedup key did not survive the round trip")
	}
}

// legacyTriggersDDL is the table as the build before the dedup key created it. Every
// database on disk has exactly this shape, and the step that adds the column has to
// leave the rows in it usable rather than caught by an index they were never written
// against.
const legacyTriggersDDL = `CREATE TABLE triggers (
	id         TEXT PRIMARY KEY,
	source     TEXT NOT NULL,
	thread     TEXT NOT NULL DEFAULT '',
	text       TEXT NOT NULL,
	meta       TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL,
	reason     TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0
)`

func TestTheDedupStepLeavesTheRowsThatCameBeforeIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacyTriggersDDL); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := db.Exec(
			`INSERT INTO triggers(id, source, text, status, created_at) VALUES(?,?,?,?,?)`,
			fmt.Sprintf("trg_old_%d", i), "ci", "build failed", "acted", 100+i); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("opening a database from before the dedup key: %v", err)
	}
	defer st.Close()

	list, err := st.ListTriggers(context.Background(), "ci", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("%d rows survived the step, want 3", len(list))
	}
	for _, tr := range list {
		if !strings.HasPrefix(tr.ID, "trg_old_") {
			t.Fatalf("an old row came back as %q", tr.ID)
		}
		if tr.Dedup != "" {
			t.Fatalf("%s: a row nobody keyed came back keyed %q", tr.ID, tr.Dedup)
		}
	}

	// The promise to those rows in the form that would break them: two more events
	// with no key, which the index must let through, and a duplicate of a key that
	// is there, which it must not.
	for i := 0; i < 2; i++ {
		tr := newTrigger(fmt.Sprintf("trg_new_%d", i), "ci", "", time.Now().UTC())
		if _, existed, err := st.InsertTriggerIfAbsent(context.Background(), tr); err != nil || existed {
			t.Fatalf("unkeyed insert after the step: existed=%v err=%v", existed, err)
		}
	}
	keyed := newTrigger("trg_keyed", "ci", "", time.Now().UTC())
	keyed.Dedup = "d-1"
	if _, _, err := st.InsertTriggerIfAbsent(context.Background(), keyed); err != nil {
		t.Fatal(err)
	}
	again := newTrigger("trg_keyed_2", "ci", "", time.Now().UTC())
	again.Dedup = "d-1"
	if got, existed, err := st.InsertTriggerIfAbsent(context.Background(), again); err != nil || !existed || got.ID != "trg_keyed" {
		t.Fatalf("a duplicate of a keyed row after the step: %+v existed=%v err=%v", got, existed, err)
	}
}
