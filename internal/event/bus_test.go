package event

import (
	"sync"
	"testing"

	"copher/internal/core"
)

func ev(seq uint64) core.Event {
	return core.Event{Seq: seq, Type: "test", Data: map[string]any{"n": seq}}
}

func TestReplayAndWindow(t *testing.T) {
	b := New(8)
	for i := uint64(1); i <= 20; i++ {
		b.Publish(ev(i))
	}
	if b.Len() != 8 || b.Last() != 20 {
		t.Fatalf("len=%d last=%d", b.Len(), b.Last())
	}
	if sub, _, ok := b.Subscribe(0); ok || sub != nil {
		t.Fatalf("expected stale subscription for seq 0")
	}
	sub, replay, ok := b.Subscribe(12)
	if !ok {
		t.Fatal("expected replay from 12")
	}
	defer b.Unsubscribe(sub)
	if len(replay) != 8 || replay[0].Seq != 13 || replay[7].Seq != 20 {
		t.Fatalf("replay = %#v", replay)
	}

	live, _, ok := b.Subscribe(20)
	if !ok {
		t.Fatal("live subscribe failed")
	}
	defer b.Unsubscribe(live)
	b.Publish(ev(21))
	got := <-live.C
	if got.Seq != 21 {
		t.Fatalf("live seq = %d", got.Seq)
	}
}

func TestBackpressureMarksStale(t *testing.T) {
	b := New(8)
	sub, _, ok := b.Subscribe(0)
	if !ok {
		t.Fatal("subscribe")
	}
	defer b.Unsubscribe(sub)
	for i := uint64(1); i <= 2000; i++ {
		b.Publish(ev(i))
	}
	if !sub.Stale() {
		t.Fatal("subscriber should be stale")
	}
	if sub.Dropped() == 0 {
		t.Fatal("expected dropped events")
	}
}

// An internal relay receives the same events and counts in Subscribers — the
// actor stays loaded while a parent watches it — but not in ClientSubscribers,
// which is the only count that may end an approval's timeout: a relay forwards
// questions, it never answers them.
func TestInternalSubscriberCountsDifferently(t *testing.T) {
	b := New(8)
	for i := uint64(1); i <= 12; i++ {
		b.Publish(ev(i))
	}
	rel, replay, ok := b.SubscribeInternal(12)
	if !ok {
		t.Fatal("internal subscribe")
	}
	defer b.Unsubscribe(rel)
	if len(replay) != 0 {
		t.Fatalf("internal replay = %d events, want the same window rules", len(replay))
	}
	cli, _, ok := b.Subscribe(12)
	if !ok {
		t.Fatal("client subscribe")
	}
	defer b.Unsubscribe(cli)
	if got := b.Subscribers(); got != 2 {
		t.Fatalf("Subscribers = %d, want both counted", got)
	}
	if got := b.ClientSubscribers(); got != 1 {
		t.Fatalf("ClientSubscribers = %d, want only the answering one", got)
	}
	b.Publish(ev(13))
	if got := <-rel.C; got.Seq != 13 {
		t.Fatalf("relay seq = %d", got.Seq)
	}
	if got := <-cli.C; got.Seq != 13 {
		t.Fatalf("client seq = %d", got.Seq)
	}
}

func TestConcurrentPublishUnsubscribe(t *testing.T) {
	b := New(64)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := uint64(1); ; i++ {
			select {
			case <-stop:
				return
			default:
				b.Publish(ev(i))
			}
		}
	}()
	for i := 0; i < 200; i++ {
		sub, _, ok := b.Subscribe(0)
		if !ok {
			continue
		}
		<-sub.C
		b.Unsubscribe(sub)
	}
	close(stop)
	wg.Wait()
	if b.Subscribers() != 0 {
		t.Fatalf("subscribers = %d", b.Subscribers())
	}
}

func BenchmarkPublish(b *testing.B) {
	bus := New(512)
	sub, _, _ := bus.Subscribe(0)
	defer bus.Unsubscribe(sub)
	go func() {
		for range sub.C {
		}
	}()
	for i := 0; i < b.N; i++ {
		bus.Publish(ev(uint64(i + 1)))
	}
}
