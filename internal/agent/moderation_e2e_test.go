package agent_test

import (
	"context"
	"errors"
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

// 网关的内容审核拦下回复，有三种长相：请求直接被拒、流到一半报错、以及根本不报错只把
// finish 写成 content_filter 的戛然而止。三种过去都往用户脸上甩一行厂商英文
// （"provider error: Output data may contain inappropriate content."），读起来像任务
// 崩了 —— 于是一个已经交付了一半的回答被重跑一遍，再吃一次同样的沉默。
//
// 现在它按"这一回合答完了"收尾：已经流出的留着，补一句中文说清缺口，turn.finished 的
// reason 记下是 filtered 而不是 clean。

const refusalText = "provider error: Output data may contain inappropriate content."

type filterTurn struct {
	text      string // 在被拦下之前流出来的正文
	tool      string // 一次被裁在半路的工具调用（args 只写了一半）
	finish    string // 网关自己说它是为什么停的
	streamErr bool   // 错误出在流里（而不是请求被拒）
	refuse    bool   // 请求直接被拒：一个字的正文都不会流出来
}

type filterProvider struct {
	mu      sync.Mutex
	turns   []filterTurn
	calls   int
	message string
}

func (p *filterProvider) ID() string { return "filter" }

func (p *filterProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // 自动起标题那一次
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Filtered title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	i := p.calls
	if i >= len(p.turns) {
		i = len(p.turns) - 1
	}
	p.calls++
	p.mu.Unlock()
	t := p.turns[i]
	if t.refuse {
		return nil, &provider.HTTPError{Status: 400, Body: `{"error":{"message":"` + p.message + `"}}`}
	}
	var ds []provider.Delta
	if t.text != "" {
		ds = append(ds, provider.Delta{Kind: provider.DeltaText, Text: t.text})
	}
	if t.tool != "" {
		ds = append(ds,
			provider.Delta{Kind: provider.DeltaToolStart, ToolIndex: 0, ToolID: "call_filter", ToolName: t.tool},
			provider.Delta{Kind: provider.DeltaToolArgs, ToolIndex: 0, Args: `{"path": "out.txt", "cont`},
		)
	}
	s := &filterStream{d: ds, finish: t.finish}
	if t.streamErr {
		s.err = errors.New(p.message)
	}
	return s, nil
}

// filterStream 是那条被拦下的流：正文（也许还有一个残缺的调用）之后，要么报错，
// 要么静悄悄地结束。
type filterStream struct {
	d      []provider.Delta
	i      int
	finish string
	err    error
}

func (s *filterStream) Recv() (provider.Delta, error) {
	if s.i >= len(s.d) {
		if s.err != nil {
			return provider.Delta{}, s.err
		}
		return provider.Delta{}, io.EOF
	}
	d := s.d[s.i]
	s.i++
	return d, nil
}

func (s *filterStream) Close() error   { return nil }
func (s *filterStream) Finish() string { return s.finish }

func filterHarness(t *testing.T, message string, turns ...filterTurn) (*harness, *filterProvider) {
	t.Helper()
	h := newHarness(t)
	p := &filterProvider{turns: turns, message: message}
	h.reg.Register(p, config.Provider{
		Type:   "filter",
		Models: []config.ModelConfig{{ID: "f1"}},
	})
	return h, p
}

// filterRun 跑一句提问，返回会话、这一回合是否以错误收场、以及那一条 turn.finished 的 reason。
func filterRun(t *testing.T, h *harness, prompt string) (*session.Actor, string) {
	t.Helper()
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "filter", Model: "filter/f1"})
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
	defer func() { a.Unsubscribe(sub) }()
	failed := make(chan string, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range sub.C {
			if ev.Type != core.EvTurnFailed {
				continue
			}
			data, _ := ev.Data.(map[string]any)
			msg, _ := data["error"].(string)
			select {
			case failed <- msg:
			default:
			}
		}
	}()
	if err := a.Prompt(ctx, core.Prompt{Text: prompt}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	msg := ""
	select {
	case msg = <-failed:
	case <-time.After(200 * time.Millisecond):
	}
	a.Unsubscribe(sub)
	wg.Wait()
	return a, msg
}

// 已经流出来的正文与那句说明，从消息历史里读出来。
func filterText(a *session.Actor) (text string, errs []string, toolErrs []string) {
	for _, m := range a.Messages() {
		if m.Role != core.RoleAssistant {
			continue
		}
		if m.Error != "" {
			errs = append(errs, m.Error)
		}
		for _, p := range m.Parts {
			if p.Type == core.PartText {
				text += p.Text
			}
			if p.Tool != nil && p.Tool.Error != "" {
				toolErrs = append(toolErrs, p.Tool.Name+": "+p.Tool.Error)
			}
		}
	}
	return text, errs, toolErrs
}

// 流到一半被拦：半句话留着，缺口说清楚，这一回合不算失败。
func TestAFilteredStreamFinishesTheTurnWithoutAnError(t *testing.T) {
	h, _ := filterHarness(t, refusalText, filterTurn{
		text:      "服务器磁盘还剩 89%，清理的话可以先从",
		streamErr: true, // 网关在流到一半时把那句 "inappropriate content" 塞回来
	})
	a, fail := filterRun(t, h, "看看服务器磁盘")
	if fail != "" {
		t.Fatalf("the turn ended in a failure over a content filter: %s", fail)
	}
	text, errs, _ := filterText(a)
	if !strings.Contains(text, "89%") {
		t.Fatalf("what already streamed was thrown away: %q", text)
	}
	if !strings.Contains(text, "内容审核") {
		t.Fatalf("the withheld part was never said in the user's own language: %q", text)
	}
	for _, e := range errs {
		if strings.Contains(e, "inappropriate content") {
			t.Fatalf("the vendor's English is still on the user's face: %q", e)
		}
	}
	if r := finishedReason(t, h, a.ID()); !strings.HasPrefix(r, core.TurnReasonFiltered) {
		t.Errorf("turn.finished reason = %q, want the %q one", r, core.TurnReasonFiltered)
	}
}

// 静悄悄的 content_filter：网关连错误都没给，只把流收在半路。
func TestAFilteredFinishIsReportedToo(t *testing.T) {
	h, _ := filterHarness(t, refusalText, filterTurn{
		text:   "这段回答本来要说三件事，第一件是",
		finish: "content_filter",
	})
	a, fail := filterRun(t, h, "讲三件事")
	if fail != "" {
		t.Fatalf("a silent content_filter ended the turn in failure: %s", fail)
	}
	text, _, _ := filterText(a)
	if !strings.Contains(text, "内容审核") {
		t.Fatalf("the silent stop left no explanation: %q", text)
	}
}

// 请求直接被拒：一个字的正文都没有，也不该是一行红字。
func TestARefusedRequestDeliversASentenceNotAnError(t *testing.T) {
	h, _ := filterHarness(t, "内容审核未通过，请修改输入后重试", filterTurn{refuse: true})
	a, fail := filterRun(t, h, "换个说法问一次")
	if fail != "" {
		t.Fatalf("the turn failed on a moderation refusal: %s", fail)
	}
	text, errs, _ := filterText(a)
	if !strings.Contains(text, "内容审核") {
		t.Fatalf("no sentence was delivered: %q", text)
	}
	if len(errs) != 0 {
		t.Fatalf("messages still carry errors: %v", errs)
	}
}

// 审核裁在半个工具调用上：那次调用没有执行，就得说自己没执行 —— 历史里挂一笔没有结果
// 的调用，下一句请求连发都发不出去。
func TestAPartialToolCallIsClosedOut(t *testing.T) {
	h, p := filterHarness(t, refusalText, filterTurn{
		text:      "我先把它写下来",
		tool:      "write",
		streamErr: true,
	})
	a, fail := filterRun(t, h, "写个文件")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	_, _, toolErrs := filterText(a)
	if len(toolErrs) != 1 || !strings.Contains(toolErrs[0], "没有执行") {
		t.Fatalf("the cut-off call is not accounted for: %v", toolErrs)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls != 1 {
		t.Fatalf("inference calls = %d, want 1: a filtered turn does not re-ask", p.calls)
	}
}
