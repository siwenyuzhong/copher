package session_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/store"
)

// windingRunner is a turn that is still closing itself up when the session it
// belongs to is deleted. Its release channel is what the test holds, so the writes
// below land after Delete has returned — the order the desktop produced when a
// conversation deleted mid-turn kept coming back.
type windingRunner struct {
	started chan struct{}
	release chan struct{}
}

func newWindingRunner() *windingRunner {
	return &windingRunner{started: make(chan struct{}, 1), release: make(chan struct{})}
}

func (r *windingRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.started <- struct{}{}
	<-r.release
	// The tail of a cancelled turn: the message it was streaming is closed, its
	// usage is accounted, and the session settles back to idle. Every one of these
	// is a durable write issued by a run that outlives the delete.
	msg := &core.Message{
		ID: "msg_wound", SessionID: h.ID(), Role: core.RoleAssistant,
		Agent: "build", Model: "fake/echo", CompletedAt: time.Now().UTC(),
		Parts: []*core.Part{{
			ID: "prt_wound", Type: core.PartText, Text: "stopped", State: core.StateError,
		}},
		CreatedAt: time.Now().UTC(),
	}
	h.AppendMessage(msg)
	h.AddUsage(core.Usage{Input: 10, Output: 5})
	h.SetStatus(core.StatusIdle)
	return ctx.Err()
}

// A conversation deleted while its turn is winding down must stay deleted, and the
// tail of that turn must not put it back in the list.
func TestDeletingASessionWhileItsTurnWindsDownLeavesItDeleted(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	r := newWindingRunner()
	e.mgr.SetRunner(r)
	a := e.create(t, core.ModeDefault)
	sid := a.ID()

	if err := a.Prompt(ctx, core.Prompt{ID: "p1", Text: "a long turn nobody will see finish"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the turn never reached the runner")
	}

	if err := e.mgr.Delete(ctx, sid); err != nil {
		t.Fatal(err)
	}
	// Now let the turn finish unwinding, after the row is gone.
	close(r.release)

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := e.st.GetSession(ctx, sid); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the tail of the deleted turn brought the session back: %v", err)
		}
		list, _, err := e.mgr.List(ctx, "", "", 50, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range list {
			if s.ID == sid {
				t.Fatalf("a deleted session is back in the list: %#v", s)
			}
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}
