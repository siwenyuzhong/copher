package agent_test

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
)

// The 「立即」 button is the timed force with the patience removed: a steer is
// waiting, the step will not reach a boundary, and the person asks for it to be
// adopted now rather than after limits.steerForceAfter. The window here is set
// far longer than the test could ever wait, so an adoption that arrives quickly
// can only have come from the force door — not the timer.
func TestForceSteerAdoptsImmediately(t *testing.T) {
	p := &driftProvider{stall: true, withTool: true, streamed: make(chan struct{}, 1)}
	f := forceHarness(t, 30*time.Second, p)
	glob := &holdGlob{started: make(chan struct{}, 1)}
	f.h.eng.Tools().Add(glob)
	ctx := context.Background()

	if err := f.a.Prompt(ctx, core.Prompt{ID: "prm_main", Text: "讲讲这个项目"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.streamed:
	case <-time.After(10 * time.Second):
		t.Fatal("the step never started streaming")
	}
	if err := f.a.Prompt(ctx, core.Prompt{ID: "prm_steer", Text: "停，先看这个", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	// Prompt hands the steer to the actor's event loop; wait until it is on the
	// books before forcing, or ForceSteer races the mailbox and sees nothing.
	if _, ok := f.saw(t, core.EvInboxSteered); !ok {
		t.Fatal("the steer never landed in the running turn")
	}

	// A steer is waiting on a running turn: the button has something to force.
	if !f.a.ForceSteer() {
		t.Fatal("ForceSteer reported nothing to force while a steer waits on a running turn")
	}

	start := time.Now()
	ev, ok := f.saw(t, core.EvSteerForced)
	if !ok {
		t.Fatal("the immediate force never adopted the steer")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the force took %s to adopt, want immediate (the window is 30s)", elapsed)
	}
	// The record still says 「插话已强制采纳」 — the same durable line the timed
	// force writes, so the interface renders one thing for both doors.
	if data, _ := ev.Data.(map[string]any); data["sessionID"] != f.a.ID() {
		t.Fatalf("the forcing names %v, not this session", data["sessionID"])
	}
	waitIdle(t, f.a)

	if got := f.requestsWith(t, "停，先看这个"); got == 0 {
		t.Fatal("the next request was assembled without the steer")
	}
	if !hasUserMessage(f.a.Messages(), "停，先看这个") {
		t.Fatalf("the steer never became a message: %+v", rolesOf(f.a.Messages()))
	}
	// The stalled step's call never ran, exactly as the timed force leaves it.
	if n := glob.count(); n != 0 {
		t.Fatalf("the forced step ran %d call(s) it should have abandoned", n)
	}
	// The force is consumed: with the steer adopted there is nothing left to
	// force, so the button goes quiet rather than staying armed forever.
	if f.a.ForceSteer() {
		t.Fatal("ForceSteer still reports work after the steer was adopted")
	}
}

// With no running turn there is nothing to cut: the button must report false
// rather than closing a channel no watchdog will ever read.
func TestForceSteerNothingToForce(t *testing.T) {
	p := &driftProvider{finishAfter: 50 * time.Millisecond, streamed: make(chan struct{}, 1)}
	f := forceHarness(t, 30*time.Second, p)
	if f.a.ForceSteer() {
		t.Fatal("ForceSteer claimed work on an idle session with no steer")
	}
}
