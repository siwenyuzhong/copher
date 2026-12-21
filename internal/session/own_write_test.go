package session_test

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

// A process watching another process's turn must not append to the record. Its
// sequence counter only follows the owner's log through relay; a durable write from
// the watcher would hand out a sequence the owner is about to hand out too, and the
// colliding INSERT rolls back the whole transaction — session row included — while
// the event still reaches every attached client. That is how a session read
// "finished" in a second app while the turn was still running.
func TestObserverDoesNotWriteTheRecord(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := openRunningSession(t, e)
	pid := liveForeignPid(t)
	if err := e.st.SaveSessionOwner(ctx, a.ID(), pid, time.Now()); err != nil {
		t.Fatal(err)
	}
	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !b.Observing() {
		t.Fatal("expected observer mode")
	}
	before, err := e.st.LastSeq(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	// Every path that mutates meta on an observed session tries to write.
	b.SetTitle("renamed from the watcher")
	b.SetModel("someone/else")
	b.SetStatus(core.StatusIdle)

	after, err := e.st.LastSeq(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("observer appended events: last seq %d -> %d", before, after)
	}
	stored, err := e.st.GetSession(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != core.StatusRunning {
		t.Errorf("persisted status = %q, want running (the owner's turn is still live)", stored.Status)
	}
	if stored.Title == "renamed from the watcher" {
		t.Error("an observed session was renamed from the watcher's side")
	}
}

// A durable append that fails does not reach the bus. The record did not take the
// event, so a client told about it would paint a state no reader of the store can
// reproduce — the next poll reads the opposite one back.
func TestFailedAppendIsNotBroadcast(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := openRunningSession(t, e)
	sub, _, ok := a.Subscribe(0)
	if !ok {
		t.Fatal("could not subscribe")
	}
	defer a.Unsubscribe(sub)

	// Take the next sequence out from under the actor by hand: the store now holds
	// the number the actor is about to assign, exactly as a second process writing
	// the same session would leave it.
	next, err := e.st.LastSeq(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.AppendEvent(ctx, a.ID(), core.Event{Seq: next + 1, Type: "test.grabbed"}); err != nil {
		t.Fatal(err)
	}

	a.SetStatus(core.StatusIdle)

	select {
	case ev := <-sub.C:
		if ev.Type == core.EvSessionUpdated {
			// A durable event the record never took. It must not have been fanned out.
			t.Fatalf("an append that collided was broadcast anyway: %+v", ev)
		}
	case <-time.After(300 * time.Millisecond):
		// Nothing came through, which is the point.
	}
	stored, err := e.st.GetSession(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != core.StatusRunning {
		t.Errorf("persisted status = %q, want running — the colliding write rolled back", stored.Status)
	}
}
