package agent_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// The gateway the user runs says "TPM limit reached" without a Retry-After and
// reopens its window a minute later. The old recovery treated a 429 as a size
// problem unless the model's context window was configured, so with an
// unconfigured model a plain rate limit died with "没有更早的内容可压缩…" and the
// turn was gone. The engine now waits the window out and re-asks.

// limitedProvider refuses the first N inference calls with a rate-limit HTTP
// error, then replays the scripted turns.
type limitedProvider struct {
	scriptProvider
	refused    int
	refuses    int
	retryAfter time.Duration
}

func (p *limitedProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens > 64 && p.refused < p.refuses {
		p.refused++
		return nil, &provider.HTTPError{
			Status:     429,
			Body:       `{"error":{"message":"Request was rejected due to rate limiting. Details: TPM limit reached.","type":"bad_response_status_code"}}`,
			RetryAfter: p.retryAfter,
		}
	}
	return p.scriptProvider.Stream(ctx, req)
}

func limitedHarness(t *testing.T, refuses int, turns ...scriptTurn) (*harness, *limitedProvider) {
	t.Helper()
	h := newHarness(t)
	p := &limitedProvider{
		scriptProvider: scriptProvider{turns: turns},
		refuses:        refuses,
		// The real window is a minute; the test only cares that the turn waits and
		// retries, so the advertised hint stays tiny.
		retryAfter: 10 * time.Millisecond,
	}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1"}},
	})
	return h, p
}

// limitedRun prompts a fresh session and waits for the turn to settle,
// returning the actor, the turn's failure message ("" when it ended cleanly)
// and the notices the engine emitted while it waited.
func limitedRun(t *testing.T, h *harness, prompt string) (*session.Actor, string, []string) {
	t.Helper()
	a := limitedSession(t, h)
	msg, notices := limitedPrompt(t, a, prompt)
	return a, msg, notices
}

// limitedSession creates one script-backed session. Several prompts have to land
// on the same actor for anything to grow older than the fold point.
func limitedSession(t *testing.T, h *harness) *session.Actor {
	t.Helper()
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "rate limit", Model: "script/s1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// limitedPrompt runs one turn on an existing actor and reports how it ended.
func limitedPrompt(t *testing.T, a *session.Actor, prompt string) (string, []string) {
	t.Helper()
	ctx := context.Background()
	sub, _, ok := a.Subscribe(a.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	t.Cleanup(func() { a.Unsubscribe(sub) })
	failed := make(chan string, 1)
	var notices []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range sub.C {
			data, _ := ev.Data.(map[string]any)
			switch ev.Type {
			case core.EvNotice:
				if msg, _ := data["message"].(string); msg != "" {
					notices = append(notices, msg)
				}
			case core.EvSessionIdle:
				select {
				case failed <- "":
				default:
				}
			case core.EvTurnFailed:
				msg, _ := data["error"].(string)
				failed <- msg
			}
		}
	}()
	if err := a.Prompt(ctx, core.Prompt{Text: prompt}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	// The actor clears its run before it announces the failure, so idle is not
	// the last event: give the bus a moment to deliver it.
	msg := ""
	select {
	case msg = <-failed:
	case <-time.After(2 * time.Second):
	}
	a.Unsubscribe(sub)
	wg.Wait()
	return msg, notices
}

// A turn that is refused more times than the provider's own quick retries can
// absorb must still deliver the answer: the engine waits the window out and
// re-asks. The four refusals are visible only as notices.
func TestRateLimitRetriesUntilWindowOpens(t *testing.T) {
	h, p := limitedHarness(t, 4, scriptTurn{text: "限流之后仍然完成。", finish: "stop"})
	a, fail, notices := limitedRun(t, h, "keep going")
	if fail != "" {
		t.Fatalf("turn failed after %d refusals: %s", p.refused, fail)
	}
	if p.refused != 4 {
		t.Fatalf("provider refusals = %d, want 4", p.refused)
	}
	var got string
	for _, m := range a.Messages() {
		if m.Role == core.RoleAssistant {
			for _, prt := range m.Parts {
				if prt.Type == core.PartText {
					got += prt.Text
				}
			}
			if m.Error != "" {
				t.Fatalf("assistant message carries error: %s", m.Error)
			}
		}
	}
	if !strings.Contains(got, "限流之后仍然完成") {
		t.Fatalf("answer = %q, want the resumed text", got)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "模型限流") {
		t.Fatalf("no rate-limit notice was shown to the client: %q", joined)
	}
}

// A gateway that answers 200 and refuses inside the stream used to end the turn
// with a bare error and an empty answer. With nothing streamed yet the step is
// re-asked after the same escalating wait.
type midStreamLimited struct {
	scriptProvider
	fails int
	wait  time.Duration
}

func (p *midStreamLimited) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	st, err := p.scriptProvider.Stream(ctx, req)
	if err != nil || req.MaxTokens <= 64 || p.fails <= 0 {
		return st, err
	}
	p.fails--
	return &refusingStream{err: &provider.HTTPError{
		Status:     429,
		Body:       `{"error":{"message":"Request was rejected due to rate limiting. Details: TPM limit reached."}}`,
		RetryAfter: p.wait,
	}}, nil
}

type refusingStream struct {
	err error
}

func (s *refusingStream) Recv() (provider.Delta, error) { return provider.Delta{}, s.err }
func (s *refusingStream) Close() error                  { return nil }
func (s *refusingStream) Finish() string                { return "" }

func TestMidStreamRateLimitRetries(t *testing.T) {
	h := newHarness(t)
	p := &midStreamLimited{
		scriptProvider: scriptProvider{turns: []scriptTurn{{text: "流内限流后继续。", finish: "stop"}}},
		fails:          1,
		wait:           10 * time.Millisecond,
	}
	h.reg.Register(p, config.Provider{Type: "script", Models: []config.ModelConfig{{ID: "s1"}}})

	a, fail, _ := limitedRun(t, h, "stream then refuse")
	if fail != "" {
		t.Fatalf("turn failed on an in-stream refusal: %s", fail)
	}
	if p.fails != 0 {
		t.Fatalf("in-stream refusals left unused: %d", p.fails)
	}
	var got string
	for _, m := range a.Messages() {
		if m.Role == core.RoleAssistant {
			if m.Error != "" {
				t.Fatalf("assistant message carries error: %s", m.Error)
			}
			for _, prt := range m.Parts {
				if prt.Type == core.PartText {
					got += prt.Text
				}
			}
		}
	}
	if !strings.Contains(got, "流内限流后继续") {
		t.Fatalf("answer = %q, want the text of the retried step", got)
	}
}

// A gateway that never lets the request through has to fail with a message about
// the rate limit, not about compaction: the old wording sent the user hunting for
// a context-window setting that was never the problem.
func TestRateLimitBudgetExhaustedSaysSo(t *testing.T) {
	h, p := limitedHarness(t, 100, scriptTurn{text: "unreachable", finish: "stop"})
	_, fail, notices := limitedRun(t, h, "never gets through")
	if fail == "" {
		t.Fatal("turn should fail once the wait budget is spent")
	}
	if p.refused < 5 {
		t.Fatalf("provider refusals = %d, want the full wait budget", p.refused)
	}
	if !strings.Contains(fail, "限流退避") {
		t.Fatalf("error = %q, want a rate-limit explanation", fail)
	}
	if strings.Contains(fail, "没有更早的内容可压缩") {
		t.Fatalf("error still blames compaction: %q", fail)
	}
	if strings.Contains(strings.Join(notices, "\n"), "压缩") {
		t.Fatalf("a pure rate limit must not go near compaction: %v", notices)
	}
}
