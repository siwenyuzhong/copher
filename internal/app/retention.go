package app

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Retention is what one pass of the policy removed.
type Retention struct {
	Events    int           `json:"events"`
	Sessions  int           `json:"sessions"`
	Refs      int           `json:"refs"`
	BlobFiles int           `json:"blobFiles"`
	BlobBytes int64         `json:"blobBytes"`
	Started   time.Time     `json:"started"`
	Elapsed   time.Duration `json:"elapsed"`
	Disabled  bool          `json:"disabled"`
}

// Prune runs the retention policy once and reports what it removed.
//
// The parts are independent by design: dropping the replay window of an old
// conversation, deleting a conversation that has already been idle for months, aging
// out a snapshot no one went back to, and freeing a spill file nobody will ask for
// again are different decisions with different defaults, and an operator who wants one
// does not have to accept the others. A part that fails does not stop the rest; every
// failure is reported.
func (a *App) Prune(ctx context.Context) (Retention, error) {
	r := Retention{Started: time.Now()}
	p := a.Cfg.Retention
	if !p.Enabled {
		r.Disabled = true
		return r, nil
	}
	var errs []error
	n, err := a.Store.PruneEvents(ctx, p.Events)
	if err != nil {
		errs = append(errs, fmt.Errorf("retention events: %w", err))
	} else {
		r.Events = n
	}
	if p.Sessions > 0 {
		n, err := a.Store.PruneSessions(ctx, r.Started.Add(-p.Sessions), a.Cfg.Project)
		if err != nil {
			errs = append(errs, fmt.Errorf("retention sessions: %w", err))
		} else {
			r.Sessions = n
			if a.Ambient != nil {
				a.Ambient.Reconcile()
			}
		}
	}
	// The refs live in whichever repository this workspace happens to be, so a directory
	// that is not one has none: nothing to remove and no reason to say so.
	if a.VCS.Available() && p.RefsAge > 0 {
		n, err := a.VCS.PruneSnapshots(ctx, p.RefsKeep, p.RefsAge, r.Started)
		if err != nil {
			errs = append(errs, fmt.Errorf("retention refs: %w", err))
		}
		// Reported even when the pass failed: refs are removed one at a time, so a ref
		// that came back deleted is deleted, and a report that hid it would have the next
		// pass looking like the first.
		r.Refs = n
	}
	if a.Blobs != nil && p.Blobs > 0 {
		files, bytes, err := a.Blobs.Prune(p.Blobs, r.Started)
		if err != nil {
			errs = append(errs, fmt.Errorf("retention blobs: %w", err))
		} else {
			r.BlobFiles, r.BlobBytes = files, bytes
		}
	}
	r.Elapsed = time.Since(r.Started)
	if len(errs) > 0 {
		a.Log.Error("retention pass failed", "err", errors.Join(errs...),
			"events", r.Events, "sessions", r.Sessions, "refs", r.Refs)
	}
	return r, errors.Join(errs...)
}

// StartRetention applies the policy on the configured tick. It belongs to a long-lived
// process for the same reason the schedule does: a one-shot prompt that pruned on the
// way out would delete somebody else's history to finish its own question.
//
// The first pass runs after one interval rather than at startup, so a process that
// exists to answer one thing never touches the store behind anyone's back. Each pass
// is reported: the point of a retention policy is that it eventually does something,
// and silence is indistinguishable from a policy that found nothing.
//
// The goroutine is the App's to stop, not the caller context's: the TUI starts it with
// context.Background() and would otherwise leave it ticking at a store Close has
// already closed. See stopRetention.
func (a *App) StartRetention(ctx context.Context) {
	if !a.Cfg.Retention.Enabled {
		a.Log.Info("retention: switched off in config, nothing will be pruned")
		return
	}
	tick := a.Cfg.Retention.Tick
	if tick <= 0 {
		tick = 6 * time.Hour
	}
	ctx, cancel := context.WithCancel(ctx)
	a.retentionMu.Lock()
	a.retentionCancel = cancel
	a.retentionMu.Unlock()
	a.retentionWG.Add(1)
	go func() {
		defer a.retentionWG.Done()
		runRetention(ctx, tick, a.prunePass)
	}()
}

// runRetention is the schedule on its own: wait an interval, hand a pass the context
// passContext builds, stop when asked. The pass is a parameter because what this
// function promises is about the context handed *out* — detached from the shutdown
// that may arrive during it, bounded within it — and a promise about an argument is
// only checkable by catching it where it lands.
func runRetention(ctx context.Context, tick time.Duration, pass func(context.Context)) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if ctx.Err() != nil {
				// Both were ready and the answer was the shutdown: do not open a pass
				// that has already been stopped asking for.
				return
			}
			// A pass carries a deadline of its own rather than the shutdown's. Handing
			// it the caller's context would abort it mid-DELETE and log a failure only a
			// shutdown caused; giving it no deadline at all would let one wedged
			// statement hold the process open. Prune runs its parts independently,
			// so a pass that dies at the deadline has simply done less than it meant to,
			// and says so.
			func() {
				passCtx, cancel := passContext(ctx)
				defer cancel()
				pass(passCtx)
			}()
		}
	}
}

// prunePass applies one pass with the context the schedule handed it, which is the
// only context this function can reach. That is the point: the wiring from the
// detached deadline to Prune has no alternative to drift back to, and the pass
// itself reports what it did.
func (a *App) prunePass(ctx context.Context) {
	r, err := a.Prune(ctx)
	// A failed pass has already been reported by Prune with the error.
	if err == nil {
		a.Log.Info("retention", "events", r.Events, "sessions", r.Sessions, "refs", r.Refs,
			"blobFiles", r.BlobFiles, "blobBytes", r.BlobBytes, "took", r.Elapsed)
	}
}

// retentionPassBudget is how long one pass may run before its own deadline ends it.
// Close waits for a pass that was already running, so this number is also the ceiling
// on how long closing can take: a schedule with no bound is a shutdown that hangs in
// whichever statement the store got stuck in, and from outside it is indistinguishable
// from a crash. Five minutes is far past any pass this policy has ever needed — one
// DELETE over a local SQLite file, a directory walk, a handful of git calls — and far
// short of a person waiting on a terminal that has stopped answering.
//
// The bound reaches the parts a Go program can be told to stop. The store's statements
// take the context and give up at the deadline; the blob walk does not take one, and a
// stat that never returns on a dead filesystem is not something a deadline can
// interrupt. That is the one shape of hang this budget does not cover, and it is the
// same one `copher prune` has always had.
const retentionPassBudget = 5 * time.Minute

// passContext detaches one pass from the context that scheduled it and gives it a
// deadline. Both halves matter: WithoutCancel is what lets a pass finish while the
// process is closing around it, and the timeout is what stops "finishing" from
// meaning forever.
func passContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), retentionPassBudget)
}

// stopRetention ends the pruning schedule and waits for the pass it may have started,
// which is what the goroutine's own WaitGroup is for. The scheduler is stopped the
// same way for the same reason: a write still in flight is not a write that never
// happened, and closing the store underneath one turns an orderly exit into an error
// line that reads like a damaged database.
//
// The wait is bounded by construction rather than by a timer here: every pass carries
// the deadline passContext gives it, so this returns within one budget of the process
// deciding to end, and the store is never closed out from under a pass that is still
// going.
func (a *App) stopRetention() {
	a.retentionMu.Lock()
	cancel := a.retentionCancel
	a.retentionCancel = nil
	a.retentionMu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.retentionWG.Wait()
}
