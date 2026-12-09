package session

import (
	"context"
	"time"

	"copher/internal/core"
)

// reapBudget bounds one sweep: it reads every open record and loads each one it
// is going to reconcile, so the cost grows with the number of zombies a crash
// left behind rather than with the number of sessions a person has.
const reapBudget = 10 * time.Minute

// ReapZombies closes the turns a dead process left open, and returns how many it
// reclaimed.
//
// reconcileTurn already knows how to close a turn nobody will finish, but it runs
// on load — and a child spawned for a delegation is never loaded again: it is out
// of the sidebar on purpose (see Store.ListSessions) and nothing points at it once
// its parent's turn ended. So a process that dies mid-turn leaves those children
// saying "running" forever: a spinner no client can dismiss, in a record that
// claims work is still happening. On a runaway delegation tree that is thousands
// of records, all of them lying.
//
// The liveness test is the same one the loader uses (ownerLive): a claim held by
// another process that is still running and still heartbeating belongs to a run in
// flight and is left alone. Everything else is claimed by this process — which
// stops any later loader from reading the same record as someone else's abandoned
// turn — and reconciled through the ordinary path.
//
// It runs at startup, before the server answers, so a session is honest from the
// first request that can observe it.
func (m *Manager) ReapZombies(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, reapBudget)
	defer cancel()

	open, err := m.store.ListOpenSessions(ctx, 0)
	if err != nil {
		return 0, err
	}
	if len(open) == 0 {
		return 0, nil
	}

	reaped := 0
	for _, meta := range open {
		if ctx.Err() != nil {
			break
		}
		if meta.Status != core.StatusRunning && meta.Status != core.StatusWaiting {
			continue
		}
		// A run still in flight belongs to its owner: closing it here would stamp
		// InterruptedNote over work that is about to finish.
		if m.foreignOwner(meta) {
			continue
		}
		// Load runs reconcileAfterLoad, which closes the open turn and restores the
		// queue. A record that vanished between the listing and here is not an
		// error worth stopping the sweep for.
		if _, err := m.Get(ctx, meta.ID); err != nil {
			if m.log != nil {
				m.log.Warn("zombie session could not be reclaimed", "session", meta.ID, "err", err)
			}
			continue
		}
		reaped++
	}
	if reaped > 0 && m.log != nil {
		m.log.Info("reclaimed turns a dead process left open", "sessions", reaped)
	}
	return reaped, nil
}
