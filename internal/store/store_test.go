package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"copher/internal/core"
)

func openTestStore(t *testing.T) *SQLite {
	t.Helper()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestMessageDeletedRemovesProjection(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := core.Session{
		ID: "ses_delete", ProjectID: "prj_test", Location: "/tmp", Title: "withdraw",
		Agent: "build", Model: "fake/echo", Status: core.StatusIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	msg := core.Message{
		ID: "msg_gone", SessionID: sess.ID, Role: core.RoleUser,
		Parts:     []*core.Part{{ID: "prt_1", Type: core.PartText, Text: "withdraw me", State: core.StateDone}},
		CreatedAt: now,
	}
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 1, Type: core.EvMessageUpdated, Time: now, Data: msg,
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := st.Messages(ctx, sess.ID)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("before delete: msgs=%#v err=%v", msgs, err)
	}
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 2, Type: core.EvMessageDeleted, Time: now,
		Data: map[string]any{"sessionID": sess.ID, "messageID": msg.ID},
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err = st.Messages(ctx, sess.ID)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("after delete: msgs=%#v err=%v", msgs, err)
	}
}

func TestSessionMessageAndApprovalRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := core.Session{
		ID: "ses_test", ProjectID: "prj_test", Location: "/tmp", Title: "first",
		Agent: "build", Model: "fake/echo", Status: core.StatusIdle,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "first" || got.ProjectID != "prj_test" {
		t.Fatalf("got %#v", got)
	}

	sess.Title = "second"
	sess.Status = core.StatusRunning
	sess.UpdatedAt = now.Add(time.Second)
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 1, Type: core.EvSessionUpdated, Time: now, Data: sess,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "second" || got.Status != core.StatusRunning {
		t.Fatalf("projection not applied: %#v", got)
	}

	msg := core.Message{
		ID: "msg_1", SessionID: sess.ID, Role: core.RoleUser,
		Parts:     []*core.Part{{ID: "prt_1", Type: core.PartText, Text: "hello", State: core.StateDone}},
		CreatedAt: now,
	}
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 2, Type: core.EvMessageUpdated, Time: now, Data: msg,
	}); err != nil {
		t.Fatal(err)
	}
	msg.Parts = append(msg.Parts, &core.Part{ID: "prt_2", Type: core.PartText, Text: " world", State: core.StateDone})
	if err := st.AppendEvent(ctx, sess.ID, core.Event{
		Seq: 3, Type: core.EvMessageUpdated, Time: now, Data: msg,
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := st.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || len(msgs[0].Parts) != 2 || msgs[0].Parts[1].Text != " world" {
		t.Fatalf("messages = %#v", msgs)
	}

	events, err := st.Events(ctx, sess.ID, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Seq != 2 || events[1].Seq != 3 {
		t.Fatalf("events = %#v", events)
	}
	last, err := st.LastSeq(ctx, sess.ID)
	if err != nil || last != 3 {
		t.Fatalf("last = %d err=%v", last, err)
	}

	ap := core.Approval{
		ID: "apr_1", ProjectID: "prj_test", Action: "shell", Resource: "go test *",
		CreatedBy: "user", CreatedAt: now,
	}
	if err := st.SaveApproval(ctx, ap); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListApprovals(ctx, "prj_test")
	if err != nil || len(list) != 1 || list[0].Action != "shell" {
		t.Fatalf("approvals = %#v err=%v", list, err)
	}
	if err := st.DeleteApproval(ctx, ap.ID); err != nil {
		t.Fatal(err)
	}
	list, _ = st.ListApprovals(ctx, "prj_test")
	if len(list) != 0 {
		t.Fatalf("approval not deleted: %#v", list)
	}

	if err := st.DeleteSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetSession(ctx, sess.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete = %v", err)
	}
	if msgs, _ := st.Messages(ctx, sess.ID); len(msgs) != 0 {
		t.Fatalf("messages after delete = %#v", msgs)
	}
}

func TestListSessionsPagination(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Millisecond)
	for i := 0; i < 3; i++ {
		s := core.Session{
			ID:        []string{"ses_a", "ses_b", "ses_c"}[i],
			ProjectID: "prj_page",
			Status:    core.StatusIdle,
			CreatedAt: base,
			UpdatedAt: base.Add(time.Duration(i) * time.Second),
		}
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	page1, next, err := st.ListSessions(ctx, "prj_page", 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || next == "" {
		t.Fatalf("page1=%d next=%q", len(page1), next)
	}
	if page1[0].ID != "ses_c" || page1[1].ID != "ses_b" {
		t.Fatalf("order = %s, %s", page1[0].ID, page1[1].ID)
	}
	page2, next2, err := st.ListSessions(ctx, "prj_page", 2, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 1 || page2[0].ID != "ses_a" || next2 != "" {
		t.Fatalf("page2=%#v next=%q", page2, next2)
	}
}
