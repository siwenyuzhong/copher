package session_test

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// heldRunner is a turn that does not end by itself. The waiting queue only exists
// while a run is in flight, so a runner that returned at once would drain the inbox
// before a restart could be simulated.
type heldRunner struct {
	mu      sync.Mutex
	seen    []string
	arrived chan string
	release chan struct{}
}

func newHeldRunner() *heldRunner {
	return &heldRunner{arrived: make(chan string, 16), release: make(chan struct{})}
}

func (r *heldRunner) Run(ctx context.Context, h core.Host, p core.Prompt) error {
	r.mu.Lock()
	r.seen = append(r.seen, p.Text)
	r.mu.Unlock()
	r.arrived <- p.Text
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *heldRunner) prompts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.seen...)
}

// next blocks until a prompt reaches the runner. A recovery that quietly did nothing
// has to fail the test rather than hang it, so every wait here is bounded.
func (r *heldRunner) next(t *testing.T) string {
	t.Helper()
	select {
	case s := <-r.arrived:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("no prompt reached the runner")
	}
	return ""
}

// quiet asserts the runner is handed nothing, which is the only way to tell a queue
// that stayed put from one that was silently run again.
func (r *heldRunner) quiet(t *testing.T) {
	t.Helper()
	select {
	case s := <-r.arrived:
		t.Fatalf("unexpected prompt reached the runner: %q", s)
	case <-time.After(300 * time.Millisecond):
	}
}

// inboxWaits polls the queue until it holds want prompts, and returns it.
func inboxWaits(t *testing.T, a *session.Actor, want int) []core.Prompt {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := a.Inbox()
		if len(got) == want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("inbox holds %d prompt(s), want %d", len(got), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// queueRecords is the log a new process reads: the last record written for each
// prompt id, keyed by id.
func queueRecords(t *testing.T, e *env, sid string) map[string]map[string]any {
	t.Helper()
	events, err := e.st.InboxEvents(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, ev := range events {
		data, _ := ev.Data.(map[string]any)
		promptID, _ := data["promptID"].(string)
		if promptID == "" {
			continue
		}
		merged := map[string]any{"type": ev.Type}
		for k, v := range data {
			merged[k] = v
		}
		out[promptID] = merged
	}
	return out
}

func notices(t *testing.T, e *env, sid string) string {
	t.Helper()
	events, err := e.st.Events(context.Background(), sid, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range events {
		if ev.Type != core.EvNotice {
			continue
		}
		data, _ := ev.Data.(map[string]any)
		if text, _ := data["text"].(string); text != "" {
			out = append(out, text)
		}
	}
	return strings.Join(out, "\n")
}

// The queue lived in memory, so a prompt the user had already pressed enter for used
// to vanish with the process. The assertions are made against the store as well as the
// actor: the durable record is the only thing a later process can read back, and the
// prompt's own text has to travel with it.
func TestQueuedPromptsComeBackAfterARestart(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	before := newHeldRunner()
	e.mgr.SetRunner(before)
	a := e.create(t, core.ModeDefault)

	head := core.Prompt{ID: "head", Text: "the turn that was in flight"}
	if err := a.Prompt(ctx, head); err != nil {
		t.Fatal(err)
	}
	if got := before.next(t); got != head.Text {
		t.Fatalf("running prompt = %q, want %q", got, head.Text)
	}
	waiting := []core.Prompt{
		{ID: "q1", Text: "second"},
		{ID: "q2", Text: "third"},
		{ID: "q3", Text: "about to be cancelled"},
	}
	for _, p := range waiting {
		if err := a.Prompt(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	inboxWaits(t, a, len(waiting))
	if !a.CancelQueued("q3") {
		t.Fatal("a queued prompt was not cancellable")
	}

	records := queueRecords(t, e, a.ID())
	for _, p := range waiting[:2] {
		rec, ok := records[p.ID]
		if !ok {
			t.Fatalf("%s was never recorded in the queue", p.ID)
		}
		if rec["type"] != core.EvInboxEnqueued {
			t.Fatalf("%s recorded as %v, want an enqueue", p.ID, rec["type"])
		}
		saved, _ := rec["prompt"].(map[string]any)
		if text, _ := saved["text"].(string); text != p.Text {
			t.Fatalf("%s: the queue record carries %q instead of the prompt text, so no process could run it again",
				p.ID, text)
		}
	}
	if rec, ok := records["q3"]; !ok || rec["cancelled"] != true {
		t.Fatalf("q3: the cancellation is not in the log (%v), so recovery would resurrect a prompt the user withdrew", rec)
	}
	if _, ok := records["head"]; ok {
		t.Fatal("the prompt that went straight into a run was logged as queued, so it would run twice")
	}

	// What a killed process looks like from the outside: the actor is stopped with its
	// run still open, and nothing gets the chance to hand the queue onward.
	e.mgr.Close()

	after := newHeldRunner()
	mgr := restart(t, e)
	mgr.SetRunner(after)
	b, err := mgr.Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got := after.next(t); got != "second" {
		t.Fatalf("recovered head = %q, want the prompt that was waiting first", got)
	}
	restored := inboxWaits(t, b, 1)
	if restored[0].ID != "q2" || restored[0].Text != "third" {
		t.Fatalf("recovered queue = %+v, want the third prompt in its old place", restored)
	}
	if got := after.prompts(); !reflect.DeepEqual(got, []string{"second"}) {
		t.Fatalf("runner saw %v, want only the queue in order", got)
	}
	joined := notices(t, e, a.ID())
	if !strings.Contains(joined, "2 queued prompt(s) came back") {
		t.Fatalf("no notice tells the reader where the queue came from: %q", joined)
	}

	// A client that re-sends what it queued before the connection dropped must not be
	// charged for a second copy of a prompt that is already waiting.
	if err := b.Prompt(ctx, core.Prompt{ID: "q2", Text: "third, resent"}); err != nil {
		t.Fatal(err)
	}
	after.quiet(t)
	if got := b.Inbox(); len(got) != 1 || got[0].Text != "third" {
		t.Fatalf("queue after a resend = %+v, want the one original copy", got)
	}

	close(after.release)
	if err := b.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := after.prompts(); !reflect.DeepEqual(got, []string{"second", "third"}) {
		t.Fatalf("runner saw %v, want the recovered queue run once each in order", got)
	}

	// Consumed is the other half of the record: without it, every restart after this
	// one would run the same prompts again.
	third := newHeldRunner()
	mgr3 := restart(t, e)
	mgr3.SetRunner(third)
	c, err := mgr3.Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	third.quiet(t)
	if got := c.Inbox(); len(got) != 0 {
		t.Fatalf("a restarted process re-queued prompts that already ran: %+v", got)
	}
}

// Two kinds of record cannot become a turn again: one written before the queue carried
// its text, and one the dead turn had already read. Recovery has to leave both out
// rather than invent a prompt or run a step twice.
func TestRecoverySkipsQueueRecordsItCannotReplay(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	a := e.create(t, core.ModeDefault)

	a.Save(core.EvInboxEnqueued, map[string]any{"sessionID": a.ID(), "promptID": "legacy", "queued": 1})
	a.Save(core.EvInboxSteered, map[string]any{
		"sessionID": a.ID(), "promptID": "steer1",
		"prompt": core.Prompt{ID: "steer1", Text: "use the table-driven form"},
	})
	a.Save(core.EvInboxEnqueued, map[string]any{
		"sessionID": a.ID(), "promptID": "read",
		"prompt": core.Prompt{ID: "read", Text: "already folded into the turn"},
	})
	a.Save(core.EvInboxInjected, map[string]any{
		"sessionID": a.ID(), "prompts": 1, "promptIDs": []string{"read"}, "inTurn": true,
	})

	// No runner is attached, so a recovered queue stays where it was put: the actor
	// refuses to spend prompts it has nowhere to send, rather than consuming a user's
	// text to report that no engine is listening.
	b, err := restart(t, e).Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	got := b.Inbox()
	if len(got) != 1 || got[0].ID != "steer1" || got[0].Text != "use the table-driven form" {
		t.Fatalf("recovered queue = %+v, want only the steer whose turn died", got)
	}
	if joined := notices(t, e, a.ID()); !strings.Contains(joined, "1 queued prompt(s) came back") {
		t.Fatalf("the notice does not count what came back: %q", joined)
	}
}

// A prompt that was waiting when the process died keeps the session busy once it is
// back, because a client that asks whether it can send more must not be told yes while
// two turns are already lined up.
func TestARestartedSessionIsBusyWhileItsQueueWaits(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	before := newHeldRunner()
	e.mgr.SetRunner(before)
	a := e.create(t, core.ModeDefault)

	if err := a.Prompt(ctx, core.Prompt{ID: "head", Text: "running"}); err != nil {
		t.Fatal(err)
	}
	before.next(t)
	for _, p := range []core.Prompt{{ID: "q1", Text: "waiting"}, {ID: "q2", Text: "waiting too"}} {
		if err := a.Prompt(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	inboxWaits(t, a, 2)
	e.mgr.Close()

	runner := newHeldRunner()
	mgr := restart(t, e)
	mgr.SetRunner(runner)
	b, err := mgr.Get(ctx, a.ID())
	if err != nil {
		t.Fatal(err)
	}
	if got := runner.next(t); got != "waiting" {
		t.Fatalf("started prompt = %q, want the recovered head", got)
	}
	idle := make(chan error, 1)
	go func() { idle <- b.WaitIdle(ctx) }()
	select {
	case err := <-idle:
		t.Fatalf("the session said it was idle with a recovered prompt still queued: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	close(runner.release)
	if got := runner.next(t); got != "waiting too" {
		t.Fatalf("second prompt = %q", got)
	}
	if err := <-idle; err != nil {
		t.Fatal(err)
	}
}

// A prompt that is only an @mention of a background skill must not wait behind
// the current turn. The desktop has no TUI-side interception; without the
// manager hook it lands in the inbox and the "watch progress now" request is
// answered only after the work it asked about has finished.
func TestInstantSkillPromptBypassesInbox(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	runner := newHeldRunner()
	e.mgr.SetRunner(runner)
	called := make(chan string, 2)
	e.mgr.SetInstantSkill(func(_ context.Context, _ core.Host, text string) bool {
		if strings.TrimSpace(text) == "@watch-task" {
			called <- text
			return true
		}
		return false
	})
	a := e.create(t, core.ModeDefault)

	if err := a.Prompt(ctx, core.Prompt{ID: "head", Text: "running"}); err != nil {
		t.Fatal(err)
	}
	runner.next(t)
	if err := a.Prompt(ctx, core.Prompt{ID: "watch", Text: "@watch-task"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("instant-skill hook was never called")
	}
	if got := a.Inbox(); len(got) != 0 {
		t.Fatalf("instant skill prompt must not enter the inbox, got %d", len(got))
	}
	runner.quiet(t)
}
