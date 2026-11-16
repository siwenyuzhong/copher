package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// holdRun is a turn that starts and stays started: the interjection only lands
// in the actor's steer list while a run is in flight, and a test that let the
// real runner finish would race the very state it is checking.
type holdRun struct {
	arrived chan string
	release chan struct{}
}

func (r *holdRun) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.arrived <- p.Text
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// steerFixture puts the session into the state a /steer makes: one turn in
// flight, one interjection handed to it, one prompt waiting behind it.
func steerFixture(t *testing.T) (*fullModel, *session.Actor, *holdRun) {
	t.Helper()
	m := appModel(t)
	r := &holdRun{arrived: make(chan string, 8), release: make(chan struct{})}
	m.app.Sessions.SetRunner(r)
	t.Cleanup(func() { close(r.release) })

	ctx := context.Background()
	if err := m.ensureSession(); err != nil {
		t.Fatalf("ensureSession: %v", err)
	}
	act, err := m.app.Sessions.Get(ctx, m.sid)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := act.Prompt(ctx, core.Prompt{ID: "head", Text: "跑起来的回合"}); err != nil {
		t.Fatalf("head prompt: %v", err)
	}
	select {
	case <-r.arrived:
	case <-time.After(3 * time.Second):
		t.Fatal("the turn never reached the runner")
	}
	if err := act.Prompt(ctx, core.Prompt{ID: "st", Text: "慢一点，先把测试跑完", Delivery: "steer"}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	if err := act.Prompt(ctx, core.Prompt{ID: "qu", Text: "顺便改下 README", Delivery: "queue"}); err != nil {
		t.Fatalf("queue: %v", err)
	}
	// The actor loop lands these asynchronously.
	deadline := time.Now().Add(3 * time.Second)
	for (len(act.Steers()) != 1 || len(act.Inbox()) != 1) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(act.Steers()) != 1 || len(act.Inbox()) != 1 {
		t.Fatalf("the holding area never settled: steers=%d inbox=%d", len(act.Steers()), len(act.Inbox()))
	}
	return m, act, r
}

// An interjection goes into the turn already running and is read at the next
// step boundary, so it leaves no message behind until then. Nothing said the
// wait was happening — the text vanished the moment it was sent, which reads
// exactly like it having been dropped.
func TestPendingPanelShowsTheWait(t *testing.T) {
	m, act, _ := steerFixture(t)
	m.refreshPending()

	panel := m.pendingPanel()
	if panel == "" {
		t.Fatal("a steer and a queued prompt produced no waiting area")
	}
	plain := ansi.Strip(panel)
	for _, want := range []string{"插话待读 1", "排队 1", "慢一点，先把测试跑完", "顺便改下 README"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("the waiting area does not say %q:\n%s", want, plain)
		}
	}
	// The two kinds wait for different things and one of them cannot be taken
	// back; collapsing them into "排队中" would lie about the interjection.
	if !strings.Contains(plain, "/cancel") {
		t.Fatalf("the queued row never says it can be cancelled:\n%s", plain)
	}

	// The engine reads the steer at a step boundary; the wait is over and the
	// panel must stop claiming it.
	if got := act.TakeSteers(); len(got) != 1 {
		t.Fatalf("TakeSteers = %d, want the one steer", len(got))
	}
	m.refreshPending()
	plain = ansi.Strip(m.pendingPanel())
	if strings.Contains(plain, "插话待读") {
		t.Fatalf("a read steer is still reported as waiting:\n%s", plain)
	}
	if !strings.Contains(plain, "排队 1") {
		t.Fatalf("the prompt still queued went missing:\n%s", plain)
	}

	// Nothing waiting, nothing drawn.
	if m.runCommand("/cancel 1") != "done" {
		t.Fatal("/cancel is not a command")
	}
	m.refreshPending()
	if got := m.pendingPanel(); got != "" {
		t.Fatalf("an empty holding area still draws:\n%s", got)
	}
}

// /cancel reaches the queue and nothing else. A steer is inside the turn, and a
// prompt the turn has already taken up cannot be withdrawn by anybody.
func TestCancelReachesOnlyTheQueue(t *testing.T) {
	m, act, _ := steerFixture(t)

	// With no argument it lists what can be dropped, by the number it asks for.
	m.runCommand("/cancel")
	if got := ansi.Strip(strings.Join(blockBodies(m.messages), "\n")); !strings.Contains(got, "1. 顺便改下 README") {
		t.Fatalf("/cancel never listed the queued prompt: %q", got)
	}
	if len(act.Inbox()) != 1 {
		t.Fatal("listing the queue must not consume it")
	}

	m.runCommand("/cancel 1")
	if len(act.Inbox()) != 0 {
		t.Fatalf("the queued prompt survived /cancel: %+v", act.Inbox())
	}
	if len(act.Steers()) != 1 {
		t.Fatalf("/cancel reached into the running turn: %+v", act.Steers())
	}

	// The steer is not addressable by number, and pointing at it by id says so
	// rather than reporting a cancel that did not happen.
	m.runCommand("/cancel st")
	if len(act.Steers()) != 1 {
		t.Fatalf("an interjection was withdrawn: %+v", act.Steers())
	}
}

// The waiting area is chrome the frame has to pay for, and the frame has to come
// out exactly the height of the screen however much is waiting: bubbletea drops
// the first lines of an over-tall frame, which would move every row a mouse
// click is mapped to.
func TestWaitAreaKeepsTheFrameToScreenHeight(t *testing.T) {
	m, act, _ := steerFixture(t)
	m.refreshPending()
	if m.pendingPanel() == "" {
		t.Fatal("nothing was waiting")
	}
	want := lipgloss.Height(m.View())

	// The plan is on screen too, so both panels compete for the same rows.
	m.tasks = []core.Task{{ID: "t1", Subject: "写测试", Status: core.TaskDoing}}
	if got := lipgloss.Height(m.View()); got != want {
		t.Fatalf("adding the plan beside the wait changed the frame to %d rows, was %d", got, want)
	}

	if act.TakeSteers(); len(act.Steers()) != 0 {
		t.Fatal("the steer was not taken")
	}
	m.refreshPending()
	if got := lipgloss.Height(m.View()); got != want {
		t.Fatalf("the frame is %d rows after the wait ended, was %d", got, want)
	}
}

// A send made into a running turn becomes a user message in the transcript,
// and the running turn draws under it: the work has to pass the line and keep
// arriving below, not stay pinned above a line that never moves.
func TestSteerEchoLandsAboveTheRunningTurn(t *testing.T) {
	m := appModel(t)
	r := &holdRun{arrived: make(chan string, 4), release: make(chan struct{})}
	m.app.Sessions.SetRunner(r)
	defer close(r.release)
	if err := m.ensureSession(); err != nil {
		t.Fatalf("ensureSession: %v", err)
	}
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := act.Prompt(context.Background(), core.Prompt{ID: "head", Text: "跑起来的回合"}); err != nil {
		t.Fatalf("head: %v", err)
	}
	<-r.arrived

	m.busy = true
	m.liveTrail = []turnSeg{{kind: "tool", text: "正在跑的工具"}}
	m.steerTurn("慢一点")
	// The echo is a normal user message, not a transient line in chrome.
	plain := ansi.Strip(transcriptText(m))
	if !strings.Contains(plain, "You ›") || !strings.Contains(plain, "慢一点") {
		t.Fatalf("the interjection did not land in the transcript as a user message: %q", plain)
	}
	view := ansi.Strip(m.View())
	iMsg := strings.Index(view, "慢一点")
	iRun := strings.Index(view, "正在跑的工具")
	if iMsg < 0 || iRun < 0 || iMsg > iRun {
		t.Fatalf("the running turn must draw under the interjection: msg=%d run=%d\n%s", iMsg, iRun, view)
	}

	// The runtime's own notice that the holding area moved reaches the frame.
	// The actor's loop lands a steer asynchronously, so this is the same refresh
	// a real event triggers, retried until the wait becomes visible rather than a
	// snapshot taken at one unlucky moment.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m.Update(pendingMsg{sid: m.sid})
		if len(m.pendSteers) == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("pendingMsg never reread the holding area: %+v", m.pendSteers)
}

func blockBodies(in []tb) []string {
	out := make([]string, 0, len(in))
	for _, b := range in {
		out = append(out, b.body)
	}
	return out
}

// A parked tab is not on screen and the strip routes a watcher's message by the
// session it names; pendingMsg has to be one of those.
func TestPendingMsgIsRoutedBySession(t *testing.T) {
	sid, routed := msgSID(pendingMsg{sid: "ses_x"})
	if !routed || sid != "ses_x" {
		t.Fatalf("pendingMsg is not routed to its session: %q %v", sid, routed)
	}
	var _ tea.Msg = pendingMsg{}
}
