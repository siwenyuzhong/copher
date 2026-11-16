package store

import (
	"context"
	"database/sql"
	"errors"
	"math/rand"
	"time"

	"modernc.org/sqlite"
)

// SQLite allows one writer at a time, and with _txlock=immediate a BEGIN that meets a
// held write lock is refused rather than silently downgraded. The driver already sits
// on that refusal for busy_timeout (10 s) before returning it, so what reaches here is
// a lock that has been held for ten seconds — long enough that it is usually a real
// competitor (another copher process, a long checkpoint) rather than a burst, and a
// caller that gives up on the first one turns a busy database into a user-visible
// failure. beginWrite waits a bounded, jittered while longer instead.
//
// Only the BEGIN is retried. A transaction that fails halfway through is reported as
// it failed: replaying the caller's work would replay whichever statements had already
// run, which for an insert means a duplicate row and for an event append means a second
// copy of the same event.

// busyRetries and busyBudget bound the wait together, and both are needed because the
// driver's own timeout sits under every attempt: the count alone would allow a minute
// of waiting, and the budget alone would allow a hundred quick retries.
const (
	busyRetries = 5
	busyBudget  = 30 * time.Second
	// busyFirstWait is the pause before the first retry, doubling from there. Five
	// attempts get as far as 160 ms, which is long enough to space out competitors
	// and short enough that no single pause looks like a hang.
	busyFirstWait = 10 * time.Millisecond
)

// busyDriverTimeout is how long SQLite itself sits on a lock before handing the refusal
// to isBusy, and it is the reason busyBudget has to be checked against the next attempt
// rather than just the next pause: a retry can cost this much before it costs anything.
// OpenSQLite below builds its busy_timeout pragma from this same constant so the two
// cannot drift apart and the budget stops meaning what it says.
const busyDriverTimeout = 10 * time.Second

// isBusy reports the SQLite codes that mean "someone else holds the write lock".
// SQLITE_BUSY (5) is the database being locked by another connection or process;
// SQLITE_LOCKED (16) is a table locked within this connection, which a second
// transaction on the same *sql.DB can produce. Neither says anything is wrong with
// the statement, so both are worth waiting on.
func isBusy(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code() {
	case 5, 16:
		return true
	default:
		return false
	}
}

// beginWrite starts a write transaction, waiting out a lock another writer holds.
// Every call site that wrote s.db.BeginTx(ctx, nil) writes this instead and keeps its
// own defer tx.Rollback(): beginWrite only begins, it never runs a statement, commits,
// or rolls back.
func (s *SQLite) beginWrite(ctx context.Context) (*sql.Tx, error) {
	deadline := time.Now().Add(busyBudget)
	for attempt := 0; ; attempt++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err == nil {
			return tx, nil
		}
		wait, ok := busyWait(attempt, time.Now(), deadline, err)
		if !ok {
			return nil, err
		}
		// Jittered so two schedulers refused at the same instant do not come back at
		// the same instant and be refused together again. The spread is timing noise,
		// not a secret, so the deterministic source is the right one.
		wait += time.Duration(rand.Int63n(int64(wait)))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// busyWait is the whole retry decision, kept out of the loop so the bounds can be read
// and tested without holding a database lock for half a minute. attempt counts the
// retries already slept through.
func busyWait(attempt int, now, deadline time.Time, err error) (time.Duration, bool) {
	if !isBusy(err) || attempt >= busyRetries {
		return 0, false
	}
	wait := busyFirstWait << attempt
	// The attempt ahead is this pause plus another driver timeout, and an attempt that
	// would land past the deadline is not one the caller would rather wait for: this
	// one gives up on the error it already has.
	if !now.Add(wait + busyDriverTimeout).Before(deadline) {
		return 0, false
	}
	return wait, true
}
