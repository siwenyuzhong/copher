package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// A request refused for size earns a fold and a re-ask. The budget for those
// folds used to be one per turn, so a long turn that filled the window a second
// time died with the raw gateway error — and the next prompt, whose pre-turn
// pass does fold, looked like the thing that "finally" compressed the context.
// The budget is now per run of refusals (maxSizeFolds), which means both ends of
// it need holding: a turn may fold again after a request got through, and a
// gateway that never relents must still stop.

// oversizeProvider refuses inference calls with a size 400 while it has refusals
// left. The summarization call is answered here rather than passed down, and is
// counted, so "how many folds happened" is measured instead of inferred from the
// message log — and a fold can never be mistaken for a second refusal.
type oversizeProvider struct {
	scriptProvider
	// armed switches the refusals on. A test arms it between the seeding turns
	// and the doomed one: a size refusal is about how long the prompt has grown,
	// so it would be a lie on the first call of a fresh session.
	armed bool
	// refuse counts the refusals still owed; a negative count is a gateway that
	// never relents.
	refuse  int
	refused int
	folds   int
	// reqs keeps every inference request that reached the provider, in order.
	// The fold's effect on the *next* request is what the reported bug is about.
	reqs []provider.Request
}

func (p *oversizeProvider) lastRequest() provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reqs[len(p.reqs)-1]
}

func isSummaryRequest(req provider.Request) bool {
	return len(req.Messages) == 1 && strings.Contains(req.Messages[0].Text, "<transcript>")
}

func (p *oversizeProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if isSummaryRequest(req) {
		p.folds++
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "（摘要是：前面的工作已经折叠。）"},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	if req.MaxTokens > 64 {
		p.mu.Lock()
		p.reqs = append(p.reqs, req)
		p.mu.Unlock()
	}
	if p.armed && req.MaxTokens > 64 && p.refuse != 0 {
		if p.refuse > 0 {
			p.refuse--
		}
		p.refused++
		return nil, &provider.HTTPError{
			Status: 400,
			Body:   `{"error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`,
		}
	}
	return p.scriptProvider.Stream(ctx, req)
}

func oversizeHarness(t *testing.T, turns ...scriptTurn) (*harness, *oversizeProvider) {
	t.Helper()
	h := newHarness(t)
	h.cfg.Compaction.Auto = true
	// A keep budget this small is what makes an early turn "older content": the
	// default 15000 tokens would swallow four one-line turns whole, and a fold
	// with nothing to fold is a no-op, not a recovery.
	h.cfg.Compaction.Keep = 64
	p := &oversizeProvider{scriptProvider: scriptProvider{turns: turns}}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1", Context: 200000}},
	})
	return h, p
}

// compactions counts the folded summaries the session carries.
func compactions(a *session.Actor) int {
	n := 0
	for _, m := range a.Messages() {
		if m != nil && m.Role == core.RoleCompaction {
			n++
		}
	}
	return n
}

// Two refusals inside one turn are two folds and a finished answer. Before, the
// second refusal had no remedy left: the turn died mid-task at a full gauge, and
// the person watching had to type another prompt to get the fold.
func TestTwoOversizeRefusalsInOneTurnFoldTwice(t *testing.T) {
	h, p := oversizeHarness(t,
		scriptTurn{text: "第一条回答"},
		scriptTurn{text: "第二条回答"},
		scriptTurn{text: "第三条回答", finish: "stop"},
		scriptTurn{text: "压缩两次之后仍然答完。", finish: "stop"},
	)
	a := limitedSession(t, h)
	// A fold needs an older prefix, so the refusals land only after three quiet
	// turns have put something behind the keep window.
	for _, prompt := range []string{"先做第一步", "再做第二步", "再做第三步"} {
		if fail, _ := limitedPrompt(t, a, prompt); fail != "" {
			t.Fatalf("seeding turn failed: %s", fail)
		}
	}
	p.armed, p.refuse = true, 2
	before := compactions(a)
	fail, notices := limitedPrompt(t, a, "最后一步")
	if fail != "" {
		t.Fatalf("a turn that could still fold died anyway: %s", fail)
	}
	if got := compactions(a) - before; got != 2 {
		t.Fatalf("folds recorded in the turn = %d, want one per refusal", got)
	}
	if p.refused != 2 {
		t.Fatalf("provider refusals = %d, want 2", p.refused)
	}
	joined := strings.Join(notices, "\n")
	for _, want := range []string{"（1/4）", "（2/4）"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("no notice counted %s, so a retry is indistinguishable from a stall: %q",
				want, joined)
		}
	}
	got, errs, _ := answerText(a)
	if len(errs) > 0 {
		t.Fatalf("an assistant message still carries the refusal it recovered from: %v", errs)
	}
	if !strings.Contains(got, "压缩两次之后仍然答完") {
		t.Fatalf("answer = %q, want the step that went through after the folds", got)
	}
}

// A gateway that never lets the request through must end the turn, not fold the
// session into dust.
func TestOversizeFoldBudgetEndsTheTurn(t *testing.T) {
	h, p := oversizeHarness(t,
		scriptTurn{text: "第一条回答"},
		scriptTurn{text: "第二条回答"},
		scriptTurn{text: "第三条回答", finish: "stop"},
		scriptTurn{text: "never reachable", finish: "stop"},
	)
	a := limitedSession(t, h)
	for _, prompt := range []string{"先做第一步", "再做第二步", "再做第三步"} {
		if fail, _ := limitedPrompt(t, a, prompt); fail != "" {
			t.Fatalf("seeding turn failed: %s", fail)
		}
	}
	// A negative count is a gateway that answers every re-ask with the same 400.
	p.armed, p.refuse = true, -1
	fail, notices := limitedPrompt(t, a, "永远进不去")
	if fail == "" {
		t.Fatal("a gateway that refuses forever should end the turn")
	}
	// maxSizeFolds is 4. Without the ceiling the loop summarises until the turn
	// clock runs out, and every pass after the first costs detail: fold #3 and #4
	// here only rewrote the summary of a summary.
	if p.folds != 4 {
		t.Fatalf("folds = %d, want the budget of 4 to stop the loop", p.folds)
	}
	if p.refused != 5 {
		t.Fatalf("refusals = %d, want one per fold plus the one that ended the turn", p.refused)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "（4/4）") {
		t.Fatalf("the last fold did not say it was the last: %q", joined)
	}
}

// The reported failure: a fold landed mid-turn and the retry was sent with the
// system prompt built before it. The summary and the durable task anchor live
// only there, so the step woke up with no task at all — the transcript asked the
// user to restate a task they had already given, with the todo list still drawn
// on screen. Every request after a fold must carry the new summary; when the
// fold swallowed the current request too, the anchor must hand it back.
func TestMidTurnFoldRebuildsTheSystemPrompt(t *testing.T) {
	h, p := oversizeHarness(t,
		scriptTurn{text: "第一条回答"},
		scriptTurn{text: "第二条回答"},
		scriptTurn{text: "第三条回答", finish: "stop"},
		scriptTurn{text: "压缩之后仍按原任务收尾。", finish: "stop"},
	)
	// A zero keep budget is the fold that swallows everything: no turn start
	// survives, so the summary and the anchor are the only memory left.
	h.cfg.Compaction.Keep = 0
	a := limitedSession(t, h)
	for _, prompt := range []string{"先做第一步", "再做第二步", "再做第三步"} {
		if fail, _ := limitedPrompt(t, a, prompt); fail != "" {
			t.Fatalf("seeding turn failed: %s", fail)
		}
	}
	const task = "最后一步：把结论写进报告"
	p.armed, p.refuse = true, 1
	if fail, _ := limitedPrompt(t, a, task); fail != "" {
		t.Fatalf("the turn died on a fold it can recover from: %s", fail)
	}

	last := p.lastRequest()
	if !strings.Contains(last.System, "<conversation_summary>") ||
		!strings.Contains(last.System, "前面的工作已经折叠") {
		t.Fatalf("the request after the fold was built without the new summary:\n%s", last.System)
	}
	if !strings.Contains(last.System, "<task_objective>") || !strings.Contains(last.System, task) {
		t.Fatalf("the current request was folded away and the anchor did not hand it back:\n%s", last.System)
	}
	if len(last.Messages) == 0 {
		t.Fatal("the retried request carries no messages at all")
	}
}

// stuckProvider never answers: it waits on the turn's own context, which is what
// a hung ssh session looks like from inside the runtime.
type stuckProvider struct{ scriptProvider }

func (p *stuckProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 {
		return p.scriptProvider.Stream(ctx, req)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// A turn cut off by limits.turnTimeout used to end as "error: context deadline
// exceeded", which names neither the clock nor the field to change, and reads
// exactly like a window that filled up — the other thing the person would have
// to go and find out.
func TestTurnDeadlineNamesItsOwnClock(t *testing.T) {
	h := newHarness(t)
	h.cfg.Limits.TurnTimeout = 2 * time.Second
	p := &stuckProvider{scriptProvider: scriptProvider{turns: []scriptTurn{{text: "never reached"}}}}
	h.reg.Register(p, config.Provider{Type: "script", Models: []config.ModelConfig{{ID: "s1"}}})
	_, fail, _ := limitedRun(t, h, "跑一个不回来的命令")
	if !strings.Contains(fail, "limits.turnTimeout") {
		t.Fatalf("a turn stopped by its clock did not name it: %q", fail)
	}
	if !strings.Contains(fail, "2s") {
		t.Fatalf("the message did not say how long the clock was: %q", fail)
	}
	if strings.Contains(fail, "没有更早的内容可压缩") {
		t.Fatalf("a wall-clock stop was reported as a context problem: %q", fail)
	}
}
