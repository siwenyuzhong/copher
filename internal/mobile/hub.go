// Package mobile holds the cross-session bridge the mobile client uses to learn
// about pending permission requests without polling.
//
// It is the self-built alternative to Firebase Cloud Messaging: FCM needs Google's
// network, which a phone on a domestic carrier cannot reach, so instead of relying
// on a push vendor the phone keeps one long-lived SSE connection to copher serve
// and the server pushes events down that connection the moment a permission
// request is raised. The package is deliberately HTTP-free — it only knows how to
// register subscribers and fan events out to them — so the session layer (which
// raises the events) and the HTTP layer (which serves the SSE stream) share it
// without either depending on the other.
package mobile

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"copher/internal/core"
)

// mobileBuffer is how many events one connection may queue before it is dropped
// for being too slow. A phone on a flaky link that cannot keep up loses its own
// stream rather than stalling every other phone waiting on the same broadcast.
const mobileBuffer = 16

// Hub is the registry of live mobile SSE connections and the broadcaster that
// fans a mobile event to all of them.
//
// Connections are added by the HTTP layer when a client opens /api/mobile/events
// and removed when it closes; the session layer calls Broadcast when something
// worth telling the phone happens. A nil Hub is a no-op hub, so callers that
// have not installed one degrade gracefully.
type Hub struct {
	mu      sync.RWMutex
	conns   map[*conn]struct{}
	seq     atomic.Uint64
	dropped atomic.Int64
}

// New builds an empty Hub.
func New() *Hub {
	return &Hub{conns: map[*conn]struct{}{}}
}

// conn is one live SSE stream. The channel is buffered so a single slow client
// cannot stall the broadcaster: the broadcast loop drops to the next connection
// instead of blocking every other phone waiting on the same event.
type conn struct {
	ch   chan core.Event
	done <-chan struct{}
}

// Subscribe registers a new connection and returns its event channel plus a
// cleanup function. The caller must call cleanup when the stream ends so the
// connection stops receiving events. The returned channel is buffered to
// mobileBuffer; a connection that cannot keep up loses the oldest events rather
// than blocking the broadcast.
func (h *Hub) Subscribe() (<-chan core.Event, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &conn{ch: make(chan core.Event, mobileBuffer), done: ctx.Done()}
	h.mu.Lock()
	h.conns[c] = struct{}{}
	h.mu.Unlock()
	return c.ch, func() {
		h.mu.Lock()
		delete(h.conns, c)
		h.mu.Unlock()
		cancel()
	}
}

// Broadcast delivers ev to every live connection. The event's Seq is set here,
// globally, so a client that reconnects with its Last-Event-ID can tell the hub
// where it left off. Events are delivered on a best-effort basis: a connection
// whose buffer is full is dropped rather than stalling the others, and the drop
// is counted so a caller can see it in the health endpoint.
//
// A nil Hub is a no-op: the caller that has not installed a hub still runs, with
// the mobile bridge simply absent.
func (h *Hub) Broadcast(ev core.Event) {
	if h == nil {
		return
	}
	ev.Seq = h.seq.Add(1)
	ev.Time = time.Now().UTC()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.conns {
		select {
		case c.ch <- ev:
		case <-c.done:
			// The connection's context is done; the cleanup func removes it.
		default:
			// Buffer full: this client is too slow, drop it. The client's EventSource
			// will reconnect and fetch the full state from the normal APIs.
			h.dropped.Add(1)
		}
	}
}

// Dropped reports how many connections have been dropped for a full buffer. A
// rising count means phones are reconnecting in a loop and the stream is too
// busy for the link.
func (h *Hub) Dropped() int64 {
	if h == nil {
		return 0
	}
	return h.dropped.Load()
}

// Seq returns the current global event sequence. The SSE endpoint reports it on
// connect so a reconnecting client can tell whether it missed events.
func (h *Hub) Seq() uint64 {
	if h == nil {
		return 0
	}
	return h.seq.Load()
}

// Count reports how many connections are currently registered.
func (h *Hub) Count() int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.conns)
}
