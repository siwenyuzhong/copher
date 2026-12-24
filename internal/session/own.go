package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"copher/internal/core"
	"copher/internal/job"
)

// The CLI and the desktop sidecar are separate processes that share one database
// but not their actors. Without a way to tell them apart, whichever process opens
// a session second would "recover" a turn the first is still running — closing its
// open parts and stamping the transcript with InterruptedNote. The claim below is
// how a loader tells a turn running elsewhere from one whose process died.
const (
	// ownerHeartbeat is how often the process running a turn refreshes its claim.
	ownerHeartbeat = 5 * time.Second
	// ownerStale is how long a claim may go unrefreshed before its owner is treated
	// as gone. It is several heartbeats wide so a paused or busy owner is not
	// mistaken for a dead one.
	ownerStale = 20 * time.Second
	// observePoll is how often an observing actor reads the durable log the owner
	// is writing. The runner checkpoints a streaming message about once a second,
	// so this is the granularity a watching client sees progress at.
	observePoll = 700 * time.Millisecond
)

// ErrForeignBusy is returned when an operation would mutate a session whose turn
// is running in another process. The work belongs to that process; this one can
// watch it but must not steer, queue or roll it back.
var ErrForeignBusy = errors.New("session is running in another process")

// foreignOwner reports whether a live process other than this one holds the claim
// on the session's turn. It is consulted before a loaded session is reconciled: a
// true answer means the open parts belong to a run still in flight, not to a
// process that died.
func (m *Manager) foreignOwner(meta core.Session) bool {
	if meta.Status != core.StatusRunning && meta.Status != core.StatusWaiting {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.baseCtx), 5*time.Second)
	defer cancel()
	pid, beat, err := m.store.SessionOwner(ctx, meta.ID)
	if err != nil {
		return false
	}
	return ownerLive(pid, beat)
}

// ownerLive is the liveness test shared by the loader and the observer: a claim
// held by another process that is still running and still heartbeating.
func ownerLive(pid int, beat time.Time) bool {
	if pid <= 0 || pid == os.Getpid() {
		return false
	}
	if !job.ProcessAlive(pid) {
		return false
	}
	return time.Since(beat) <= ownerStale
}

// claimTurn takes the cross-process claim before a turn starts. It refuses when
// another live process already holds it, and verifies the write landed: two
// processes racing to start the same session must not both believe they won.
// A store that cannot record the claim refuses the turn rather than run it
// unclaimed, where a second loader would read it as abandoned.
func (a *Actor) claimTurn() bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 5*time.Second)
	defer cancel()
	pid := os.Getpid()
	if cur, beat, err := a.mgr.store.SessionOwner(ctx, a.id); err == nil {
		if cur != pid && ownerLive(cur, beat) {
			return false
		}
	}
	if err := a.mgr.store.SaveSessionOwner(ctx, a.id, pid, time.Now()); err != nil {
		if a.mgr.log != nil {
			a.mgr.log.Warn("could not claim session turn", "session", a.id, "err", err)
		}
		return false
	}
	cur, _, err := a.mgr.store.SessionOwner(ctx, a.id)
	return err == nil && cur == pid
}

// releaseTurn hands the claim back, but only while this process still holds it.
func (a *Actor) releaseTurn() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 5*time.Second)
	defer cancel()
	if err := a.mgr.store.ReleaseSessionOwner(ctx, a.id, os.Getpid()); err != nil && a.mgr.log != nil {
		a.mgr.log.Warn("could not release session turn", "session", a.id, "err", err)
	}
}

// startOwnerHeartbeat keeps the claim fresh for as long as the turn runs. It is
// idempotent: a queue of turns shares one heartbeat, started by the first.
func (a *Actor) startOwnerHeartbeat() {
	a.mu.Lock()
	if a.ownStop != nil {
		a.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	a.ownStop = stop
	a.mu.Unlock()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ticker := time.NewTicker(ownerHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-a.ctx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 5*time.Second)
				err := a.mgr.store.SaveSessionOwner(ctx, a.id, os.Getpid(), time.Now())
				cancel()
				if err != nil && a.mgr.log != nil {
					a.mgr.log.Warn("session heartbeat failed", "session", a.id, "err", err)
				}
			}
		}
	}()
}

// stopOwnerHeartbeat ends the heartbeat and releases the claim. It is safe to call
// when no heartbeat is running.
func (a *Actor) stopOwnerHeartbeat() {
	a.mu.Lock()
	stop := a.ownStop
	a.ownStop = nil
	a.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	a.releaseTurn()
}

// Observing reports whether this actor is watching a turn another process runs.
// A client uses it to know the transcript is a moving target it should refresh,
// and that the session cannot be prompted from here.
func (a *Actor) Observing() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.observing
}

// observe follows the durable log a foreign owner writes, relaying each event onto
// this actor's bus so attached clients see the turn live. It ends when the owner
// finishes or dies, handing the session back to normal ownership.
func (a *Actor) observe() {
	ticker := time.NewTicker(observePoll)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		}
		a.observeOnce()
		if !a.ownerAlive() {
			// Drain whatever the owner wrote last, then take the session back.
			a.observeOnce()
			a.endObserving()
			return
		}
	}
}

// ownerAlive reports whether the foreign claim is still held by a live process.
func (a *Actor) ownerAlive() bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 5*time.Second)
	defer cancel()
	pid, beat, err := a.mgr.store.SessionOwner(ctx, a.id)
	if err != nil {
		return false
	}
	return ownerLive(pid, beat)
}

// observeOnce reads the durable events written since the last relay, applies the
// ones that change this actor's snapshot, and forwards them all to the bus.
func (a *Actor) observeOnce() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 10*time.Second)
	defer cancel()
	after := a.lastSeq()
	for {
		events, err := a.mgr.store.Events(ctx, a.id, after, 500)
		if err != nil || len(events) == 0 {
			return
		}
		for _, ev := range events {
			a.applyObserved(ev)
			a.relay(ev)
			after = ev.Seq
		}
		if len(events) < 500 {
			return
		}
	}
}

// endObserving stops watching and reconciles the record the owner left. If the
// owner finished cleanly the reconcile is a no-op; if it died mid-turn the open
// parts are closed honestly, and a recovered queue is set going.
func (a *Actor) endObserving() {
	a.mu.Lock()
	if a.closed || !a.observing {
		a.mu.Unlock()
		return
	}
	a.observing = false
	a.mu.Unlock()
	a.refreshFromStore()
	recovered := a.reconcileAfterLoad()
	if recovered > 0 {
		a.post(command{kind: cmdStartQueued})
	}
}

// refreshFromStore reloads the session and transcript from the durable record. An
// observer keeps its snapshot current through events, but the final read before
// reconcile must be authoritative: the owner may have completed the turn while
// this process watched, and a stale open part would be closed by mistake.
func (a *Actor) refreshFromStore() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), 15*time.Second)
	defer cancel()
	meta, err := a.mgr.store.GetSession(ctx, a.id)
	if err != nil {
		return
	}
	msgs, err := a.mgr.store.Messages(ctx, a.id)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return
	}
	a.meta = meta
	a.messages = a.messages[:0]
	if a.msgHashes == nil {
		a.msgHashes = map[string]string{}
	}
	for i := range msgs {
		a.messages = append(a.messages, msgs[i].Clone())
		a.msgHashes[msgs[i].ID] = messageHash(&msgs[i])
	}
}

// applyObserved folds a durable event into this actor's snapshot. Only the two
// projections the actor holds in memory are applied; everything else is relayed
// as-is for clients that read it from the stream.
func (a *Actor) applyObserved(ev core.Event) {
	switch ev.Type {
	case core.EvMessageUpdated:
		var m core.Message
		if !decodeInto(ev.Data, &m) || m.ID == "" {
			return
		}
		hash := messageHash(&m)
		a.mu.Lock()
		if !a.closed {
			found := false
			for i, existing := range a.messages {
				if existing.ID == m.ID {
					a.messages[i] = &m
					found = true
					break
				}
			}
			if !found {
				a.messages = append(a.messages, &m)
			}
			// Keep the published-snapshot fingerprint in step with what the owner
			// sent, so a message this process later updates is compared against the
			// version clients actually hold.
			if a.msgHashes == nil {
				a.msgHashes = map[string]string{}
			}
			a.msgHashes[m.ID] = hash
		}
		a.mu.Unlock()
	case core.EvMessageDeleted:
		var payload struct {
			MessageID string `json:"messageID"`
		}
		if !decodeInto(ev.Data, &payload) || payload.MessageID == "" {
			return
		}
		a.mu.Lock()
		if !a.closed {
			out := a.messages[:0]
			for _, m := range a.messages {
				if m != nil && m.ID == payload.MessageID {
					continue
				}
				out = append(out, m)
			}
			a.messages = out
			delete(a.msgHashes, payload.MessageID)
			delete(a.persistDirty, payload.MessageID)
			delete(a.persistAt, payload.MessageID)
		}
		a.mu.Unlock()
	case core.EvSessionUpdated:
		var s core.Session
		if !decodeInto(ev.Data, &s) || s.ID == "" {
			return
		}
		a.mu.Lock()
		if !a.closed {
			a.meta = s
		}
		a.mu.Unlock()
	}
}

// relay forwards a durable event onto the bus with its original sequence, so a
// client replaying from a position sees the same stream the owner wrote.
func (a *Actor) relay(ev core.Event) {
	a.pubMu.Lock()
	defer a.pubMu.Unlock()
	if ev.Seq > a.seq {
		a.seq = ev.Seq
	}
	a.trackCompaction(ev)
	a.bus.Publish(ev)
}

// lastSeq reads the current sequence under the publish lock.
func (a *Actor) lastSeq() uint64 {
	a.pubMu.Lock()
	defer a.pubMu.Unlock()
	return a.seq
}

// decodeInto turns an event payload that has been through JSON back into a typed
// value. Inside this process the payload is a Go struct; read from the store it is
// a map, so both shapes are read through a marshal/unmarshal round trip.
func decodeInto(raw any, dst any) bool {
	if raw == nil {
		return false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, dst) == nil
}

// guardForeign refuses a mutation while a foreign turn is observed. It is the
// single check the prompt, compact and revert paths share.
func (a *Actor) guardForeign() error {
	if a.Observing() {
		return ErrForeignBusy
	}
	return nil
}
