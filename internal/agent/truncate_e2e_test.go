package agent_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/session"
)

type scriptTurn struct {
	text   string
	tool   string // tool name to call; "" for none
	args   string // raw JSON arguments for the tool
	finish string // finish_reason the stream reports
	err    string // when set, the stream dies with this error after the deltas
}

// scriptProvider replays fixed turns and reports each turn's finish reason, so
// truncation ("length") and resume behaviour is testable without a live model.
type scriptProvider struct {
	mu       sync.Mutex
	turns    []scriptTurn
	calls    int
	caps     []int // MaxTokens of each accepted inference request
	capLimit int   // when > 0, refuse requests whose MaxTokens exceeds it
}

func (p *scriptProvider) ID() string { return "script" }

func (p *scriptProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	// The automatic title runs through the same session model. Engine.Title asks
	// for a 64-token budget, which no inference turn does, so the script answers
	// it without consuming a turn.
	if req.MaxTokens <= 64 {
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Scripted title"},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	if p.capLimit > 0 && req.MaxTokens > p.capLimit {
		p.mu.Unlock()
		return nil, &provider.HTTPError{Status: 400,
			Body: fmt.Sprintf("max_tokens is too large: %d > %d", req.MaxTokens, p.capLimit)}
	}
	p.caps = append(p.caps, req.MaxTokens)
	i := p.calls
	if i >= len(p.turns) {
		i = len(p.turns) - 1
	}
	p.calls++
	p.mu.Unlock()
	t := p.turns[i]
	var ds []provider.Delta
	if t.text != "" {
		ds = append(ds, provider.Delta{Kind: provider.DeltaText, Text: t.text})
	}
	if t.tool != "" {
		ds = append(ds,
			provider.Delta{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_script", ToolName: t.tool},
			provider.Delta{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: t.args},
		)
		if t.err == "" {
			ds = append(ds, provider.Delta{Kind: provider.DeltaToolEnd, ToolIndex: 0})
		}
	}
	if t.err == "" {
		ds = append(ds, provider.Delta{Kind: provider.DeltaDone})
	}
	return &scriptStream{d: ds, finish: t.finish, err: t.err}, nil
}

type scriptStream struct {
	d      []provider.Delta
	i      int
	finish string
	err    string
}

func (s *scriptStream) Recv() (provider.Delta, error) {
	if s.i >= len(s.d) {
		if s.err != "" {
			return provider.Delta{}, errors.New(s.err)
		}
		return provider.Delta{}, io.EOF
	}
	d := s.d[s.i]
	s.i++
	return d, nil
}

func (s *scriptStream) Close() error   { return nil }
func (s *scriptStream) Finish() string { return s.finish }

func (p *scriptProvider) requestedCaps() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.caps...)
}

func scriptHarness(t *testing.T, turns ...scriptTurn) (*harness, *scriptProvider) {
	t.Helper()
	h := newHarness(t)
	p := &scriptProvider{turns: turns}
	h.reg.Register(p, config.Provider{
		Type:   "script",
		Models: []config.ModelConfig{{ID: "s1"}},
	})
	return h, p
}

func scriptSession(t *testing.T, h *harness, prompt string) *session.Actor {
	t.Helper()
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "truncation", Model: "script/s1"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: prompt}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	return a
}

// A reply cut off by the output cap used to end the turn in silence: the agent
// stopped mid-sentence and no error was raised anywhere. The engine now resumes
// it with a synthetic nudge and the answer lands whole.
func TestTruncatedReplyResumesTurn(t *testing.T) {
	h, _ := scriptHarness(t,
		scriptTurn{text: "让我验证一下能否编译：", finish: "length"},
		scriptTurn{text: "编译通过，计算器已就绪。", finish: "stop"},
	)
	a := scriptSession(t, h, "build a calculator")

	msgs := a.Messages()
	var synthetic, final string
	var asst int
	for _, m := range msgs {
		switch m.Role {
		case core.RoleAssistant:
			asst++
			for _, p := range m.Parts {
				if p.Type == core.PartText {
					final = p.Text
				}
				if m.Error != "" {
					t.Fatalf("assistant message carries error: %s", m.Error)
				}
			}
		case core.RoleSynthetic:
			synthetic = m.Parts[0].Text
		}
	}
	if asst != 2 {
		t.Fatalf("assistant messages = %d, want 2 (the cut-off one plus the resumed answer)", asst)
	}
	if !strings.Contains(synthetic, "截断") {
		t.Fatalf("no synthetic resume note in messages: %q", synthetic)
	}
	if !strings.Contains(final, "计算器已就绪") {
		t.Fatalf("final answer = %q, want the resumed text", final)
	}
}

// A tool call that the cap cut in the middle must not run with half-written
// arguments: it is dropped, reported, and the model is asked to continue.
func TestTruncatedToolCallDroppedAndResumed(t *testing.T) {
	h, _ := scriptHarness(t,
		scriptTurn{
			text:   "我来创建 index.html，然后",
			tool:   "glob",
			args:   `{"pattern": "static/**`,
			finish: "length",
		},
		scriptTurn{tool: "glob", args: `{"pattern": "*.go"}`, finish: "tool_calls"},
		scriptTurn{text: "全部完成。", finish: "stop"},
	)
	a := scriptSession(t, h, "finish the project")

	var cutErr, cutState, final string
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		for _, p := range m.Parts {
			if p.Tool != nil && strings.HasPrefix(p.Tool.RawInput, `{"pattern": "static`) {
				cutErr = p.Tool.Error
				cutState = string(p.Tool.State)
			}
			if p.Type == core.PartText && p.Text != "" {
				final = p.Text
			}
		}
	}
	if cutState != string(core.StateError) || !strings.Contains(cutErr, "truncated") {
		t.Fatalf("truncated call should be an error part, got state=%s err=%q", cutState, cutErr)
	}
	if !strings.Contains(final, "全部完成") {
		t.Fatalf("turn did not carry on to the final answer: %q", final)
	}
}

// A truncated reply widens the next request instead of resuming at the same
// width: the configured 8192 doubles per truncation up to the 32768 ceiling.
func TestTruncationRaisesOutputCap(t *testing.T) {
	h, p := scriptHarness(t,
		scriptTurn{text: "第一段。", finish: "length"},
		scriptTurn{text: "第二段。", finish: "length"},
		scriptTurn{text: "第三段，完整答案。", finish: "stop"},
	)
	a := scriptSession(t, h, "write a long answer")

	caps := p.requestedCaps()
	want := []int{8192, 16384, 32768}
	if len(caps) != len(want) {
		t.Fatalf("requested caps = %v, want %v", caps, want)
	}
	for i := range want {
		if caps[i] != want[i] {
			t.Fatalf("requested caps = %v, want %v", caps, want)
		}
	}
	var final string
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		if m.Error != "" {
			t.Fatalf("assistant message carries error: %s", m.Error)
		}
		for _, pt := range m.Parts {
			if pt.Type == core.PartText && pt.Text != "" {
				final = pt.Text
			}
		}
	}
	if !strings.Contains(final, "完整答案") {
		t.Fatalf("final answer = %q, want the resumed text", final)
	}
}

// A gateway that refuses the widened cap gets the configured one back, and
// the turn stops boosting: the answer still lands without an error.
func TestTruncationBoostFallsBackWhenGatewayRefuses(t *testing.T) {
	h, p := scriptHarness(t,
		scriptTurn{text: "前半。", finish: "length"},
		scriptTurn{text: "后半，答案完整。", finish: "stop"},
	)
	p.capLimit = 8192
	a := scriptSession(t, h, "write a long answer")

	caps := p.requestedCaps()
	if len(caps) != 2 {
		t.Fatalf("accepted requests = %d (caps %v), want 2: the refused boost must be retried once at the base cap", len(caps), caps)
	}
	for _, c := range caps {
		if c != 8192 {
			t.Fatalf("caps = %v, want the base cap after the refusal", caps)
		}
	}
	var final string
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		if m.Error != "" {
			t.Fatalf("assistant message carries error: %s", m.Error)
		}
		for _, pt := range m.Parts {
			if pt.Type == core.PartText && pt.Text != "" {
				final = pt.Text
			}
		}
	}
	if !strings.Contains(final, "答案完整") {
		t.Fatalf("final answer = %q, want the resumed text", final)
	}
}

// A reply that truncates past the resume budget used to kill the turn with an
// error. It now forces a conclusion, and a conclusion that truncates too keeps
// the partial answer and ends cleanly.
func TestTruncationExhaustionConcludesInsteadOfErroring(t *testing.T) {
	h, _ := scriptHarness(t,
		scriptTurn{text: "一直说到被截断。", finish: "length"},
	)
	a := scriptSession(t, h, "keep talking forever")

	var final string
	var concluded bool
	for _, m := range a.Messages() {
		switch m.Role {
		case core.RoleAssistant:
			if m.Error != "" {
				t.Fatalf("assistant message carries error: %s", m.Error)
			}
			for _, pt := range m.Parts {
				if pt.Type == core.PartText && pt.Text != "" {
					final = pt.Text
				}
			}
		case core.RoleSynthetic:
			if strings.Contains(m.Parts[0].Text, "回复已 4 次达到输出长度上限") {
				concluded = true
			}
		}
	}
	if !concluded {
		t.Fatal("no forced conclusion after the resume budget was spent")
	}
	if !strings.Contains(final, "已在此收尾") {
		t.Fatalf("final answer = %q, want the partial text closed with a note", final)
	}
}

// A gateway can die inside a tool call's arguments and report a provider error
// instead of a length finish (Spark: "tool call stream ended before" the closing
// tool_call tag). The turn must not die on that string, and the half-written
// call must not run: it is dropped like a length cut and the resume carries on.
func TestCutToolStreamResumesInsteadOfErroring(t *testing.T) {
	cutErr := "provider error: Spark tool call stream ended before </tool_" + "call>"
	h, _ := scriptHarness(t,
		scriptTurn{
			text: "我来编写手册生成脚本：",
			tool: "write",
			args: `{"path": "manual.py", "content": "print('hel`,
			err:  cutErr,
		},
		scriptTurn{tool: "write", args: `{"path": "manual.py", "content": "print('hello')"}`, finish: "tool_calls"},
		scriptTurn{text: "手册脚本已写入。", finish: "stop"},
	)
	a := scriptSession(t, h, "write the manual script")

	var cutState, cutMsg, final string
	var wrote bool
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		if m.Error != "" {
			t.Fatalf("assistant message carries error: %s", m.Error)
		}
		for _, p := range m.Parts {
			if p.Tool != nil && p.Tool.State == core.StateError {
				cutState = string(p.Tool.State)
				cutMsg = p.Tool.Error
			}
			if p.Tool != nil && strings.Contains(p.Tool.Output, "Wrote") {
				wrote = true
			}
			if p.Type == core.PartText && p.Text != "" {
				final = p.Text
			}
		}
	}
	if cutState != string(core.StateError) || !strings.Contains(cutMsg, "truncated") {
		t.Fatalf("cut call should be a dropped error part, got state=%s err=%q", cutState, cutMsg)
	}
	if !wrote {
		t.Fatal("the retried write never ran: no tool output reports bytes written")
	}
	if !strings.Contains(final, "手册脚本已写入") {
		t.Fatalf("turn did not carry on to the final answer: %q", final)
	}
}

// The same cut can land before any argument byte arrives. The call then has an
// empty RawInput, which must not be coerced into "{}" and run as a no-argument
// write: that is exactly how a cut stream used to leave an empty file behind.
func TestCutToolStreamWithNoArgsDropsCall(t *testing.T) {
	h, _ := scriptHarness(t,
		scriptTurn{
			tool: "write",
			err:  "provider error: Spark tool call stream ended before </tool_" + "call>",
		},
		scriptTurn{tool: "write", args: `{"path": "manual.py", "content": "ok"}`, finish: "tool_calls"},
		scriptTurn{text: "完成。", finish: "stop"},
	)
	a := scriptSession(t, h, "write the manual script")

	var dropped, ran int
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		if m.Error != "" {
			t.Fatalf("assistant message carries error: %s", m.Error)
		}
		for _, p := range m.Parts {
			if p.Tool == nil {
				continue
			}
			if p.Tool.State == core.StateError {
				dropped++
			}
			if strings.Contains(p.Tool.Output, "Wrote") {
				ran++
			}
		}
	}
	if dropped != 1 || ran != 1 {
		t.Fatalf("dropped=%d ran=%d, want the empty cut call dropped and the retry run once", dropped, ran)
	}
}
