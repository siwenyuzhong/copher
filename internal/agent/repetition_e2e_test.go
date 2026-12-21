package agent_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"copher/internal/config"
	"copher/internal/provider"
)

// A model can degenerate inside one stream: the same "让我读 X。继续。" said
// hundreds of times until the output cap, then the resume loops again. The turn
// must cut the stream, say so, and ask for an action instead of burning the
// whole turn on the echo.

const degenerateThought = "让我读 MessageItem 1-60。继续。我需要看 UserRow。读。"

// The cycle from the skill-install turn: every piece is one to four runes, so
// the sentence-length test never sees it. The diversity test must.
const degenerateShortCycle = "好。执行。好。我执行。好。让我执行。好。执行。好。我执行。好。最终。好。执行。"

func TestAShortPhraseLoopIsCutAndAskedAgain(t *testing.T) {
	h, p := blankHarness(t, 1, "两个 skill 已安装并确认加载。")
	p.reason = strings.Repeat(degenerateShortCycle, 200)
	a, fail, notices := blankRun(t, h, "安装这两个 skill")
	if fail != "" {
		t.Fatalf("the turn gave up on one looped stream: %s", fail)
	}
	text, _, synthetic := answerText(a)
	if !strings.Contains(text, "已安装") {
		t.Fatalf("the answer never arrived: %q", text)
	}
	if synthetic != 1 {
		t.Fatalf("synthetic nudges = %d, want the one correction", synthetic)
	}
	joined := strings.Join(notices, " | ")
	if !strings.Contains(joined, "重复循环") {
		t.Errorf("the cut was never said out loud: %q", joined)
	}
	if p.calls != 2 {
		t.Errorf("inference calls = %d, want 2 (the looped one and the re-ask)", p.calls)
	}
}

func TestARepetitionLoopIsCutAndAskedAgain(t *testing.T) {
	h, p := blankHarness(t, 1, "检查完成，路径点击已生效。")
	p.reason = strings.Repeat(degenerateThought, 80)
	a, fail, notices := blankRun(t, h, "看看消息渲染")
	if fail != "" {
		t.Fatalf("the turn gave up on one looped stream: %s", fail)
	}
	text, _, synthetic := answerText(a)
	if !strings.Contains(text, "路径点击") {
		t.Fatalf("the answer never arrived: %q", text)
	}
	if synthetic != 1 {
		t.Fatalf("synthetic nudges = %d, want the one correction", synthetic)
	}
	joined := strings.Join(notices, " | ")
	if !strings.Contains(joined, "重复循环") {
		t.Errorf("the cut was never said out loud: %q", joined)
	}
	if p.calls != 2 {
		t.Errorf("inference calls = %d, want 2 (the looped one and the re-ask)", p.calls)
	}
}

func TestLoopBreakBudgetComesFromLimits(t *testing.T) {
	h, p := blankHarness(t, 99, "never reached")
	h.cfg.Limits.LoopBreaks = 1
	p.reason = strings.Repeat(degenerateThought, 80)
	a, fail, notices := blankRun(t, h, "看看消息渲染")
	if fail != "" {
		t.Fatalf("a concluded turn should end cleanly, got: %s", fail)
	}
	if len(notices) == 0 || !strings.Contains(notices[0], "1/1") {
		t.Fatalf("notice never reported the configured budget: %v", notices)
	}
	text, _, synthetic := answerText(a)
	if !strings.Contains(text, "输出陷入重复循环") {
		t.Fatalf("the turn never said where it stopped: %q", text)
	}
	// One correction, one conclude, then the final cut: three streams, no more.
	if p.calls != 3 {
		t.Errorf("inference calls = %d, want 3 (loop, 1 correction, conclude)", p.calls)
	}
	if synthetic != 2 {
		t.Errorf("synthetic messages = %d, want 2 (1 correction + 1 conclude)", synthetic)
	}
}

func TestAModelThatKeepsLoopingIsConcluded(t *testing.T) {
	h, p := blankHarness(t, 99, "never reached")
	p.reason = strings.Repeat(degenerateThought, 80)
	a, fail, _ := blankRun(t, h, "看看消息渲染")
	if fail != "" {
		t.Fatalf("a concluded turn should end cleanly, got: %s", fail)
	}
	text, _, synthetic := answerText(a)
	if !strings.Contains(text, "输出陷入重复循环，已在此收尾") {
		t.Fatalf("the turn never said where it stopped: %q", text)
	}
	// Two corrections, one conclude, then the final cut: four streams, no more.
	if p.calls != 4 {
		t.Errorf("inference calls = %d, want 4 (loop, 2 corrections, conclude, final cut)", p.calls)
	}
	if synthetic != 3 {
		t.Errorf("synthetic messages = %d, want 3 (2 corrections + 1 conclude)", synthetic)
	}
}

// loopToolProvider alternates a degenerate stream with an executed tool call: the
// shape that used to buy the repetition guard a fresh budget on every step.
type loopToolProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *loopToolProvider) ID() string { return "looptool" }

func (p *loopToolProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Loop title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	switch {
	case n <= 5 && n%2 == 1:
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaReasoning, Text: strings.Repeat(degenerateThought, 80)},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	case n <= 4:
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: fmt.Sprintf("call_%d", n), ToolName: "glob"},
			{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: `{"pattern":"*.go"}`},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	default:
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "已交付，收尾完成。"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
}

// The turn that went five rounds without ever concluding: every executed tool
// reset the repetition budget, so a model alternating one tool call with one
// degenerate stream paid the ceiling out a step at a time and looped until the
// step limit. The budget belongs to the turn; an executed tool does not refill it.
func TestExecutedToolsDoNotRefillTheRepetitionBudget(t *testing.T) {
	h := newHarness(t)
	h.cfg.Limits.LoopBreaks = 2
	p := &loopToolProvider{}
	h.reg.Register(p, config.Provider{Type: "looptool", Models: []config.ModelConfig{{ID: "b1"}}})
	a, fail, notices := modelRun(t, h, "looptool/b1", "看看消息渲染")
	if fail != "" {
		t.Fatalf("the concluded turn should end cleanly, got: %s", fail)
	}
	if joined := strings.Join(notices, " | "); !strings.Contains(joined, "2/2") {
		t.Fatalf("the repetition budget was never reported as spent: %q", joined)
	}
	if joined := strings.Join(syntheticTexts(a), " | "); !strings.Contains(joined, "输出反复陷入重复循环") {
		t.Fatalf("the turn never concluded on the loop: %q", joined)
	}
	// Loop, tool, loop, tool, loop, conclude, answer: seven streams, no more. A
	// refilled budget would keep the alternation running to the step ceiling.
	if p.calls > 7 {
		t.Errorf("inference calls = %d; the loop ran on past its budget", p.calls)
	}
	if text, _, _ := answerText(a); !strings.Contains(text, "已交付") {
		t.Errorf("the turn never delivered after the conclusion: %q", text)
	}
}
