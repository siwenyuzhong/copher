package session_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/session"
)

// blockingRunner stays in the turn until it is cancelled, so the test can
// interrupt it with prompts waiting behind it.
type blockingRunner struct {
	started chan struct{}
	once    sync.Once
}

func (r *blockingRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.once.Do(func() { close(r.started) })
	msg := &core.Message{ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
		Parts: []*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: "run " + p.Text}}}
	h.AppendMessage(msg)
	<-ctx.Done()
	// The engine stops by itself: it returns a cancel once its own context is
	// done, without a "the user stopped" wrapper. The actor must not need that
	// wrapper to know the turn was stopped, because Interrupt records the
	// decision before it cancels.
	return context.Canceled
}

func (r *blockingRunner) wait(t *testing.T) {
	t.Helper()
	select {
	case <-r.started:
	case <-time.After(3 * time.Second):
		t.Fatal("turn never started")
	}
}

// TestInterruptDoesNotRevive: stopping a turn must abandon the prompts waiting
// behind it, including across a process restart that restores the inbox from
// its event log.
func TestInterruptDoesNotRevive(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	// Stop actors before the TempDir cleanup runs, or the sqlite file is still
	// open and RemoveAll fails.
	t.Cleanup(func() { e.mgr.Close() })
	r := &blockingRunner{started: make(chan struct{})}
	e.mgr.SetRunner(r)

	meta, err := e.mgr.Create(ctx, session.CreateInput{Title: "stop", Agent: "build"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := a.Prompt(ctx, core.Prompt{Text: "first"}); err != nil {
		t.Fatal(err)
	}
	r.wait(t)
	// Two prompts, one steered into the running turn and one queued behind it.
	if err := a.Prompt(ctx, core.Prompt{Text: "steer", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "queued"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if a.Idle() {
		t.Fatal("actor was idle before interrupt")
	}
	if !a.Interrupt() {
		t.Fatal("interrupt returned false")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Meta().Status == core.StatusIdle || a.Meta().Status == core.StatusError {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.Meta().Status != core.StatusIdle && a.Meta().Status != core.StatusError {
		t.Fatalf("status after interrupt = %q (idle=%v inbox=%d steers=%d)", a.Meta().Status, a.Idle(), len(a.Inbox()), len(a.Steers()))
	}

	// Restart: a new actor reads the same events. Neither prompt may come back.
	reopened, err := e.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(reopened.Inbox()); got != 0 {
		t.Fatalf("inbox after restart = %d, want 0", got)
	}
	if got := len(reopened.Steers()); got != 0 {
		t.Fatalf("steers after restart = %d, want 0", got)
	}

	// A fresh prompt clears the stop flag and runs normally.
	if err := reopened.Prompt(ctx, core.Prompt{Text: "new"}); err != nil {
		t.Fatal(err)
	}
	r.wait(t)
}
