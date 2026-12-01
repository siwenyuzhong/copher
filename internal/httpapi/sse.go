package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"copher/internal/core"
)

// snapshotHold is how long a message snapshot may be held to see whether a newer
// one of the same message follows. It is a wall-clock ceiling, not a delay added to
// every frame: a stream that is already bursting coalesces with no wait at all,
// because the frames are drained from the queue before the timer is consulted.
const snapshotHold = 80 * time.Millisecond

// stream serves the session SSE feed. Durable history is fetched via
// /messages and /events; this endpoint replays the in-memory ring when a
// Last-Event-ID is supplied and falls back to a resync marker otherwise.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	a, err := s.actor(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	last := a.BusLast()
	after := last
	explicit := false
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			after, explicit = n, true
		}
	}
	if v := r.URL.Query().Get("after"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			after, explicit = n, true
		}
	}

	resync := ""
	stored, _ := s.d.Store.LastSeq(r.Context(), a.ID())
	if last == 0 && stored > after {
		after = stored
		resync = "session reloaded from storage"
	}
	if !explicit && after > last {
		after = last
	}

	sub, replay, ok := a.Subscribe(after)
	if !ok {
		after = last
		resync = "event history window exceeded"
		sub, replay, _ = a.Subscribe(after)
	}
	defer a.Unsubscribe(sub)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if resync != "" {
		writeSSE(w, core.Event{
			Seq:  after,
			Type: core.EvResync,
			Time: time.Now().UTC(),
			Data: map[string]any{"sessionID": a.ID(), "reason": resync, "lastSeq": after},
		})
	}
	for _, ev := range replay {
		// A ring replay is what a client missed while it was away, not a new
		// happening: replaying an ephemeral event says the thing happened again.
		// That is how "后台等待已结束" came back every time a finished session was
		// reopened — the notice is intentionally not persisted, but it stayed in
		// the in-memory window and was handed over on the next subscribe.
		if core.IsEphemeral(ev.Type) {
			continue
		}
		writeSSE(w, ev)
	}
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	// A message snapshot is written by the engine at every structural boundary of a
	// step, and each one carries the whole message. Two snapshots of the same message
	// that arrive back to back are only worth the last one: the reader replaces the
	// message either way, and the bytes in between are spent for nothing. So a
	// snapshot is held back for a short window while the frames queued behind it are
	// drained, and only the newest snapshot of that message is written.
	//
	// Holding must never lose an event, because Stale() closes the connection and
	// asks the client to replay from its Last-Event-ID. The held snapshot is the
	// replacement, not a drop, and anything that is not a snapshot of the same
	// message is written before the held one to keep the stream in order.
	var held *core.Event
	heldMsg := ""
	// holdTimer bounds how long a coalesced snapshot may wait. It is armed when a
	// snapshot starts being held and stopped once it is out, so a stream that has
	// nothing in flight costs no timer at all.
	holdTimer := time.NewTimer(time.Hour)
	if !holdTimer.Stop() {
		<-holdTimer.C
	}
	defer holdTimer.Stop()
	flush := func() {
		if held == nil {
			return
		}
		writeSSE(w, *held)
		flusher.Flush()
		held, heldMsg = nil, ""
	}
	take := func(ev core.Event) {
		if ev.Type == core.EvMessageUpdated && held != nil {
			if id := snapshotMessageID(ev.Data); id != "" && id == heldMsg {
				// A newer snapshot of the message already held: replace it, keep the
				// newest sequence so a reconnect resumes from the right place.
				replaced := ev
				held = &replaced
				return
			}
		}
		// A different message, or a different kind of event: the held one is now out
		// of order and has to go out first.
		flush()
		if ev.Type == core.EvMessageUpdated {
			if id := snapshotMessageID(ev.Data); id != "" {
				held, heldMsg = &ev, id
				if !holdTimer.Stop() {
					select {
					case <-holdTimer.C:
					default:
					}
				}
				holdTimer.Reset(snapshotHold)
				return
			}
		}
		writeSSE(w, ev)
		flusher.Flush()
	}

	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				flush()
				return
			}
			take(ev)
			// Anything already queued behind this frame can replace a held snapshot
			// without a wait, which is what keeps a burst from being written frame by
			// frame on a timer.
		drain:
			for {
				select {
				case ev2, open2 := <-sub.C:
					if !open2 {
						flush()
						return
					}
					take(ev2)
				default:
					break drain
				}
			}
			if sub.Stale() {
				// The client missed events. Close so EventSource reconnects with
				// its Last-Event-ID and the ring replays the gap. The held snapshot is
				// the newest of its message, so it is written before leaving so the
				// replay resumes after it rather than re-sending the gap.
				flush()
				return
			}
		case <-ticker.C:
			// A quiet turn still owes the reader the snapshot that ended it.
			flush()
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-holdTimer.C:
			// The burst ended and nothing else arrived: the held snapshot is now the
			// newest of its message and there is nothing left to coalesce it with.
			flush()
		case <-r.Context().Done():
			flush()
			return
		case <-a.Done():
			flush()
			return
		}
	}
}

// snapshotMessageID reads the message id out of a message.updated payload. The
// payload is the message itself when the actor published it in this process, and a
// decoded map when it came back through JSON; both are read here.
func snapshotMessageID(data any) string {
	switch d := data.(type) {
	case *core.Message:
		if d != nil {
			return d.ID
		}
	case core.Message:
		return d.ID
	case map[string]any:
		if id, ok := d["id"].(string); ok {
			return id
		}
	}
	return ""
}

func writeSSE(w http.ResponseWriter, ev core.Event) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Seq, data)
}
