package session_test

import (
	"context"
	"os"
	"testing"
	"time"

	"copher/internal/core"
)

// A process that dies mid-turn leaves its sessions saying "running", and a child
// spawned for a delegation is never loaded again — it is out of the sidebar on
// purpose and nothing points at it once its parent's turn ended. Without a sweep
// those records keep claiming a spinner no client can dismiss; one crashed run in
// this project left a thousand of them.
//
// ReapZombies is that sweep. A record whose owner process is gone is closed, and a
// record whose owner is still alive and heartbeating is left alone — closing that
// one would stamp "interrupted" over work that is about to finish.
func TestReapZombiesClosesTurnsWhoseOwnerDied(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	dead := sessionRunning(t, e, "孤儿")
	// The claim names a pid that cannot be running: this test process's own pid
	// plus a large offset is never a live process we hold, and ownerLive refuses
	// pid <= 0, so 0 is the unambiguous "no owner" case.
	if err := e.st.SaveSessionOwner(ctx, dead.ID, 0, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// A session owned by a live parent process, still heartbeating. The manager
	// treats a claim held by *another* live pid as a run in flight, so use the
	// real pid of a process that exists but is not this one: the test binary's
	// parent is a convenient one. It must survive the sweep untouched.
	liveSid := sessionRunning(t, e, "别人在跑").ID
	other := os.Getppid()
	if err := e.st.SaveSessionOwner(ctx, liveSid, other, time.Now()); err != nil {
		t.Fatal(err)
	}

	n, err := e.mgr.ReapZombies(ctx)
	if err != nil {
		t.Fatalf("reap: %v", err)
	}
	if n < 1 {
		t.Fatalf("reaped %d sessions, want at least the orphaned one", n)
	}

	got, err := e.st.GetSession(ctx, dead.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status == core.StatusRunning || got.Status == core.StatusWaiting {
		t.Fatalf("orphaned session still says %q after the sweep", got.Status)
	}
	if got.LastTurnOutcome != core.TurnOutcomeFailed {
		t.Fatalf("orphaned session outcome = %q, want %q", got.LastTurnOutcome, core.TurnOutcomeFailed)
	}

	// The live owner's record is somebody else's turn in flight: the sweep must
	// not have touched it.
	alive, err := e.st.GetSession(ctx, liveSid)
	if err != nil {
		t.Fatal(err)
	}
	if alive.Status != core.StatusRunning {
		t.Fatalf("a session with a live owner was reaped: status %q", alive.Status)
	}
}

// sessionRunning writes a session record that claims a turn is open, without an
// actor behind it — the state a killed process leaves in the database.
func sessionRunning(t *testing.T, e *env, title string) core.Session {
	t.Helper()
	now := time.Now().UTC()
	s := core.Session{
		ID:        "ses_reap_" + title,
		Title:     title,
		Agent:     "build",
		Status:    core.StatusRunning,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := e.st.CreateSession(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s
}
