package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"copher/internal/core"
)

// A deleted conversation stays deleted.
//
// Deleting a session does not stop the turn that is still running in it: the actor
// is cancelled, but the turn keeps writing its own tail — the message it was
// streaming gets closed, the status goes back to idle — and every one of those
// writes is a session.updated. The projection for that type is an upsert, so the
// row came back and the conversation reappeared in the list a second after the
// person deleted it. Nothing a stopped turn still says may recreate the record it
// was stopped in.
func TestEventsCannotResurrectADeletedSession(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	sess := core.Session{
		ID: "ses_deleted", ProjectID: "prj_a", Location: "/tmp", Title: "deleted while running",
		Agent: "build", Model: "fake/echo", Status: core.StatusRunning,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}

	// The tail: the status the turn settles into, and the message it closes.
	sess.Status = core.StatusIdle
	sess.UpdatedAt = now.Add(time.Second)
	err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 9, Type: core.EvSessionUpdated, Time: now.Add(time.Second), Data: sess,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("session.updated after delete = %v, want ErrNotFound", err)
	}

	msg := core.Message{
		ID: "msg_tail", SessionID: sess.ID, Role: core.RoleAssistant,
		CompletedAt: now, Parts: []*core.Part{{
			ID: "prt_tail", Type: core.PartText, Text: "stopped", State: core.StateError,
		}},
		CreatedAt: now,
	}
	err = st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 10, Type: core.EvMessageUpdated, Time: now.Add(time.Second), Data: msg,
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("message.updated after delete = %v, want ErrNotFound", err)
	}

	if _, err := st.GetSession(ctx, sess.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the session came back: %v", err)
	}
	if msgs, err := st.Messages(ctx, sess.ID); err != nil || len(msgs) != 0 {
		t.Fatalf("messages after the tail = %#v err=%v, want none", msgs, err)
	}
	list, _, err := st.ListSessions(ctx, "prj_a", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == sess.ID {
			t.Fatalf("a deleted session is listed again: %#v", s)
		}
	}
}

// A session is still created by its first event: creation is the one write that is
// allowed to bring the row into being, and everything else requires it to be there.
func TestSessionCreatedStillLandsOnAnEmptyStore(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := core.Session{
		ID: "ses_new", ProjectID: "prj_a", Status: core.StatusIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 1, Type: core.EvSessionCreated, Time: now, Data: sess,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetSession(ctx, sess.ID); err != nil {
		t.Fatalf("session.created did not store the session: %v", err)
	}
}
