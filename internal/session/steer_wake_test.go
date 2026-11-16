package session_test

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

// Steering is read at the step boundary, but it has to be *heard* the moment it
// lands: the actor's wake channel is what lets a fetch in flight stop instead of
// finishing its way to an answer nobody is waiting for anymore.
func TestSteerWakesTheRunningTurn(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	r := newHeldRunner()
	e.mgr.SetRunner(r)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)

	// Compile-time: the actor is a wake source the engine can discover.
	var _ core.SteerWatch = a

	head := core.Prompt{ID: "head", Text: "the turn that is in flight"}
	if err := a.Prompt(ctx, head); err != nil {
		t.Fatal(err)
	}
	if got := r.next(t); got != head.Text {
		t.Fatalf("running prompt = %q, want %q", got, head.Text)
	}

	// The wake is a bell, not a mailbox: the prompt itself still arrives through
	// TakeSteers, and it arrives by the time the bell closes — the actor appends
	// the steer and arms the wake in the same breath.
	first := a.SteerWake()
	if err := a.Prompt(ctx, core.Prompt{ID: "s1", Text: "left, not right", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("a steer did not wake the armed channel")
	}
	if got := a.TakeSteers(); len(got) != 1 || got[0].ID != "s1" {
		t.Fatalf("steers after one wake = %+v, want only s1", got)
	}

	// The wake re-arms rather than drains: the next waiter fires on the next
	// steer, and one closed generation does not fire twice.
	second := a.SteerWake()
	select {
	case <-second:
		t.Fatal("the fresh generation came back already closed")
	default:
	}
	if err := a.Prompt(ctx, core.Prompt{ID: "s2", Text: "actually, stop", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second:
	case <-time.After(3 * time.Second):
		t.Fatal("the second steer did not wake the fresh generation")
	}
	if got := a.TakeSteers(); len(got) != 1 || got[0].ID != "s2" {
		t.Fatalf("steers after the second wake = %+v, want only s2", got)
	}
	close(r.release)
}

// The client tells a steer and a queued prompt apart on screen, and the two lists have
// to be what they say: a steer belongs to the running turn, so it must not appear as
// queue, and once the engine has taken it there must be nothing left reporting it —
// otherwise the interface keeps counting a prompt that is already in the transcript.
func TestSteersAreReportedApartFromQueue(t *testing.T) {
	e, _ := spawnEnv(t, 0)
	r := newHeldRunner()
	e.mgr.SetRunner(r)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)

	head := core.Prompt{ID: "head", Text: "the turn that is in flight"}
	if err := a.Prompt(ctx, head); err != nil {
		t.Fatal(err)
	}
	if got := r.next(t); got != head.Text {
		t.Fatalf("running prompt = %q, want %q", got, head.Text)
	}
	if err := a.Prompt(ctx, core.Prompt{ID: "st", Text: "steer me", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{ID: "qu", Text: "queue me", Delivery: "queue"}); err != nil {
		t.Fatal(err)
	}

	// handlePrompt lands on the actor loop, so both arrive asynchronously.
	deadline := time.Now().Add(3 * time.Second)
	for (len(a.Steers()) != 1 || len(a.Inbox()) != 1) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := a.Steers(); len(got) != 1 || got[0].ID != "st" || got[0].Delivery != "steer" {
		t.Fatalf("steers = %+v, want only st", got)
	}
	if got := a.Inbox(); len(got) != 1 || got[0].ID != "qu" {
		t.Fatalf("inbox = %+v, want only qu", got)
	}

	if got := a.TakeSteers(); len(got) != 1 || got[0].ID != "st" {
		t.Fatalf("TakeSteers = %+v, want only st", got)
	}
	if got := a.Steers(); len(got) != 0 {
		t.Fatalf("steers after the turn took them = %+v, want none", got)
	}
	close(r.release)
}
