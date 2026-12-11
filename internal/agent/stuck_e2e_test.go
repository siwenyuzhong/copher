package agent_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/tool"
)

// deafTool ignores its context entirely. It is the shape of the real thing that
// made a turn look dead: an MCP server that stopped answering, a codemode sandbox
// wedged on a syscall, a shell whose process group could not be signalled. The
// per-call ceiling is a deadline on the context, so nothing here can end it from
// outside — which is exactly the question the test asks: can the person still
// stop the turn, and can the session still be talked to afterwards?
type deafTool struct {
	name    string
	release chan struct{}
	started chan struct{}
	once    sync.Once
}

func (d *deafTool) Name() string            { return d.name }
func (d *deafTool) Description() string     { return "ignores cancellation" }
func (d *deafTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (d *deafTool) Mutating() bool          { return false }
func (d *deafTool) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (d *deafTool) Untimed() bool { return true }

func (d *deafTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	d.once.Do(func() { close(d.started) })
	<-d.release
	return tool.Result{Output: "finished after everyone stopped waiting"}, nil
}

// heedfulTool is the same call done the way every tool in this repository is
// written: it stops when its context stops. It is the control — if the stop
// button works against this one, the harness is telling the truth.
type heedfulTool struct {
	name    string
	started chan struct{}
	once    sync.Once
}

func (h *heedfulTool) Name() string            { return h.name }
func (h *heedfulTool) Description() string     { return "stops when told" }
func (h *heedfulTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (h *heedfulTool) Mutating() bool          { return false }
func (h *heedfulTool) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (h *heedfulTool) Untimed() bool { return true }

func (h *heedfulTool) Execute(ctx context.Context, _ *tool.Env, _ json.RawMessage) (tool.Result, error) {
	h.once.Do(func() { close(h.started) })
	<-ctx.Done()
	return tool.Result{}, ctx.Err()
}

// A tool that ignores its context is the one failure mode a deadline cannot fix.
// What the person is owed is not that the call ends — nobody can end it — but
// that the page stops claiming the turn is still going and that the stop button
// answers. This reproduces the report: "工具执行超时的任务页面就卡死了，插话进不去、
// 中止按钮停不了".
//
// The failure was a chain with no abandon in it: runTool's ceiling is only a
// deadline on the context (tools.go:1212-1216 says so on purpose), runToolSteered
// registers a cancel (tools.go:1174-1193), and runTools waits on the wave's
// Wait, so a tool that never reads its context kept the turn's run goroutine
// alive and finishRun was never reached. At the actor level Interrupt only calls
// r.cancel() (actor.go:909-922) and waits for cmdRunDone (actor.go:682-690),
// which a blocked goroutine never sends — so the status stayed "running".
//
// The fix is the abandon guard in awaitTool (tools.go): the call runs in its own
// goroutine and the engine stops waiting on it once its clock plus a grace has
// passed, so the turn ends even though the tool never returned. This test is the
// regression guard for that.
func TestStopButtonEndsTheTurnWhenAToolIgnoresItsContext(t *testing.T) {
	h := newHarness(t)
	// The per-tool ceiling is long on purpose: this test is about the stop button,
	// not the ceiling. A wedged tool outlives its ceiling too in the field, but the
	// person pressing stop is the path the report is about, so make that the only
	// clock that fires.
	h.cfg.Limits.ToolTimeout = 10 * time.Minute
	h.cfg.Limits.TurnTimeout = 60 * time.Second

	deaf := &deafTool{name: "wedged", release: make(chan struct{}), started: make(chan struct{})}
	h.eng.Tools().Add(deaf)

	p := &scriptProvider{turns: []scriptTurn{
		{tool: "wedged", args: "{}"},
		{text: "done"},
	}}
	h.reg.Register(p, config.Provider{Type: "script", Models: []config.ModelConfig{{ID: "s1"}}})

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "wedged", Model: "script/s1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "跑那个卡住的东西"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-deaf.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the wedged tool never ran")
	}
	if st := a.Meta().Status; st != core.StatusRunning {
		t.Fatalf("status before the stop = %q, want running", st)
	}

	// What the person does when the page looks dead: press stop. It has to end the
	// turn within the abandon grace, not hang on the tool forever.
	if !a.Interrupt() {
		t.Fatal("the stop button reported nothing to stop")
	}
	stopAt := time.Now()
	// abandonGrace is 3s; allow a margin for the goroutine and actor loop.
	deadline := stopAt.Add(8 * time.Second)
	for time.Now().Before(deadline) && a.Meta().Status == core.StatusRunning {
		time.Sleep(10 * time.Millisecond)
	}
	if st := a.Meta().Status; st == core.StatusRunning {
		close(deaf.release)
		t.Fatalf("the page stays dead: status is still %q %s after the stop (the tool ignores its context and the turn is waiting on it)", st, time.Since(stopAt).Round(time.Millisecond))
	}

	// 插话 must get through too. A steer arrives as a prompt; after the stop the
	// session has to take a new one rather than refuse it or park it forever.
	close(deaf.release)
	time.Sleep(200 * time.Millisecond)
	if err := a.Prompt(ctx, core.Prompt{Text: "换个思路"}); err != nil {
		t.Fatalf("a prompt after the stop was refused: %v", err)
	}
	wait := time.Now().Add(5 * time.Second)
	for time.Now().Before(wait) && a.Meta().Status == core.StatusRunning {
		time.Sleep(10 * time.Millisecond)
	}
	if a.Meta().Status == core.StatusRunning {
		t.Fatal("the session cannot be talked to again after a stop")
	}
	if n := len(a.Inbox()); n != 0 {
		t.Fatalf("%d prompt(s) are stuck in the queue after a stop", n)
	}
}

// The control: the identical turn against a tool that watches its context ends
// as soon as the stop button is pressed. It proves the failure above is the
// wedged tool and not the harness failing to be interruptible at all.
func TestStopButtonEndsTheTurnWhenTheToolWatchesItsContext(t *testing.T) {
	h := newHarness(t)
	h.cfg.Limits.ToolTimeout = 60 * time.Second
	h.cfg.Limits.TurnTimeout = 60 * time.Second

	tool := &heedfulTool{name: "polite", started: make(chan struct{})}
	h.eng.Tools().Add(tool)

	p := &scriptProvider{turns: []scriptTurn{
		{tool: "polite", args: "{}"},
		{text: "done"},
	}}
	h.reg.Register(p, config.Provider{Type: "script", Models: []config.ModelConfig{{ID: "s1"}}})

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "polite", Model: "script/s1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: "跑那个听话的东西"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-tool.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the tool never ran")
	}
	if !a.Interrupt() {
		t.Fatal("the stop button reported nothing to stop")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && a.Meta().Status == core.StatusRunning {
		time.Sleep(10 * time.Millisecond)
	}
	if st := a.Meta().Status; st == core.StatusRunning {
		t.Fatal("even a tool that watches its context could not be stopped")
	}
	// A tool that returns during the grace must keep its honest "cancelled" exit,
	// not be relabelled as abandoned: the abandon guard only fires when the tool
	// is genuinely silent, so a well-behaved one is never reported as a mystery.
	if msgs := a.Messages(); len(msgs) > 0 {
		for _, p := range msgs[len(msgs)-1].Parts {
			if p.Tool != nil && p.Tool.Error != "" && strings.Contains(p.Tool.Error, "abandoned") {
				t.Fatalf("a tool that watched its context was reported as abandoned: %q", p.Tool.Error)
			}
		}
	}
}
