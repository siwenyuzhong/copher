// Package event provides a bounded, replayable per-session event bus.
package event

import (
	"sync"
	"sync/atomic"

	"copher/internal/core"
)

// Sub is one event subscriber.
type Sub struct {
	C        chan core.Event
	internal bool
	closed   atomic.Bool
	drops    atomic.Uint64
	stale    atomic.Bool
}

// Close releases the subscriber.
func (s *Sub) Close() {
	if s.closed.CompareAndSwap(false, true) {
		close(s.C)
	}
}

// Dropped reports how many events were dropped for this subscriber.
func (s *Sub) Dropped() uint64 { return s.drops.Load() }

// Stale reports whether the subscriber missed events and should resync.
func (s *Sub) Stale() bool { return s.stale.Load() }

// Bus keeps the recent event window for one session and fans out to
// subscribers without ever blocking the publisher.
type Bus struct {
	mu    sync.RWMutex
	ring  []core.Event
	head  int
	count int
	subs  map[uint64]*Sub
	next  uint64
	last  uint64
}

// New creates a bus retaining capacity events.
func New(capacity int) *Bus {
	if capacity < 8 {
		capacity = 8
	}
	return &Bus{
		ring: make([]core.Event, capacity),
		subs: make(map[uint64]*Sub),
	}
}

// Publish stores an event and fans it out. The event must already carry a
// monotonically increasing Seq.
func (b *Bus) Publish(ev core.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ring[b.head] = ev
	b.head = (b.head + 1) % len(b.ring)
	if b.count < len(b.ring) {
		b.count++
	}
	if ev.Seq > b.last {
		b.last = ev.Seq
	}
	// Fan out while holding the lock so Unsubscribe cannot close a channel
	// between the lookup and the send. Sends are non-blocking.
	for _, s := range b.subs {
		if s.closed.Load() {
			continue
		}
		select {
		case s.C <- ev:
		default:
			s.drops.Add(1)
			s.stale.Store(true)
		}
	}
}

// Last returns the most recently published sequence.
func (b *Bus) Last() uint64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.last
}

// Subscribe returns a client subscriber and the retained events after seq. ok
// is false when the requested position has fallen out of the window, in which
// case the client must resynchronize from a snapshot.
func (b *Bus) Subscribe(after uint64) (*Sub, []core.Event, bool) {
	return b.subscribe(after, false)
}

// SubscribeInternal is Subscribe for a relay that never answers: a watcher
// that only moves events into somebody else's UI must not make the session
// look watched, or a parked approval waits on no one forever.
func (b *Bus) SubscribeInternal(after uint64) (*Sub, []core.Event, bool) {
	return b.subscribe(after, true)
}

func (b *Bus) subscribe(after uint64, internal bool) (*Sub, []core.Event, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	s := &Sub{C: make(chan core.Event, 1024), internal: internal}

	if b.count == 0 {
		b.next++
		b.subs[b.next] = s
		return s, nil, true
	}
	oldest := b.ring[(b.head-b.count+len(b.ring))%len(b.ring)].Seq
	if after+1 < oldest {
		return nil, nil, false
	}
	b.next++
	b.subs[b.next] = s
	replay := make([]core.Event, 0, 16)
	for i := 0; i < b.count; i++ {
		ev := b.ring[(b.head-b.count+i+len(b.ring))%len(b.ring)]
		if ev.Seq > after {
			replay = append(replay, ev)
		}
	}
	return s, replay, true
}

// Unsubscribe removes a subscriber.
func (b *Bus) Unsubscribe(s *Sub) {
	b.mu.Lock()
	for k, v := range b.subs {
		if v == s {
			delete(b.subs, k)
			break
		}
	}
	b.mu.Unlock()
	s.Close()
}

// Subscribers returns the number of attached subscribers, internal relays
// included.
func (b *Bus) Subscribers() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// ClientSubscribers returns the number of subscribers that could answer: a
// parked approval is waiting on one of these, not on a relay.
func (b *Bus) ClientSubscribers() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	n := 0
	for _, s := range b.subs {
		if !s.internal {
			n++
		}
	}
	return n
}

// Len returns the number of retained events.
func (b *Bus) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.count
}
