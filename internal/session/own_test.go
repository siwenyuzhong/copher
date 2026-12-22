package session_test

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// liveForeignPid starts a child that stays alive for the test, so a claim written
// under its pid reads as a turn running in another process. The child is reaped on
// cleanup.
func liveForeignPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a child process: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// deadForeignPid returns the pid of a child that has been killed and reaped, so a
// claim under it reads as a process that died mid-turn.
func deadForeignPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a child process: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return pid
}

// openRunningSession leaves the record exactly as a process killed mid-turn would:
// status running and an assistant message with a half-streamed part.
func openRunningSession(t *testing.T, e *env) *session.Actor {
	t.Helper()
	a := e.create(t, core.ModeDefault)
	a.SetStatus(core.StatusRunning)
	a.AppendMessage(&core.Message{
		ID:   "a1",
		Role: core.RoleAssistant,
		Parts: []*core.Part{
			{ID: "a1t", Type: "text", Text: "half an answer", State: core.StateStreaming},
		},
	})
	return a
}

// The reported bug: opening a session whose turn is running in another process
// (the CLI while the desktop looks on) must not "recover" it. The open parts belong
// to a live run, so the loader watches instead of stamping them interrupted.
func TestLiveForeignOwnerIsObservedNotReconciled(t *testing.T) {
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
		t.Fatal("a session with a live foreign owner was not put into observer mode")
	}
	if got := b.Meta().Status; got != core.StatusRunning {
		t.Errorf("observed status = %q, want it left running", got)
	}
	part := findPart(t, findMessage(t, b.Messages(), "a1").Parts, "a1t")
	if part.State != core.StateStreaming {
		t.Errorf("a live turn's part was closed to %q while its owner still runs", part.State)
	}
	// Nothing was written back: observing is read-only.
	stored, err := e.st.GetSession(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != core.StatusRunning {
		t.Errorf("persisted status changed to %q while observing", stored.Status)
	}
}

// A claim whose process is gone is a turn that died: the loader recovers it.
func TestDeadForeignOwnerIsReconciled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := openRunningSession(t, e)
	if err := e.st.SaveSessionOwner(ctx, a.ID(), deadForeignPid(t), time.Now()); err != nil {
		t.Fatal(err)
	}

	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if b.Observing() {
		t.Fatal("a dead owner's session was left observing instead of recovered")
	}
	if got := b.Meta().Status; got != core.StatusIdle {
		t.Errorf("recovered status = %q, want idle", got)
	}
	assistant := findMessage(t, b.Messages(), "a1")
	if assistant.Error != session.InterruptedNote {
		t.Errorf("turn error = %q, want the interruption recorded", assistant.Error)
	}
}

// A live pid whose heartbeat went quiet is treated as gone: a wedged owner must not
// keep a session watching forever.
func TestStaleHeartbeatIsReconciled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := openRunningSession(t, e)
	pid := liveForeignPid(t)
	if err := e.st.SaveSessionOwner(ctx, a.ID(), pid, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if b.Observing() {
		t.Fatal("a stale heartbeat was treated as a live owner")
	}
	if got := b.Meta().Status; got != core.StatusIdle {
		t.Errorf("status = %q, want idle after a stale claim was recovered", got)
	}
}

// While observing, the durable events the owner writes are relayed onto the bus and
// folded into the snapshot, so a watching client sees the turn move.
func TestObserverRelaysTheOwnersProgress(t *testing.T) {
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
	sub, _, ok := b.Subscribe(0)
	if !ok {
		t.Fatal("could not subscribe to the observed session")
	}
	defer b.Unsubscribe(sub)

	// The owner finishes the half-streamed part and writes it durably.
	seq, err := e.st.LastSeq(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	done := &core.Message{
		ID:          "a1",
		SessionID:   a.ID(),
		Role:        core.RoleAssistant,
		CompletedAt: time.Now().UTC(),
		Parts: []*core.Part{
			{ID: "a1t", Type: "text", Text: "the whole answer", State: core.StateDone},
		},
	}
	if err := e.st.AppendEvent(ctx, a.ID(), core.Event{
		Seq: seq + 1, Type: core.EvMessageUpdated, Time: time.Now().UTC(), Data: done,
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(4 * time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Type != core.EvMessageUpdated {
				continue
			}
			part := findPart(t, findMessage(t, b.Messages(), "a1").Parts, "a1t")
			if part.State != core.StateDone {
				t.Errorf("observed snapshot not updated: part state = %q", part.State)
			}
			return
		case <-deadline:
			t.Fatal("the owner's progress was never relayed to the watcher")
		}
	}
}

// When the owner ends, the observer hands the session back: a turn left open is
// recovered, and the actor stops observing.
func TestObserverTakesOverWhenOwnerEnds(t *testing.T) {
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
	// The owner dies without releasing: the claim goes stale to the probe.
	if err := e.st.ReleaseSessionOwner(ctx, a.ID(), pid); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for b.Observing() {
		if time.Now().After(deadline) {
			t.Fatal("the observer never took the session back after the owner ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := b.Meta().Status; got != core.StatusIdle {
		t.Errorf("status after takeover = %q, want idle", got)
	}
	if findMessage(t, b.Messages(), "a1").Error != session.InterruptedNote {
		t.Error("the open turn was not recovered after the owner ended")
	}
}

// A session watched from another process cannot be prompted, compacted or rolled
// back here: the work belongs to the owner.
func TestMutationsRefusedWhileObserving(t *testing.T) {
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
	if err := b.Prompt(ctx, core.Prompt{Text: "do something"}); err != session.ErrForeignBusy {
		t.Errorf("Prompt error = %v, want ErrForeignBusy", err)
	}
	if _, err := b.Undo(ctx, false); err != session.ErrForeignBusy {
		t.Errorf("Undo error = %v, want ErrForeignBusy", err)
	}
}

// A turn that finished cleanly while another process loads it must not be mistaken
// for one that died: the freshest record, not the stale load, is what reconcile judges.
func TestCleanFinishDuringLoadIsNotInterrupted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.create(t, core.ModeDefault)
	// The record says running, but every part is already complete — an owner that
	// finished its turn and whose idle status write is the only thing pending.
	a.SetStatus(core.StatusRunning)
	a.AppendMessage(&core.Message{
		ID:          "a1",
		Role:        core.RoleAssistant,
		CompletedAt: time.Now().UTC(),
		Parts: []*core.Part{
			{ID: "a1t", Type: "text", Text: "done", State: core.StateDone},
		},
	})
	// No claim: the owner released it on the way out.

	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if b.Observing() {
		t.Fatal("a session with no claim should not observe")
	}
	if findMessage(t, b.Messages(), "a1").Error == session.InterruptedNote {
		t.Error("a cleanly finished turn was stamped interrupted")
	}
}
