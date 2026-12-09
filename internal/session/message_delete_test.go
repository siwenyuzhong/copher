package session_test

import (
	"context"
	"testing"

	"copher/internal/core"
)

func TestDeleteMessageRemovesItFromTranscriptAndProjection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)
	a.AppendMessage(&core.Message{
		ID:    "msg_x",
		Role:  core.RoleUser,
		Parts: []*core.Part{{ID: "p1", Type: core.PartText, Text: "take this back", State: core.StateDone}},
	})
	if len(a.Messages()) != 1 {
		t.Fatalf("before delete: %d messages", len(a.Messages()))
	}
	if !a.DeleteMessage("msg_x") {
		t.Fatal("DeleteMessage returned false")
	}
	if msgs := a.Messages(); len(msgs) != 0 {
		t.Fatalf("after delete: still %d messages in transcript", len(msgs))
	}
	// 重启后从投影重建，被撤回的消息不能回来。
	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if msgs := b.Messages(); len(msgs) != 0 {
		t.Fatalf("after restart: withdrawn message came back: %#v", msgs)
	}
}
