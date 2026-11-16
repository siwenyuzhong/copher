package main

import (
	"context"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"copher/internal/core"
	"copher/internal/session"
)

// The page's busy flag is a mirror of the session, and every way it can be
// wrong used to make the stop key and the interjection reach nobody: a queued
// prompt picked up after the watched turn ended, a compaction holding the
// session, or a tab opened while a run was already in flight. These tests keep
// the actor as the authority.

// heldRun is a turn that starts and stays started until the session lets go.
type heldRun struct {
	arrived chan string
	release chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func newHeldRun() *heldRun {
	return &heldRun{arrived: make(chan string, 4), release: make(chan struct{}), stopped: make(chan struct{})}
}

func (r *heldRun) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.arrived <- p.Text
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		r.once.Do(func() { close(r.stopped) })
		return ctx.Err()
	}
}

// gateRun starts one turn at a time and lets each go on its own signal, so a
// queued prompt can be watched taking over from the one before it.
type gateRun struct {
	starts   chan string
	releases chan struct{}
}

func (r *gateRun) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.starts <- p.Text
	select {
	case <-r.releases:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stalledCompactor is a /compact that never returns on its own — the shape that
// used to leave a conversation parked behind a summarizer with no deadline.
type stalledCompactor struct {
	started chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func (c *stalledCompactor) Run(ctx context.Context, h core.Host, p core.Prompt) error { return nil }

func (c *stalledCompactor) Compact(ctx context.Context, h core.Host) error {
	close(c.started)
	<-ctx.Done()
	c.once.Do(func() { close(c.stopped) })
	return ctx.Err()
}

func armedSession(t *testing.T, m *fullModel) *session.Actor {
	t.Helper()
	if err := m.ensureSession(); err != nil {
		t.Fatalf("ensureSession: %v", err)
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	return act
}

func waitClosed(t *testing.T, ch <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal(why)
	}
}

func waitText(t *testing.T, ch <-chan string, why string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal(why)
	}
}

func waitFor(t *testing.T, ok func() bool, why string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(why)
}

// Esc asks the session, not the mirror. The mirror can be false while a run is
// in flight — a queued turn, a quest round, a tab opened mid-turn — and that was
// exactly the state in which pressing Esc did nothing at all.
func TestEscapeReachesARunTheMirrorDoesNotKnow(t *testing.T) {
	m := appModel(t)
	r := newHeldRun()
	m.app.Sessions.SetRunner(r)
	t.Cleanup(func() { close(r.release) })
	act := armedSession(t, m)

	if err := act.Prompt(context.Background(), core.Prompt{ID: "head", Text: "一直在跑的任务"}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitText(t, r.arrived, "the run never reached the runner")

	// The page believes the conversation is idle: no startTurn here saw the run.
	m.busy = false
	m.Update(tea.KeyMsg{Type: tea.KeyEscape})
	waitClosed(t, r.stopped, "Esc never reached a run the page thought was idle")
}

// A message typed into that same page has to be handed to the running turn. It
// used to be queued behind it, which is the interjection going nowhere.
func TestSteerTreatsAnInvisibleRunAsARun(t *testing.T) {
	m := appModel(t)
	r := newHeldRun()
	m.app.Sessions.SetRunner(r)
	t.Cleanup(func() { close(r.release) })
	act := armedSession(t, m)

	if err := act.Prompt(context.Background(), core.Prompt{ID: "head", Text: "长任务"}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	waitText(t, r.arrived, "the run never reached the runner")

	m.busy = false
	m.steerTurn("先把测试跑完再改")
	waitFor(t, func() bool { return len(act.Steers()) == 1 }, "the interjection never reached the running turn")
	if got := act.Inbox(); len(got) != 0 {
		t.Fatalf("the interjection became a queued turn: %+v", got)
	}
	if !m.busy {
		t.Fatal("steering a live run should leave the mirror saying the session is busy")
	}
}

// A compaction holds the session like a turn does, and Esc has to end it. The
// cancel handle used to be a no-op, so Interrupt reported success and the fold
// kept going with no deadline.
func TestEscapeEndsAStalledCompaction(t *testing.T) {
	m := appModel(t)
	c := &stalledCompactor{started: make(chan struct{}), stopped: make(chan struct{})}
	m.app.Sessions.SetRunner(c)
	act := armedSession(t, m)

	if err := act.Compact(context.Background()); err != nil {
		t.Fatalf("compact: %v", err)
	}
	waitClosed(t, c.started, "the compaction never started")

	m.busy = false
	m.Update(tea.KeyMsg{Type: tea.KeyEscape})
	waitClosed(t, c.stopped, "Esc did not cancel the compaction")
}

// The watcher belongs to the session, not to one turn. A queued prompt starts
// as the previous turn ends, and handing off on that idle left the new turn
// running with no screen — and Esc gated on a page that had called it over.
func TestTurnWatcherRidesThroughAQueuedPrompt(t *testing.T) {
	m := appModel(t)
	r := &gateRun{starts: make(chan string, 4), releases: make(chan struct{})}
	m.app.Sessions.SetRunner(r)
	ctx := context.Background()
	meta, err := m.app.Sessions.Create(ctx, session.CreateInput{
		Agent: m.app.Cfg.DefaultAgent, Model: m.app.Cfg.Model,
	})
	if err != nil {
		t.Fatal(err)
	}
	act, err := m.app.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("could not subscribe")
	}
	t.Cleanup(func() { act.Unsubscribe(sub) })
	sink := &recSink{}
	go watchTurn(sink, act, sub)

	if err := act.Prompt(ctx, core.Prompt{ID: "p1", Text: "第一回合"}); err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	waitText(t, r.starts, "the first turn never started")
	if err := act.Prompt(ctx, core.Prompt{ID: "p2", Text: "排队的第二回合"}); err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	waitFor(t, func() bool { return len(act.Inbox()) == 1 }, "the second prompt never queued")

	r.releases <- struct{}{} // the first turn ends; finishRun starts the queued one
	waitText(t, r.starts, "the queued turn never started")

	// Give the watcher several frames of the old behaviour's handoff window.
	time.Sleep(150 * time.Millisecond)
	sink.mu.Lock()
	for _, msg := range sink.messages {
		if _, done := msg.(turnDoneMsg); done {
			sink.mu.Unlock()
			t.Fatal("the watcher handed off while the queued turn was still running")
		}
	}
	sink.mu.Unlock()

	r.releases <- struct{}{}
	sink.awaitMsg(t, func(x tea.Msg) bool { _, done := x.(turnDoneMsg); return done },
		"the watcher never finished after the last turn ended")
}

// The status the session writes is what keeps the mirror from drifting, and it
// is routed to the tab that owns that session.
func TestSessionStatusMessageKeepsTheMirrorHonest(t *testing.T) {
	sid, routed := msgSID(sessionStatusMsg{sid: "ses_x", busy: true})
	if !routed || sid != "ses_x" {
		t.Fatalf("sessionStatusMsg is not routed to its session: %q %v", sid, routed)
	}
	m := appModel(t)
	m.Update(sessionStatusMsg{sid: m.sid, busy: true})
	if !m.busy {
		t.Fatal("a running session did not set the mirror")
	}
	m.Update(sessionStatusMsg{sid: "ses_other", busy: false})
	if !m.busy {
		t.Fatal("another session's status moved this tab")
	}
	m.Update(sessionStatusMsg{sid: m.sid, busy: false})
	if m.busy {
		t.Fatal("an idle session left the mirror saying busy")
	}
}
