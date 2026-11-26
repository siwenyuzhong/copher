package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"copher/internal/core"
)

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
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				return
			}
			writeSSE(w, ev)
			flusher.Flush()
			if sub.Stale() {
				// The client missed events. Close so EventSource reconnects with
				// its Last-Event-ID and the ring replays the gap.
				return
			}
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-r.Context().Done():
			return
		case <-a.Done():
			return
		}
	}
}

func writeSSE(w http.ResponseWriter, ev core.Event) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Seq, data)
}
