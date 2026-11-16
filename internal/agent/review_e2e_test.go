package agent_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// The reviewer is a second model paid to disagree, so the assertions that matter are
// about the loop: does a rejection actually get back to the author, does it happen
// once rather than forever, and does a reviewer that never gets consulted cost
// anything.

const reviewMark = "[系统] 复核智能体不认可"

// reviewer records what the gate asked and answers with a canned verdict, standing in
// for the child session so the test does not depend on a model's formatting.
type reviewer struct {
	mu     sync.Mutex
	briefs []string
}

func runReviewTurn(t *testing.T, verdict string, prompt string) (*harness, *reviewer, []*core.Message, []core.Event) {
	t.Helper()
	h := newHarness(t)
	// The verification gate is the cheaper one and it would fire first on a turn that
	// wrote a file without testing it; this test is about the reviewer.
	off := false
	on := true
	ag := h.cfg.Agents["build"]
	ag.Verification = &off
	ag.Review = &on
	h.cfg.Agents["build"] = ag

	r := &reviewer{}
	h.eng.SetSpawner(func(_ context.Context, _ core.Session, name, brief string, _ core.SpawnOptions) (core.SpawnResult, error) {
		r.mu.Lock()
		r.briefs = append(r.briefs, name+"\n"+brief)
		r.mu.Unlock()
		return core.SpawnResult{SessionID: "sub_test", Text: verdict}, nil
	})

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "review", Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := startCollect(a)
	if c == nil {
		t.Fatal("subscribe")
	}
	if err := a.Prompt(ctx, core.Prompt{Text: prompt}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return h, r, a.Messages(), append([]core.Event(nil), c.evs...)
}

func reviewDemands(msgs []*core.Message) []string {
	var out []string
	for _, m := range msgs {
		if m.Role != core.RoleSynthetic {
			continue
		}
		for _, p := range m.Parts {
			if p.Type == core.PartText && strings.Contains(p.Text, reviewMark) {
				out = append(out, p.Text)
			}
		}
	}
	return out
}

func notices(evs []core.Event) []map[string]any {
	var out []map[string]any
	for _, e := range evs {
		if e.Type != core.EvNotice {
			continue
		}
		if m, ok := e.Data.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// A rejection is only worth having if the author sees it and gets to answer.
func TestReviewerRejectionIsSentBack(t *testing.T) {
	_, r, msgs, evs := runReviewTurn(t,
		"The parser never checks the empty input.\nVERDICT: fail",
		`[[tool]] write {"path":"parser.go","content":"package p\n"}`)
	demands := reviewDemands(msgs)
	if len(demands) != 1 {
		t.Fatalf("reviewer rejected and the author was held %d times, want exactly 1", len(demands))
	}
	if !strings.Contains(demands[0], "empty input") {
		t.Fatalf("the finding was not handed to the author: %q", demands[0])
	}
	if len(r.briefs) != 1 {
		t.Fatalf("the reviewer was run %d times, want once", len(r.briefs))
	}
	// The brief is the only thing the child knows: it must name the file and the ask.
	if !strings.HasPrefix(r.briefs[0], "review\n") {
		t.Fatalf("the gate asked for agent %q, want the review persona", r.briefs[0])
	}
	if !strings.Contains(r.briefs[0], "parser.go") {
		t.Fatalf("brief did not name what was written: %q", r.briefs[0])
	}
	if !strings.Contains(r.briefs[0], "What was asked:") {
		t.Fatalf("brief did not carry the ask: %q", r.briefs[0])
	}
	var warned bool
	for _, n := range notices(evs) {
		if n["level"] == "warn" && strings.Contains(toString(n["message"]), "复核未通过") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("the rejection was silent on the bus: %v", notices(evs))
	}
	// And the turn still ended, with the file it wrote intact.
	if last := msgs[len(msgs)-1]; last.Role == core.RoleSynthetic {
		t.Fatalf("the turn ended on the injection instead of an answer")
	}
}

// A pass must not cost a round trip, and must still be visible: the user cannot tell
// "reviewed and clean" from "never reviewed" without the notice.
func TestReviewerPassEndsTheTurn(t *testing.T) {
	_, r, msgs, evs := runReviewTurn(t, "The change does what was asked.\nVERDICT: pass",
		`[[tool]] write {"path":"a.go","content":"package p\n"}`)
	if got := reviewDemands(msgs); len(got) != 0 {
		t.Fatalf("a passing review reinjected %d times", len(got))
	}
	if len(r.briefs) != 1 {
		t.Fatalf("reviewer ran %d times, want once", len(r.briefs))
	}
	var said bool
	for _, n := range notices(evs) {
		if strings.Contains(toString(n["message"]), "复核通过") {
			said = true
		}
	}
	if !said {
		t.Fatalf("a clean review went unannounced: %v", notices(evs))
	}
}

// Reading the repository is not work for a second model to judge, and a child session
// is a real model run: the gate has to stay off on turns that changed nothing.
func TestReviewerNotConsultedOnAReadOnlyTurn(t *testing.T) {
	_, r, msgs, _ := runReviewTurn(t, "VERDICT: fail", `[[tool]] glob {"pattern":"*"}`)
	if len(r.briefs) != 0 {
		t.Fatalf("a turn that only read the tree paid for a reviewer: %q", r.briefs[0])
	}
	if got := reviewDemands(msgs); len(got) != 0 {
		t.Fatalf("read-only turn was sent back %d times", len(got))
	}
}

// A reviewer that never produces the verdict line is the reviewer failing, not the
// change failing. Failing closed here would let a malformed review stop every turn.
func TestAMalformedReviewFailsOpen(t *testing.T) {
	_, _, msgs, evs := runReviewTurn(t, "I am not sure how to judge this.",
		`[[tool]] write {"path":"a.go","content":"package p\n"}`)
	if got := reviewDemands(msgs); len(got) != 0 {
		t.Fatalf("an answer with no verdict rejected the turn %d times", len(got))
	}
	var warned bool
	for _, n := range notices(evs) {
		if n["level"] == "warn" {
			warned = true
		}
	}
	if !warned {
		t.Fatal("the reviewer failed and said nothing about it")
	}
}

// Off is off: the gates are opt-in, so no built-in agent — build included — pays
// for a reviewer it did not ask for, and a turn ends at its answer.
func TestReviewerStaysOffForOtherAgents(t *testing.T) {
	h := newHarness(t)
	if h.cfg.Agents["plan"].ReviewWanted(h.cfg.Review.Enabled) {
		t.Fatal("plan turned on the reviewer; no agent is meant to carry it by default")
	}
	if h.cfg.Agents["build"].ReviewWanted(h.cfg.Review.Enabled) {
		t.Fatal("build carries the reviewer by default; the gate is opt-in")
	}
	if _, ok := h.cfg.Agents["review"]; !ok {
		t.Fatal("the reviewer persona is missing from the built-in agents")
	}
	// The reviewer must not be able to write: a persona that can change the tree can
	// satisfy its own complaint, and the gate becomes a loop with no exit.
	if h.cfg.Agents["review"].Mode != "subagent" {
		t.Fatalf("reviewer mode = %q, want subagent so it can read code", h.cfg.Agents["review"].Mode)
	}
	for _, forbidden := range []string{"write", "edit", "multi_edit", "patch", "shell", "task", "spawn"} {
		for _, name := range h.cfg.Agents["review"].Tools {
			if name == forbidden {
				t.Fatalf("reviewer was given %q", forbidden)
			}
		}
	}
	if h.cfg.Review.Enabled {
		t.Fatal("the reviewer is on globally; it is opt-in")
	}
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
