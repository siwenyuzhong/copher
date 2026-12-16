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

// The small model the user runs answers the step after a failed tool with nothing
// at all: one newline on the thinking channel and no answer anywhere. The turn used
// to end on "model returned an empty response", which is true of that reply and
// useless to the person — the answer they wanted was one request away. So the turn
// asks again, twice, before it says so out loud.

// blankProvider streams the empty reply for the first `blanks` inference calls and
// a real answer after that.
type blankProvider struct {
	mu     sync.Mutex
	calls  int
	blanks int
	answer string
	// reason is what a blank call streams on the reasoning channel. The default
	// whitespace is the truly empty reply; real text is the model that thinks
	// through the whole reply and then stops without answering or calling.
	reason string
}

func (p *blankProvider) ID() string { return "blank" }

func (p *blankProvider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if req.MaxTokens <= 64 { // titling
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaText, Text: "Blank title"}, {Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	if n <= p.blanks {
		thought := p.reason
		if thought == "" {
			thought = "\n"
		}
		return &scriptStream{d: []provider.Delta{
			{Kind: provider.DeltaReasoning, Text: thought},
			{Kind: provider.DeltaDone},
		}, finish: "stop"}, nil
	}
	return &scriptStream{d: []provider.Delta{
		{Kind: provider.DeltaText, Text: p.answer},
		{Kind: provider.DeltaDone},
	}, finish: "stop"}, nil
}

func blankHarness(t *testing.T, blanks int, answer string) (*harness, *blankProvider) {
	t.Helper()
	h := newHarness(t)
	p := &blankProvider{blanks: blanks, answer: answer}
	h.reg.Register(p, config.Provider{
		Type:   "blank",
		Models: []config.ModelConfig{{ID: "b1"}},
	})
	return h, p
}

// blankRun prompts and waits for the turn to settle, returning the actor, the
// failure it ended with ("" when it finished cleanly) and the notices it emitted.
func modelRun(t *testing.T, h *harness, model, prompt string) (*session.Actor, string, []string) {
	t.Helper()
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "blank", Model: model})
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
				select {
				case failed <- msg:
				default:
				}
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
	msg := ""
	select {
	case msg = <-failed:
	case <-time.After(2 * time.Second):
	}
	a.Unsubscribe(sub)
	wg.Wait()
	return a, msg, notices
}

// blankRun prompts the blank provider's model and waits for the turn to settle.
func blankRun(t *testing.T, h *harness, prompt string) (*session.Actor, string, []string) {
	return modelRun(t, h, "blank/b1", prompt)
}

func answerText(a *session.Actor) (text string, errs []string, synthetic int) {
	for _, m := range a.Messages() {
		switch m.Role {
		case core.RoleAssistant:
			if m.Error != "" {
				errs = append(errs, m.Error)
			}
			for _, p := range m.Parts {
				if p.Type == core.PartText {
					text += p.Text
				}
			}
		case core.RoleSynthetic:
			synthetic++
		}
	}
	return text, errs, synthetic
}

// One blank reply is a hiccup: the turn asks again and the answer arrives, with no
// error on anybody's face.
func TestABlankReplyIsAskedAgain(t *testing.T) {
	h, p := blankHarness(t, 1, "磁盘 89% 满，需要我清理吗？")
	a, fail, notices := blankRun(t, h, "看看服务器磁盘")
	if fail != "" {
		t.Fatalf("the turn gave up on one blank reply: %s", fail)
	}
	text, errs, synthetic := answerText(a)
	if len(errs) > 1 {
		t.Fatalf("the turn left more than one error: %v", errs)
	}
	if !strings.Contains(text, "89%") {
		t.Fatalf("the answer never arrived: %q", text)
	}
	if synthetic != 1 {
		t.Fatalf("synthetic nudges = %d, want the one re-ask", synthetic)
	}
	joined := strings.Join(notices, " | ")
	if !strings.Contains(joined, "上一条回复为空") {
		t.Errorf("the retry was never said out loud: %q", joined)
	}
	if p.calls != 2 {
		t.Errorf("inference calls = %d, want 2 (the blank one and the re-ask)", p.calls)
	}
}

// A reply can end on the reasoning channel alone: the model thinks the whole
// thing through and then stops, with no answer and no call. That is not an answer,
// and the turn used to file it as one — leaving a full thinking block with nothing
// under it, which reads exactly like the agent quitting. The re-ask names what is
// missing and asks for an action.
func TestAReasoningOnlyReplyIsAskedToAct(t *testing.T) {
	h, p := blankHarness(t, 1, "磁盘 89% 满，需要我清理吗？")
	p.reason = "用户要看磁盘。先想想要用哪条命令……"
	a, fail, notices := blankRun(t, h, "看看服务器磁盘")
	if fail != "" {
		t.Fatalf("the turn gave up on a reasoning-only reply: %s", fail)
	}
	text, _, synthetic := answerText(a)
	if !strings.Contains(text, "89%") {
		t.Fatalf("the answer never arrived: %q", text)
	}
	if synthetic != 1 {
		t.Fatalf("synthetic nudges = %d, want the one re-ask", synthetic)
	}
	joined := strings.Join(notices, " | ")
	if !strings.Contains(joined, "只有思考") {
		t.Errorf("the retry did not say what was wrong with the reply: %q", joined)
	}
	nudges := syntheticTexts(a)
	if len(nudges) != 1 || !strings.Contains(nudges[0], "2–4 步") {
		t.Errorf("the re-ask must ask for a plan and an action, got %q", nudges)
	}
	if p.calls != 2 {
		t.Errorf("inference calls = %d, want 2 (the thought-only reply and the re-ask)", p.calls)
	}
}

// When every retry ends the same way, the turn reports the real shape of the
// failure instead of calling it empty.
func TestAModelThatOnlyThinksStillReports(t *testing.T) {
	h, p := blankHarness(t, 9, "never reached")
	p.reason = "想了很久，什么也没做。"
	_, fail, _ := blankRun(t, h, "看看服务器磁盘")
	if !strings.Contains(fail, "only reasoning") {
		t.Fatalf("turn failure = %q, want it to name the reasoning-only reply", fail)
	}
	if !strings.Contains(fail, "2 retries") {
		t.Errorf("the error does not count the retries: %q", fail)
	}
	if p.calls != 3 {
		t.Errorf("inference calls = %d, want 3 (the reply plus two re-asks)", p.calls)
	}
}

func syntheticTexts(a *session.Actor) []string {
	var out []string
	for _, m := range a.Messages() {
		if m.Role != core.RoleSynthetic {
			continue
		}
		for _, p := range m.Parts {
			if p.Type == core.PartText {
				out = append(out, p.Text)
			}
		}
	}
	return out
}

// A model that keeps answering with nothing must not spin the loop: the retries are
// bounded, and when they run out the turn says so, counting them.
func TestAModelThatStaysBlankStillReports(t *testing.T) {
	h, p := blankHarness(t, 9, "never reached")
	a, fail, _ := blankRun(t, h, "看看服务器磁盘")
	if !strings.Contains(fail, "empty response") {
		t.Fatalf("turn failure = %q, want the empty-response error", fail)
	}
	if !strings.Contains(fail, "2 retries") {
		t.Errorf("the error does not count the retries: %q", fail)
	}
	if p.calls != 3 {
		t.Errorf("inference calls = %d, want 3 (the reply plus two re-asks)", p.calls)
	}
	if _, _, synthetic := answerText(a); synthetic != 2 {
		t.Errorf("synthetic nudges = %d, want 2", synthetic)
	}
}
