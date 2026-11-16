package agent_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

// The habit this guard exists for: a command refused three times in a row,
// character for character, because repeating it is cheaper than reading the
// error. A failure is information; the same failure again is not — so failures
// are counted by signature, the third identical one earns a correction in the
// transcript, and the sixth withdraws the turn to its deliverables like the
// call ceiling does.

type brokenProvider struct {
	mu      sync.Mutex
	calls   int
	variant bool // each call a different failing command
}

func (p *brokenProvider) ID() string { return "broken" }

func (p *brokenProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Broken title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	p.calls++
	n := p.calls
	variant := p.variant
	p.mu.Unlock()

	if n > 6 || (variant && n > 5) {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "绕开了，交付完成。"},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	command := "false"
	if variant {
		command = fmt.Sprintf("echo %s; false", []string{"alpha", "beta", "gamma", "delta", "eps"}[n-1])
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: fmt.Sprintf("call_%d", n), ToolName: "shell"},
		{Kind: provider.DeltaToolArgs, ToolIndex: 0,
			Args: fmt.Sprintf(`{"command":%q}`, command)},
		{Kind: provider.DeltaDone},
	}, finish: "stop"}, nil
}

func runBroken(t *testing.T, variant bool) (*session.Actor, []string) {
	t.Helper()
	h := newHarness(t)
	h.cfg.Limits.MaxSteps = 20
	h.cfg.Limits.MaxToolCalls = 40
	p := &brokenProvider{variant: variant}
	h.reg.Register(p, config.Provider{Type: "broken", Models: []config.ModelConfig{{ID: "b1"}}})

	ctx := context.Background()
	workdir := t.TempDir()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "broken", Model: "broken/b1", Location: workdir})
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
	t.Cleanup(func() { a.Unsubscribe(sub) })
	var notices []string
	var mu sync.Mutex
	go func() {
		for ev := range sub.C {
			if ev.Type != core.EvNotice {
				continue
			}
			data, _ := ev.Data.(map[string]any)
			if msg, _ := data["message"].(string); msg != "" {
				mu.Lock()
				notices = append(notices, msg)
				mu.Unlock()
			}
		}
	}()
	if err := a.Prompt(ctx, core.Prompt{Text: "make it work"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	a.Unsubscribe(sub)
	mu.Lock()
	defer mu.Unlock()
	return a, append([]string(nil), notices...)
}

// Three of the same error earn the correction — once, not on every repeat — and
// the sixth is what ends the search for a different result from the same call.
func TestIdenticalFailuresAreCorrectedThenConcluded(t *testing.T) {
	a, notices := runBroken(t, false)

	corrections := 0
	for _, m := range a.Messages() {
		if m.Role == core.RoleSynthetic && strings.Contains(textOf(m), "完全相同的错误") {
			corrections++
			if !strings.Contains(textOf(m), "shell") {
				t.Fatalf("the correction does not name the tool: %q", textOf(m))
			}
		}
	}
	if corrections != 1 {
		t.Fatalf("corrections injected = %d, want exactly 1", corrections)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "连续失败 3 次") || !strings.Contains(joined, "纠偏") {
		t.Fatalf("no correction notice was shown: %q", joined)
	}
	if !strings.Contains(joined, "已连续失败 6 次") || !strings.Contains(joined, "已进入收尾") {
		t.Fatalf("the sixth identical failure did not conclude the turn: %q", joined)
	}
	// The turn still delivered: conclude demands an answer, it does not kill the run.
	var answered bool
	for _, m := range a.Messages() {
		if m.Role == core.RoleAssistant && strings.Contains(textOf(m), "绕开了") {
			answered = true
		}
	}
	if !answered {
		t.Fatal("the concluded turn produced no answer")
	}
}

// Five failures, five different errors: nothing here is a habit, and a guard
// that fired on plain failure counts would lecture models for hitting real and
// changing problems.
func TestDistinctFailuresEarnNoCorrection(t *testing.T) {
	a, notices := runBroken(t, true)

	for _, m := range a.Messages() {
		if m.Role == core.RoleSynthetic && strings.Contains(textOf(m), "完全相同的错误") {
			t.Fatalf("a lecture for failures nobody repeated: %q", textOf(m))
		}
	}
	joined := strings.Join(notices, "\n")
	if strings.Contains(joined, "纠偏") {
		t.Fatalf("correction fired on distinct errors: %q", joined)
	}
}
