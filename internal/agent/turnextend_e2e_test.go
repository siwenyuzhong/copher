package agent_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// A turn that is merely long is not a turn that is wrong, so neither ceiling counts
// by default: the engine stops taking tools away from a model that is still working
// and asks a person instead. These cover the three things that changed — an
// uncounted turn keeps its retrieval tools, crossing a threshold buys another stretch
// of the same length, and only a nobody-said-yes ends it the way the old ceiling did.

// tickingProvider reads the same file until it has had `readUntil` looks, then hands
// over the one artifact it was asked for, then answers. It counts the steps that were
// handed a tool set with no read tool in them, which is the shape of an amputated
// turn. The lookups are reads rather than searches on purpose: a websearch has no key
// in a test and would fail, and six identical failures end a turn for reasons that
// have nothing to do with what is being measured here.
type tickingProvider struct {
	mu        sync.Mutex
	readUntil int
	reads     int
	writes    int
	blind     int
}

func (p *tickingProvider) ID() string { return "news" }

func (p *tickingProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Tick title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	looking := hasTool(req.Tools, "read")
	if !looking {
		p.blind++
	}
	oweWork := p.reads < p.readUntil
	// Looking things up is the work; it stops when the quota is paid or when the turn
	// is no longer being offered a read tool, and only then does the file go in.
	keepLooking := looking && oweWork
	if keepLooking {
		p.reads++
	}
	// A turn the person refused to keep going still delivers something, which is why
	// the write tools are the ones that survive a wrap-up.
	deliver := !keepLooking && p.writes == 0 && hasTool(req.Tools, "write")
	if deliver {
		p.writes++
	}
	p.mu.Unlock()
	if keepLooking {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "再看一遍。"},
			{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_r", ToolName: "read"},
			{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: `{"path":"source.md"}`},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	if deliver {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_w", ToolName: "write"},
			{Kind: provider.DeltaToolArgs, ToolIndex: 0,
				Args: `{"path":"news.md","content":"# 今日国际大事\n\n- 已收集的成果\n"}`},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaText, Text: "已整理完成，文件保存在 news.md。"},
		{Kind: provider.DeltaDone},
	}, finish: "stop"}, nil
}

func (p *tickingProvider) tally() (reads, writes, blind int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads, p.writes, p.blind
}

// turnAsks is a client that answers the long-turn question and counts how many times
// it was put.
type turnAsks struct {
	mu     sync.Mutex
	n      int
	answer func(which int) core.Decision
}

func (a *turnAsks) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.n
}

// decide is a Manager.SetAutoDecision responder: one decision in, no second value.
// Anything that is not the long-turn question is a tool approval, and answering once
// is what keeps those round-trips out of these tests.
func (a *turnAsks) decide(req core.PermissionRequest) core.Decision {
	if req.Action != "turn" {
		return core.DecisionOnce
	}
	a.mu.Lock()
	a.n++
	which := a.n
	a.mu.Unlock()
	return a.answer(which)
}

type tickRun struct {
	h    *harness
	a    *session.Actor
	p    *tickingProvider
	asks *turnAsks
	dir  string
}

// runTick drives one turn on a fresh session. askCalls and askAfter are the two
// check-in thresholds, spelled out by every caller so a change to Default() cannot
// quietly move these tests.
func runTick(t *testing.T, lookUntil, askCalls int, askAfter time.Duration, answer func(int) core.Decision) *tickRun {
	t.Helper()
	h := newHarness(t)
	// No ceiling of either kind: this is the shipped default.
	h.cfg.Limits.MaxSteps = 0
	h.cfg.Limits.MaxToolCalls = 0
	h.cfg.Limits.TurnAskCalls = askCalls
	h.cfg.Limits.TurnAskAfter = askAfter
	p := &tickingProvider{readUntil: lookUntil}
	h.reg.Register(p, config.Provider{Type: "news", Models: []config.ModelConfig{{ID: "n1"}}})

	r := &tickRun{h: h, p: p, dir: t.TempDir()}
	// The one file the turn is allowed to look at, so a hundred reads succeed instead
	// of failing identically.
	if err := os.WriteFile(filepath.Join(r.dir, "source.md"), []byte("# 素材\n\n一行一行。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	asks := &turnAsks{answer: answer}
	h.mgr.SetAutoDecision(asks.decide)
	r.asks = asks

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "tick", Model: "news/n1", Location: r.dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.a = a
	if err := a.Prompt(ctx, core.Prompt{Text: "collect news"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("turn did not come back: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	return r
}

// goAhead answers whatever is asked with "yes", which is the point of a check-in: the
// turn carries on rather than being narrowed.
func goAhead(int) core.Decision { return core.DecisionOnce }

func syntheticText(a *session.Actor) string {
	var b strings.Builder
	for _, m := range a.Messages() {
		if m.Role == core.RoleSynthetic {
			b.WriteString(textOf(m))
			b.WriteString("\n")
		}
	}
	return b.String()
}

func wroteFile(t *testing.T, dir string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "news.md"))
	if err != nil {
		t.Fatalf("the turn delivered no file: %v", err)
	}
	if !strings.Contains(string(body), "已收集的成果") {
		t.Fatalf("file content = %q", body)
	}
}

// Forty lookups are a turn the shipped check-in does not interrupt: the threshold sits
// above it, so no question is put and no tool is withdrawn.
func TestUncountedTurnKeepsItsTools(t *testing.T) {
	r := runTick(t, 40, 150, 0, goAhead)
	reads, writes, blind := r.p.tally()
	if reads != 40 {
		t.Fatalf("looks = %d, want all 40 — a ceiling still cut this turn", reads)
	}
	if blind != 0 {
		t.Fatalf("%d steps were handed no read tool; an uncounted turn never loses it", blind)
	}
	if got := r.asks.count(); got != 0 {
		t.Fatalf("asked %d times, want 0 — 40 calls is under the threshold", got)
	}
	if s := syntheticText(r.a); strings.Contains(s, "不再提供检索") {
		t.Fatalf("a turn nobody bounded was still told to wrap up:\n%s", s)
	}
	if writes != 1 {
		t.Fatalf("writes = %d, want 1", writes)
	}
	wroteFile(t, r.dir)
	if got := finishedReason(t, r.h, r.a.ID()); got != core.TurnReasonClean {
		t.Fatalf("turn.reason = %q, want %q", got, core.TurnReasonClean)
	}
}

// Crossing the call threshold asks, and "keep going" buys the same length again:
// twelve lookups past a threshold of five is two questions, not one amputation, and
// the work finishes.
func TestLongTurnAsksAndBuysMore(t *testing.T) {
	r := runTick(t, 12, 5, 0, goAhead)
	reads, _, blind := r.p.tally()
	if got := r.asks.count(); got != 2 {
		t.Fatalf("asked %d times, want 2 (thresholds at 5 and 10 calls)", got)
	}
	if reads != 12 {
		t.Fatalf("looks = %d, want 12", reads)
	}
	if blind != 0 {
		t.Fatalf("an answered question still cost the turn its tools (%d blind steps)", blind)
	}
	if s := syntheticText(r.a); strings.Contains(s, "不再提供检索") {
		t.Fatalf("a turn the person kept going was still concluded:\n%s", s)
	}
	wroteFile(t, r.dir)
}

// "Always" is this conversation's answer, not this machine's: the threshold is
// crossed twice but the question is put once.
func TestAlwaysStopsAskingAgain(t *testing.T) {
	r := runTick(t, 12, 5, 0, func(which int) core.Decision {
		if which == 1 {
			return core.DecisionAlways
		}
		return core.DecisionOnce
	})
	if got := r.asks.count(); got != 1 {
		t.Fatalf("asked %d times, want 1 after an always", got)
	}
	reads, _, blind := r.p.tally()
	if reads != 12 {
		t.Fatalf("looks = %d, want 12", reads)
	}
	if blind != 0 {
		t.Fatalf("%d steps lost the read tool after an always", blind)
	}
	wroteFile(t, r.dir)
}

// Nobody letting it continue is the one answer that ends the turn, and it ends it the
// way an explicit ceiling always did: retrieval gone and a wrap-up demanded — and the
// artifact still lands, because the write tools survive it.
func TestRejectedCheckInConcludesTheTurn(t *testing.T) {
	r := runTick(t, 12, 5, 0, func(int) core.Decision { return core.DecisionReject })
	reads, writes, blind := r.p.tally()
	if got := r.asks.count(); got != 1 {
		t.Fatalf("asked %d times, want 1 — a rejected turn concludes once", got)
	}
	if reads != 5 {
		t.Fatalf("looks = %d, want exactly the threshold of 5", reads)
	}
	if blind == 0 {
		t.Fatal("a rejected check-in left the retrieval tools in place")
	}
	if s := syntheticText(r.a); !strings.Contains(s, "不再提供检索") {
		t.Fatalf("the turn did not say it was wrapping up:\n%s", s)
	}
	if writes != 1 {
		t.Fatalf("writes = %d, want 1", writes)
	}
	wroteFile(t, r.dir)
	if got := finishedReason(t, r.h, r.a.ID()); !strings.HasPrefix(got, string(core.TurnReasonConcluded)) {
		t.Fatalf("turn.reason = %q, want the concluded prefix", got)
	}
}

// The wall clock is the second threshold and asks the same question: a turn that keeps
// being allowed to run gets one check-in per stretch, never a tool set taken away.
func TestWallClockCheckInKeepsGoing(t *testing.T) {
	r := runTick(t, 40, 0, time.Nanosecond, goAhead)
	reads, _, blind := r.p.tally()
	if reads != 40 {
		t.Fatalf("looks = %d, want all 40", reads)
	}
	if blind != 0 {
		t.Fatalf("%d steps lost the read tool on an answered clock check-in", blind)
	}
	// One nanosecond of elapsed time is always enough, so every step that made a call
	// is a step that had to be allowed: the clock asks, it does not amputate.
	if got := r.asks.count(); got < reads {
		t.Fatalf("asked %d times, want at least one question per call (%d)", got, reads)
	}
	wroteFile(t, r.dir)
}

// permissionOf reads a permission request off the event bus. The bus carries the
// struct; the replay of a durable event carries the same fields decoded from JSON,
// and a client has to answer whichever of the two it is looking at.
func permissionOf(ev core.Event) (core.PermissionRequest, bool) {
	if ev.Type != core.EvPermissionRequested {
		return core.PermissionRequest{}, false
	}
	switch d := ev.Data.(type) {
	case core.PermissionRequest:
		return d, true
	case map[string]any:
		raw, err := json.Marshal(d)
		if err != nil {
			return core.PermissionRequest{}, false
		}
		var req core.PermissionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return core.PermissionRequest{}, false
		}
		return req, true
	}
	return core.PermissionRequest{}, false
}

// The check-in is only a brake if a person can actually see it. Everything above
// answers the question through the headless responder, which short-circuits before
// the event is written; this one installs no responder at all, so the request has to
// arrive as a durable `permission.requested` and be answered the way the web card and
// the TUI's y/a/n answer it.
func TestTheQuestionReachesAClient(t *testing.T) {
	h := newHarness(t)
	h.cfg.Limits.MaxSteps = 0
	h.cfg.Limits.MaxToolCalls = 0
	h.cfg.Limits.TurnAskCalls = 3
	h.cfg.Limits.TurnAskAfter = 0
	h.mgr.SetAutoDecision(nil)
	p := &tickingProvider{readUntil: 8}
	h.reg.Register(p, config.Provider{Type: "news", Models: []config.ModelConfig{{ID: "n1"}}})

	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "source.md"), []byte("# 素材\n\n一行一行。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "client", Model: "news/n1", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	var turnReplies []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range sub.C {
			req, isAsk := permissionOf(ev)
			if !isAsk {
				continue
			}
			// A tool approval is this test's plumbing, not its subject: answer it and
			// keep the turn moving. The long-turn question is the subject, and it gets
			// "keep going" — the same answer a person presses.
			if req.Action == "turn" {
				mu.Lock()
				turnReplies = append(turnReplies, req.Title)
				mu.Unlock()
			}
			if err := a.ReplyPermission(req.ID, core.DecisionOnce); err != nil {
				t.Errorf("reply to %s: %v", req.Action, err)
				return
			}
		}
	}()

	if err := a.Prompt(ctx, core.Prompt{Text: "collect news"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatalf("turn did not come back: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	a.Unsubscribe(sub)
	<-done

	mu.Lock()
	asked := append([]string(nil), turnReplies...)
	mu.Unlock()
	// Nine calls at a threshold of three: the eight reads and the file they add up to.
	if len(asked) != 3 {
		t.Fatalf("the client was asked %d times about this turn, want 3 (threshold 3 over 8 reads + 1 write)", len(asked))
	}
	// The question says what a person needs to decide on: how long it has run.
	for _, q := range asked {
		if !strings.Contains(q, "工具调用") || !strings.Contains(q, "要继续吗") {
			t.Fatalf("the question a person is asked reads: %q", q)
		}
	}
	reads, _, blind := p.tally()
	if reads != 8 {
		t.Fatalf("reads = %d, want all 8", reads)
	}
	if blind != 0 {
		t.Fatalf("%d steps lost the read tool while the client was saying yes", blind)
	}
	wroteFile(t, dir)
}
