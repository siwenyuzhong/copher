package store

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

func TestLastAssistantText(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := core.Session{
		ID: "ses_last", ProjectID: "prj", Status: core.StatusIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	msgs := []core.Message{
		{ID: "m1", SessionID: sess.ID, Role: core.RoleAssistant,
			Parts: []*core.Part{{Type: core.PartText, Text: "第一题：请解释三次握手？"}}, CreatedAt: now},
		{ID: "m2", SessionID: sess.ID, Role: core.RoleUser,
			Parts: []*core.Part{{Type: core.PartText, Text: "我的回答是……"}}, CreatedAt: now},
		{ID: "m3", SessionID: sess.ID, Role: core.RoleAssistant,
			Parts: []*core.Part{{Type: core.PartText, Text: "很好。第二题：TIME_WAIT 的意义？"}}, CreatedAt: now},
	}
	for i, m := range msgs {
		if err := st.AppendEvent(ctx, sess.ID, core.Event{
			Seq: uint64(i + 1), Type: core.EvMessageUpdated, Time: now, Data: m,
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.LastAssistantText(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got != "很好。第二题：TIME_WAIT 的意义？" {
		t.Fatalf("LastAssistantText = %q, want the newest assistant message", got)
	}
	if got, err := st.LastAssistantText(ctx, "ses_none"); err != nil || got != "" {
		t.Fatalf("unknown session: got=%q err=%v, want empty and no error", got, err)
	}
}
