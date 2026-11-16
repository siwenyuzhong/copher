package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"copher/internal/core"
)

// openLocked opens the same file as a second, independent handle whose driver gives up
// on a lock after busyMs instead of sitting on it for the ten seconds the product asks
// for. Without that, testing the wait below would mean sleeping in the test.
func openLocked(t *testing.T, path string, busyMs int) *SQLite {
	t.Helper()
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(" + strconv.Itoa(busyMs) + ")" +
		"&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	return &SQLite{db: db}
}

// refusedLock is the error a begin returns while another handle holds the write lock,
// taken from the driver itself because *sqlite.Error cannot be constructed here.
func refusedLock(t *testing.T) error {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "refused.db")
	st := openLocked(t, path, 1)
	if err := st.migrate(); err != nil {
		t.Fatal(err)
	}
	tx, err := st.beginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other := openLocked(t, path, 1)
	_, err = other.db.BeginTx(ctx, nil) // bypassing the retry on purpose
	_ = tx.Rollback()
	if err == nil {
		t.Fatal("a second write transaction was allowed while the first held the lock")
	}
	return err
}

// TestABusyWriteWaitsForTheOtherWriter is the reason beginWrite exists: the other
// handle holds the write lock for a moment, and the delete that meets it succeeds
// quietly instead of surfacing "database is locked" to whoever asked for it.
func TestABusyWriteWaitsForTheOtherWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "busy.db")
	seed := openLocked(t, path, 1)
	if err := seed.migrate(); err != nil {
		t.Fatal(err)
	}
	sess := core.Session{ID: "ses_busy", ProjectID: "prj_a", Status: "open", UpdatedAt: time.Now().UTC()}
	if err := seed.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}

	st := openLocked(t, path, 1)
	holder := openLocked(t, path, 1)
	tx, err := holder.beginWrite(ctx)
	if err != nil {
		t.Fatalf("taking the write lock: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET status='held' WHERE id='ses_busy'`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("writing under the lock: %v", err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(150 * time.Millisecond)
		_ = tx.Commit()
	}()
	t.Cleanup(func() { <-released })

	began := time.Now()
	if err := st.DeleteSession(ctx, "ses_busy"); err != nil {
		t.Fatalf("the delete gave up on a busy database instead of waiting it out: %v", err)
	}
	elapsed := time.Since(began)
	if elapsed < 100*time.Millisecond {
		t.Fatalf("the delete finished in %v, so it cannot have waited for the other writer", elapsed)
	}
	if _, err := st.GetSession(ctx, "ses_busy"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the retried delete did not happen: %v", err)
	}
	if _, err := seed.GetSession(ctx, "ses_busy"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the delete was undone by the other handle: %v", err)
	}
}

// TestOnlyALockIsWorthWaitingOn locks the classification the retry keys off. The failures
// that are not a lock must fall through immediately, because waiting on them turns an
// instant answer into a slow wrong one.
func TestOnlyALockIsWorthWaitingOn(t *testing.T) {
	ctx := context.Background()
	if err := refusedLock(t); !isBusy(err) {
		t.Fatalf("a held write lock came back as %v, which isBusy does not recognise", err)
	}

	path := filepath.Join(t.TempDir(), "classify.db")
	st := openLocked(t, path, 1)
	if err := st.migrate(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO no_such_table(x) VALUES(1)`); err == nil {
		t.Fatal("the statement against a missing table unexpectedly succeeded")
	} else if isBusy(err) {
		t.Fatalf("a missing table was classified as a lock: %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.db.BeginTx(cancelled, nil); err == nil {
		t.Fatal("a begin on a cancelled context unexpectedly succeeded")
	} else if isBusy(err) {
		t.Fatalf("a cancelled context was classified as a lock: %v", err)
	}
}

// TestTheRetryScheduleIsBounded reads the bounds without holding a lock for half a
// minute: the waits double from a small first pause, stop at the retry count, and stop
// at the deadline once the driver's own hold on the lock is counted against it.
func TestTheRetryScheduleIsBounded(t *testing.T) {
	busy := refusedLock(t)
	now := time.Now()
	long := now.Add(busyBudget)

	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond,
		80 * time.Millisecond, 160 * time.Millisecond}
	for attempt, expect := range want {
		wait, ok := busyWait(attempt, now, long, busy)
		if !ok {
			t.Fatalf("retry %d was refused a wait", attempt)
		}
		if wait != expect {
			t.Fatalf("retry %d waits %v, want %v", attempt, wait, expect)
		}
	}
	if _, ok := busyWait(busyRetries, now, long, busy); ok {
		t.Fatalf("attempt %d should have given up", busyRetries)
	}
	// The pause is the small part of a retry: the driver then sits on the lock for
	// its own timeout, so an attempt that would land past the deadline once that is
	// counted is refused even when the sleep itself is 10 ms.
	if _, ok := busyWait(0, now, now.Add(5*time.Second), busy); ok {
		t.Fatal("a retry that would overshoot the deadline should give up")
	}
	if _, ok := busyWait(0, now, now.Add(busyDriverTimeout+time.Second), busy); !ok {
		t.Fatal("a retry that fits inside the deadline should be allowed")
	}
	if _, ok := busyWait(0, now, long, errors.New("no such table")); ok {
		t.Fatal("a failure that is not a lock should not be retried at all")
	}
}
