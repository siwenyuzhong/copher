package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"copher/internal/core"
)

// mobileEvents serves the cross-session SSE feed the mobile client subscribes to
// so it learns about pending permission requests in real time, without polling.
//
// This is the self-built replacement for FCM push: the phone keeps one
// long-lived connection here, and the session layer broadcasts a
// permission.requested event to every open connection the moment it is raised.
// The connection carries no session of its own — it is a notification channel,
// and a client that receives an event fetches the full state through the normal
// APIs.
//
// Authentication is the shared auth middleware, which reads the token from the
// query string. That is what makes this endpoint work from a browser's
// EventSource, which cannot attach an Authorization header to its request: the
// token rides in the URL as ?token=....
func (s *Server) mobileEvents(w http.ResponseWriter, r *http.Request) {
	hub := s.d.Mobile
	if hub == nil {
		http.Error(w, "mobile bridge not installed", http.StatusServiceUnavailable)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// The current global sequence. A client that reconnects with a
	// Last-Event-ID below this has missed events; the hub does not retain them
	// (the stream is a notification, not a replayable log), so the client is
	// told to resync by fetching the full state itself.
	cur := hub.Seq()

	sub, cleanup := hub.Subscribe()
	defer cleanup()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// An initial event so the client knows the stream is live and what the
	// current sequence is. It carries no payload beyond that.
	writeSSE(w, core.Event{
		Seq:  cur,
		Type: core.EvNotice,
		Time: time.Now().UTC(),
		Data: map[string]any{"stream": "mobile", "lastSeq": cur, "connected": true},
	})
	flusher.Flush()

	// If the client's Last-Event-ID is below cur, it missed events while
	// disconnected. Mark it so it refetches rather than assuming it is caught up.
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 64); err == nil && n < cur {
			writeSSE(w, core.Event{
				Seq:  cur,
				Type: core.EvResync,
				Time: time.Now().UTC(),
				Data: map[string]any{"reason": "mobile stream reconnected", "missedAfter": n, "lastSeq": cur},
			})
			flusher.Flush()
		}
	}

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case ev, open := <-sub:
			if !open {
				return
			}
			writeSSE(w, ev)
			flusher.Flush()
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}
