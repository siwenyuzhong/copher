package store

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

func TestTodayUsageDedupesPerMessage(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	for _, sess := range []core.Session{
		{ID: "ses_a", ProjectID: "prj_a", CreatedAt: now, UpdatedAt: now},
		{ID: "ses_b", ProjectID: "prj_b", CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}

	msg := core.Message{ID: "msg_1", SessionID: "ses_a", Role: core.RoleAssistant, CreatedAt: now}
	appendMsg := func(seq uint64, at time.Time, sid string, m core.Message) {
		t.Helper()
		if err := st.AppendEvent(ctx, sid, core.Event{
			Seq: seq, Type: core.EvMessageUpdated, Time: at, Data: m,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The same message is filed three times: once while streaming (no usage),
	// then twice with the same cumulative bill. It must be counted once.
	appendMsg(1, now, "ses_a", msg)
	msg.Usage = &core.Usage{Input: 100, Output: 10, Cost: 0.5}
	appendMsg(2, now, "ses_a", msg)
	appendMsg(3, now, "ses_a", msg)

	// A second message with its own bill, including cache tokens.
	msg2 := core.Message{ID: "msg_2", SessionID: "ses_a", Role: core.RoleAssistant, CreatedAt: now,
		Usage: &core.Usage{Input: 50, Output: 5, CacheRead: 20, CacheWrite: 2}}
	appendMsg(4, now, "ses_a", msg2)

	// Yesterday's spend does not belong to today.
	old := core.Message{ID: "msg_old", SessionID: "ses_a", Role: core.RoleAssistant,
		CreatedAt: now.Add(-24 * time.Hour), Usage: &core.Usage{Input: 999, Output: 999}}
	appendMsg(5, now.Add(-24*time.Hour), "ses_a", old)

	// Another project's spend is only visible to the all-tenant query.
	other := core.Message{ID: "msg_b", SessionID: "ses_b", Role: core.RoleAssistant, CreatedAt: now,
		Usage: &core.Usage{Input: 7, Output: 3}}
	appendMsg(1, now, "ses_b", other)

	got, err := st.TodayUsage(ctx, "prj_a")
	if err != nil {
		t.Fatal(err)
	}
	want := core.Usage{Input: 150, Output: 15, CacheRead: 20, CacheWrite: 2, Cost: 0.5}
	if got != want {
		t.Fatalf("project usage = %+v, want %+v", got, want)
	}

	all, err := st.TodayUsage(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	wantAll := core.Usage{Input: 157, Output: 18, CacheRead: 20, CacheWrite: 2, Cost: 0.5}
	if all != wantAll {
		t.Fatalf("all-tenant usage = %+v, want %+v", all, wantAll)
	}
}
