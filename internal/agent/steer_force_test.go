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
	"copher/internal/provider"
	"copher/internal/session"
	"copher/internal/tool"
)

// Steering is read at a step boundary, which is right up to the boundary that
// never arrives: one long stream, or one delegated call, holds the turn's
// attention for minutes while a message the person already sent sits unread.
// Forcing is the brake on that — the work that cannot reach the message is
// stopped, and the message goes in ahead of the next request.

// holdGlob is the built-in glob replaced by a call that runs until it is
// stopped, and counts the times it ran: a forced step must not leave a tool
// that looks answered when nothing executed it.
type holdGlob struct {
	mu      sync.Mutex
	runs    int
	started chan struct{}
	// sleep is how long a call holds for; zero holds until cancelled.
	sleep time.Duration
}

func (*holdGlob) Name() string        { return "glob" }
func (*holdGlob) Description() string { return "test stand-in" }
func (*holdGlob) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"}}}`)
}
func (*holdGlob) Mutating() bool                                      { return false }
func (*holdGlob) Authorize(json.RawMessage) (string, []string, error) { return "read", nil, nil }

func (g *holdGlob) Execute(ctx context.Context, _ *tool.Env, _ json.RawMessage) (tool.Result, error) {
	g.mu.Lock()
	g.runs++
	g.mu.Unlock()
	if g.started != nil {
		select {
		case g.started <- struct{}{}:
		default:
		}
	}
	if g.sleep > 0 {
		select {
		case <-time.After(g.sleep):
			return tool.Result{Output: "glob 跑完了"}, nil
		case <-ctx.Done():
			return tool.Result{}, ctx.Err()
		}
	}
	<-ctx.Done()
	return tool.Result{}, ctx.Err()
}

func (g *holdGlob) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runs
}

// driftProvider is the model that will not stop talking. Its first call streams
// a sentence — and a glob call when asked — and then holds the stream open until
// its context ends; every later call answers in a line, so a turn interrupted
// for a steer can still reach its end.
type driftProvider struct {
	mu    sync.Mutex
	reqs  []provider.Request
	calls int

	// stall keeps the first stream open; otherwise it finishes on its own, which
	// is the difference between a step nobody can reach and a step that ends.
	stall bool
	// withTool has the stalling step ask for a call, so the interrupted step
	// leaves a queued call behind for a test to read.
	withTool bool
	// finishAfter is how long an unstalling first stream holds before answering.
	finishAfter time.Duration
	// streamed is signalled once the step's deltas have been handed out, which
	// is the moment a steer arrives mid-flight rather than too early.
	streamed chan struct{}
}

func (p *driftProvider) ID() string { return "drift" }

func (p *driftProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	// Titling runs through the session model with a 64-token budget; it must not
	// consume the script.
	if req.MaxTokens <= 64 {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Drift title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if n > 1 {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "听到插话，这就改"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	var ds []provider.Delta
	ds = append(ds, provider.Delta{Kind: provider.DeltaText, Text: "这一段会长得说个没完"})
	if p.withTool {
		ds = append(ds,
			provider.Delta{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_drift", ToolName: "glob"},
			provider.Delta{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: `{"pattern":"*.go"}`},
			provider.Delta{Kind: provider.DeltaToolEnd, ToolIndex: 0},
		)
	}
	return &driftStream{p: p, ctx: ctx, d: ds}, nil
}

type driftStream struct {
	p         *driftProvider
	ctx       context.Context
	d         []provider.Delta
	i         int
	signalled bool
}

func (s *driftStream) signal() {
	if s.signalled {
		return
	}
	s.signalled = true
	select {
	case s.p.streamed <- struct{}{}:
	default:
	}
}

func (s *driftStream) Recv() (provider.Delta, error) {
	if s.i < len(s.d) {
		d := s.d[s.i]
		s.i++
		if s.i == len(s.d) && len(s.d) > 0 {
			s.signal()
			if !s.p.stall && s.p.finishAfter <= 0 {
				return provider.Delta{Kind: provider.DeltaDone}, nil
			}
		}
		return d, nil
	}
	if s.p.stall {
		<-s.ctx.Done()
		return provider.Delta{}, s.ctx.Err()
	}
	select {
	case <-time.After(s.p.finishAfter):
		s.signal()
		return provider.Delta{Kind: provider.DeltaDone}, nil
	case <-s.ctx.Done():
		return provider.Delta{}, s.ctx.Err()
	}
}

func (s *driftStream) Close() error   { return nil }
func (s *driftStream) Finish() string { return "stop" }

// forceEnv is a running turn whose model cannot be reached at a boundary, with
// its events collected for the assertions.
type forceEnv struct {
	h      *harness
	p      *driftProvider
	a      *session.Actor
	events chan core.Event
}

func (f *forceEnv) saw(t *testing.T, typ string) (core.Event, bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-f.events:
			if ev.Type == typ {
				return ev, true
			}
		case <-deadline:
			return core.Event{}, false
		}
	}
}

// has reads what the turn already published. Call it after the turn settled:
// every event it reports on is durable and saved before the turn ends, so a
// wait would only be a sleep.
func (f *forceEnv) has(typ string) bool {
	for {
		select {
		case ev := <-f.events:
			if ev.Type == typ {
				return true
			}
		default:
			return false
		}
	}
}

func forceHarness(t *testing.T, force time.Duration, p *driftProvider) *forceEnv {
	t.Helper()
	h := newHarness(t)
	h.cfg.Limits.SteerForce = force
	h.reg.Register(p, config.Provider{
		Type:   "drift",
		Models: []config.ModelConfig{{ID: "d1"}},
	})
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "drift", Model: "drift/d1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("could not subscribe")
	}
	t.Cleanup(func() { a.Unsubscribe(sub) })
	events := make(chan core.Event, 256)
	go func() {
		for ev := range sub.C {
			// The token noise is not what these tests read, and forwarding it
			// would fill the buffer and lose the events that matter.
			switch ev.Type {
			case core.EvPartDelta, core.EvToolDelta, core.EvSubagentDelta:
				continue
			}
			select {
			case events <- ev:
			default:
			}
		}
	}()
	return &forceEnv{h: h, p: p, a: a, events: events}
}

// requestText is everything the model was told, so a test can read the prompt
// the way the next request would have.
func requestText(req provider.Request) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Role)
		b.WriteString(": ")
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return b.String()
}

func (f *forceEnv) requestsWith(t *testing.T, want string) int {
	t.Helper()
	f.p.mu.Lock()
	defer f.p.mu.Unlock()
	n := 0
	for _, req := range f.p.reqs {
		if strings.Contains(requestText(req), want) {
			n++
		}
	}
	return n
}

func waitIdle(t *testing.T, a *session.Actor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(ctx); err != nil {
		t.Fatalf("the turn never settled: %v", err)
	}
}

func lastAssistant(msgs []*core.Message) *core.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && msgs[i].Role == core.RoleAssistant {
			return msgs[i]
		}
	}
	return nil
}

// A stream that will not end is the case steering could never answer: the
// person spoke, the turn kept talking, and nothing in the turn was wrong. Forcing
// cuts the step, files the half answer as an answer, and reads the message.
func TestForcedSteerCutsAStreamThatWillNotReadIt(t *testing.T) {
	p := &driftProvider{stall: true, withTool: true, streamed: make(chan struct{}, 1)}
	f := forceHarness(t, 120*time.Millisecond, p)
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

	ev, ok := f.saw(t, core.EvSteerForced)
	if !ok {
		t.Fatal("nothing was forced: the steer is still unread")
	}
	data, _ := ev.Data.(map[string]any)
	if data["sessionID"] != f.a.ID() {
		t.Fatalf("the forcing names %v, not this session", data["sessionID"])
	}
	waitIdle(t, f.a)

	if got := f.requestsWith(t, "停，先看这个"); got == 0 {
		t.Fatal("the next request was assembled without the steer")
	}
	if !hasUserMessage(f.a.Messages(), "停，先看这个") {
		t.Fatalf("the steer never became a message: %+v", rolesOf(f.a.Messages()))
	}

	// The half answer is a kept answer: a step interrupted for a person is not
	// this turn's failure, and an error here would read as a broken provider.
	var cut *core.Message
	for _, m := range f.a.Messages() {
		if m.Role != core.RoleAssistant || !strings.Contains(m.Text(), "说个没完") {
			continue
		}
		cut = m
	}
	if cut == nil {
		t.Fatal("the interrupted step lost the words it had already said")
	}
	if cut.Error != "" {
		t.Fatalf("a forced adoption was filed as a failure: %q", cut.Error)
	}
	// The call the stalled step asked for never ran, and has to say so: the
	// model reads a silent tool result as one that finished.
	if n := glob.count(); n != 0 {
		t.Fatalf("the interrupted step ran %d call(s) it should have abandoned", n)
	}
	found := false
	for _, part := range cut.Parts {
		if part == nil || part.Tool == nil {
			continue
		}
		found = true
		if !strings.Contains(part.Tool.Error, "没有执行") {
			t.Fatalf("the abandoned call reads as if it finished: %q", part.Tool.Error)
		}
	}
	if !found {
		t.Fatal("the interrupted step left no call behind to explain")
	}
}

// A held call is the other boundary that never arrives: a subagent holds
// steering for a child's whole turn. The wait is now bounded, and the error the
// model reads says who ended the call and why.
func TestForcedSteerInterruptsAHeldCall(t *testing.T) {
	p := &driftProvider{withTool: true, finishAfter: 10 * time.Millisecond, streamed: make(chan struct{}, 1)}
	f := forceHarness(t, 300*time.Millisecond, p)
	glob := &holdGlob{started: make(chan struct{}, 1), sleep: 20 * time.Second}
	f.h.eng.Tools().Add(glob)
	ctx := context.Background()

	if err := f.a.Prompt(ctx, core.Prompt{ID: "prm_main", Text: "找找相关文件"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-glob.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the held call never ran")
	}
	if err := f.a.Prompt(ctx, core.Prompt{ID: "prm_steer", Text: "别找了，先看这里", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}

	if _, ok := f.saw(t, core.EvSteerForced); !ok {
		// Which half failed is the question: a steer that landed and was read at
		// a boundary is a different bug from one that never reached the turn.
		t.Fatalf("the held call outlived the forcing window: %d unread steers, %d queued, roles %v",
			len(f.a.Steers()), len(f.a.Inbox()), rolesOf(f.a.Messages()))
	}
	waitIdle(t, f.a)

	if n := glob.count(); n != 1 {
		t.Fatalf("%d calls ran, want the one that was interrupted", n)
	}
	// The call that was cut lives in the step it was asked for, which is no
	// longer the newest message: the turn went on and answered.
	toolErr := ""
	for _, m := range f.a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		for _, part := range m.Parts {
			if part != nil && part.Tool != nil && part.Tool.CallID == "call_drift" {
				toolErr = part.Tool.Error
			}
		}
	}
	if !strings.Contains(toolErr, "forced steering") {
		t.Fatalf("the model cannot tell a forced steer from a bug: %q", toolErr)
	}
	if got := f.requestsWith(t, "别找了，先看这里"); got == 0 {
		t.Fatal("the turn went on ignoring the steer after interrupting the call")
	}
}

// With forcing turned off the wait is the whole behaviour again: the message is
// read at the boundary the step chooses, and nothing is interrupted for it. The
// setting is a decision a person can make, so the off position is pinned.
func TestSteerForceOffKeepsTheBoundaryWait(t *testing.T) {
	p := &driftProvider{finishAfter: 400 * time.Millisecond, streamed: make(chan struct{}, 1)}
	f := forceHarness(t, 0, p)
	ctx := context.Background()

	if err := f.a.Prompt(ctx, core.Prompt{ID: "prm_main", Text: "讲讲这个项目"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.streamed:
	case <-time.After(10 * time.Second):
		t.Fatal("the step never started streaming")
	}
	if err := f.a.Prompt(ctx, core.Prompt{ID: "prm_steer", Text: "等边界就好", Delivery: "steer"}); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, f.a)

	if f.has(core.EvSteerForced) {
		t.Fatal("a turn with forcing off interrupted something anyway")
	}
	if got := f.requestsWith(t, "等边界就好"); got == 0 {
		t.Fatal("the steer never reached the model")
	}
}
