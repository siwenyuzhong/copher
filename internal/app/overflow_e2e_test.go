package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
)

// refuser is a provider endpoint that refuses prompts for size reasons. A plain
// one answers the first request and reports the context-length error on the
// second; always400 refuses every one. tpm answers an opening prompt and then
// refuses what already carries history three times — the way a per-minute token
// budget does before it opens again.
type refuser struct {
	mu         sync.Mutex
	prompts    int
	refusals   int
	always400  bool
	tpm        bool
	retryAfter bool
}

// refused counts the rate-limit answers, for tests that want to know the retry
// branch really was exercised.
func (rf *refuser) refused() int {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.refusals
}

func (rf *refuser) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		// A turn is what the agent is asked to do with tools. An internal call on
		// the same model — naming the session — sends no tool list at all, so the
		// shape says it without depending on how the persona is worded.
		Tools json.RawMessage `json:"tools"`
	}
	_ = json.Unmarshal(raw, &body)
	text := ""
	for _, m := range body.Messages {
		text += m.Role + ":" + m.Content + "\n"
	}
	// The summarizer call is how the conversation becomes small enough to continue.
	if strings.Contains(text, "<transcript>") {
		writeSSE(w, "SUMMARY: earlier work folded.")
		return
	}
	// Every request without a tool list is an internal call on the same model:
	// naming the session, distilling a memory note, folding the transcript. None
	// of them is the turn under test, so none may consume the refusal this fixture
	// is scripted to deliver. Missing the memory call here made the fixture refuse
	// the note instead of the second turn, and the turn that was supposed to
	// compact then succeeded without ever being refused.
	if len(body.Tools) == 0 {
		if strings.Contains(text, "Name this conversation.") {
			writeSSE(w, "Session title")
		} else {
			writeSSE(w, "fact|nothing durable to record")
		}
		return
	}

	rf.mu.Lock()
	rf.prompts++
	n := rf.prompts
	// A request that carries only its own prompt cannot have spent the budget of
	// the turns before it, so refuse only what already has history.
	carried := 0
	for _, m := range body.Messages {
		if m.Role != "system" {
			carried++
		}
	}
	if rf.tpm && carried > 1 && rf.refusals < 3 {
		rf.refusals++
		after := rf.retryAfter
		rf.mu.Unlock()
		if after {
			w.Header().Set("Retry-After", "1")
		}
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"Request was rejected due to rate limiting. Details: TPM limit reached."}}`)
		return
	}
	always := rf.always400
	rf.mu.Unlock()

	if always || n == 2 {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"This model's maximum context length is 8192 tokens. Please reduce the length of the messages."}}`)
		return
	}
	writeSSE(w, strings.Repeat("answer ", 60))
}

func writeSSE(w http.ResponseWriter, text string) {
	w.Header().Set("content-type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", text)
	fmt.Fprint(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func overflowApp(t *testing.T, rf *refuser, window int) *session.Actor {
	t.Helper()
	srv := httptest.NewServer(rf)
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.Workdir = t.TempDir()
	cfg.Model = "tl/m"
	// A generous window keeps the pre-turn check out of the way, so what is under
	// test is the reaction to a provider that refused the request anyway.
	cfg.Providers = map[string]config.Provider{
		"tl": {Type: "openai-compatible", BaseURL: srv.URL, APIKey: "k",
			Models: []config.ModelConfig{{ID: "m", Name: "M", Context: window, Output: 64}}},
	}
	// Small enough that the older turns really are foldable.
	cfg.Compaction = config.Compaction{Auto: true, Keep: 40, Buffer: 100}
	// The rate-limit ladder is seconds-wide in production; a test only cares that
	// the turn waits and re-asks, so its first pause is milliseconds.
	cfg.Limits.RateWait = 20 * time.Millisecond
	for n, ag := range cfg.Agents {
		if ag.Model == "" {
			ag.Model = cfg.Model
		}
		cfg.Agents[n] = ag
	}
	a := newTestApp(t, cfg)
	ctx := context.Background()
	meta, err := a.Sessions.Create(ctx, session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}
	act, err := a.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return act
}

// askRun runs one turn the way the TUI does and returns the turn's failure, if any.
func askRun(t *testing.T, act *session.Actor, id, text string) string {
	t.Helper()
	ctx := context.Background()
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("subscribe")
	}
	defer act.Unsubscribe(sub)
	if err := act.Prompt(ctx, core.Prompt{ID: id, Text: text}); err != nil {
		t.Fatalf("prompt %s: %v", id, err)
	}
	failures := ""
	deadline := time.After(25 * time.Second)
	for {
		select {
		case ev, open := <-sub.C:
			if !open {
				t.Fatal("subscription closed")
			}
			switch ev.Type {
			case core.EvTurnFailed:
				if d, ok := ev.Data.(map[string]any); ok {
					failures, _ = d["error"].(string)
				}
			case core.EvSessionIdle:
				return failures
			}
		case <-deadline:
			t.Fatalf("turn %s did not finish", id)
		}
	}
}

// A provider that refuses an oversized prompt must not dead-end the question: the
// engine compacts and answers the same prompt.
func TestRefusedRequestCompactsAndContinues(t *testing.T) {
	act := overflowApp(t, &refuser{}, 200000)
	if e := askRun(t, act, "p1", strings.Repeat("first task ", 40)); e != "" {
		t.Fatalf("first turn failed: %s", e)
	}
	if e := askRun(t, act, "p2", strings.Repeat("second task ", 40)); e != "" {
		t.Fatalf("second turn should have recovered by compacting, got: %s", e)
	}

	compacted := 0
	for _, m := range act.Messages() {
		if m.Role == core.RoleCompaction {
			compacted++
		}
	}
	if compacted == 0 {
		t.Fatal("refused request did not trigger compaction")
	}
	// The gauge reads the newest request, so a later turn must not stack on an
	// earlier one the way the cumulative total does.
	u := act.Meta().Usage
	if u.ContextTokens <= 0 || u.ContextTokens > u.Input {
		t.Fatalf("ContextTokens = %d, want a positive share of cumulative Input %d", u.ContextTokens, u.Input)
	}
}

// A per-minute budget is a clock problem, not a history problem: with a window the
// configuration vouches for, the engine waits and asks again instead of throwing
// detail away into a summary.
func TestRateLimitedPromptWaitsAndRetriesWithoutCompacting(t *testing.T) {
	act := overflowApp(t, &refuser{tpm: true, retryAfter: true}, 200000)
	if e := askRun(t, act, "p1", strings.Repeat("task ", 40)); e != "" {
		t.Fatalf("opening turn failed: %s", e)
	}
	if e := askRun(t, act, "p2", strings.Repeat("task ", 40)); e != "" {
		t.Fatalf("rate-limited turn should have retried, got: %s", e)
	}
	for _, m := range act.Messages() {
		if m.Role == core.RoleCompaction {
			t.Fatal("a rate limit on a history that fits must not summarize the conversation")
		}
	}
}

// A rate limit is the clock's fault whatever the model's window is. The gateway
// that motivated this test ("TPM limit reached" against a model with no
// configured context) used to be written off as an oversized prompt, and the turn
// died with a compaction hint that had nothing to compact.
func TestRateLimitedPromptWithUnknownWindowWaits(t *testing.T) {
	rf := &refuser{tpm: true}
	act := overflowApp(t, rf, 0)
	if e := askRun(t, act, "p1", strings.Repeat("task ", 200)); e != "" {
		t.Fatalf("opening turn failed: %s", e)
	}
	if e := askRun(t, act, "p2", strings.Repeat("task ", 200)); e != "" {
		t.Fatalf("rate-limited turn should have waited and re-asked, got: %s", e)
	}
	for _, m := range act.Messages() {
		if m.Role == core.RoleCompaction {
			t.Fatal("a rate limit must not summarize the conversation")
		}
	}
	if rf.refused() == 0 {
		t.Fatal("the refuser never fired, so the retry was not tested")
	}
}

// When even a compacted prompt is refused, the failure has to name the knob the
// user can turn rather than repeat the provider's answer.
func TestRefusedRequestAdvisesAfterOneRemedy(t *testing.T) {
	rf := &refuser{always400: true}
	act := overflowApp(t, rf, 200000)
	e := askRun(t, act, "p1", strings.Repeat("task ", 40))
	if !strings.Contains(e, "models[].context") {
		t.Fatalf("failure does not name the config to fix: %q", e)
	}
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.prompts > 2 {
		t.Fatalf("prompts sent = %d, want the turn to stop after one retry", rf.prompts)
	}
}
