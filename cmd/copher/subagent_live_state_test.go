package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"copher/internal/core"
	"copher/internal/session"
)

// A delegation used to be the one blind spot of the live view, two ways over.
// The engine records a call's running state on an ephemeral delta and only
// writes it into the message when the call finishes, so the trail — which reads
// the message — kept a subagent's card at 待执行 for the whole of a life that
// can be minutes. And a child parked on an approval was not merely mislabelled:
// the relay carrying a child's progress forwarded three kinds of delta and
// dropped every other event, so an unattended question looked exactly like slow
// work, from a parent that could not see the question at all.

// recSink is a headless stand-in for the bubbletea program: the trail frames
// watchTurn hands it are what would have gone to the screen.
type recSink struct {
	mu       sync.Mutex
	messages []tea.Msg
}

func (s *recSink) Send(msg tea.Msg) {
	s.mu.Lock()
	s.messages = append(s.messages, msg)
	s.mu.Unlock()
}

// trails returns every live trail the watcher published, oldest first.
func (s *recSink) trails() [][]turnSeg {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][]turnSeg
	for _, msg := range s.messages {
		if m, ok := msg.(streamMsg); ok {
			out = append(out, m.segs)
		}
	}
	return out
}

// awaitTrail waits for a frame that satisfies want, and names what was missing
// when it does not turn up.
func (s *recSink) awaitTrail(t *testing.T, want func([]turnSeg) bool, why string) []turnSeg {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		for _, segs := range s.trails() {
			if want(segs) {
				return segs
			}
		}
		select {
		case <-deadline:
			t.Fatalf("no trail ever %s; %d frames seen", why, len(s.trails()))
			return nil
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// awaitMsg waits for any message of the kind the watcher sends beside the
// trails — the relay that hands the panel its request, for instance.
func (s *recSink) awaitMsg(t *testing.T, want func(tea.Msg) bool, why string) tea.Msg {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		s.mu.Lock()
		for _, msg := range s.messages {
			if want(msg) {
				s.mu.Unlock()
				return msg
			}
		}
		s.mu.Unlock()
		select {
		case <-deadline:
			t.Fatalf("no message that is %s; %d seen", why, len(s.trails()))
			return nil
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func liveFixture(t *testing.T) (*recSink, *session.Actor) {
	t.Helper()
	m := appModel(t)
	ctx := context.Background()
	meta, err := m.app.Sessions.Create(ctx, session.CreateInput{
		Agent: m.app.Cfg.DefaultAgent, Location: m.app.Cfg.Workdir,
	})
	if err != nil {
		t.Fatal(err)
	}
	act, err := m.app.Sessions.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, ok := act.Subscribe(act.BusLast())
	if !ok {
		t.Fatal("could not subscribe")
	}
	sink := &recSink{}
	go watchTurn(sink, act, sub)
	// The watcher outlives the assertions otherwise: an unsubscribed channel
	// closes it on the spot, so no next test's theme paint races its flushes.
	t.Cleanup(func() { act.Unsubscribe(sub) })
	return sink, act
}

// queuedSubagent is the message the engine files before it dispatches: the
// call is in it, waiting, and nothing else has arrived yet.
func queuedSubagent(sid string) *core.Message {
	return &core.Message{
		ID: "msg_live_1", SessionID: sid, Role: core.RoleAssistant,
		Parts: []*core.Part{{
			ID: "part_live_1", Type: core.PartTool, State: core.StateQueued,
			Tool: &core.ToolPart{
				CallID: "call_live_1", Name: "subagent", State: core.StateQueued,
				RawInput: `{"agent":"plan","task":"设计一次体检"}`,
			},
		}},
	}
}

func toolSegs(segs []turnSeg, name string) []turnSeg {
	var out []turnSeg
	for _, s := range segs {
		if s.kind == "tool" && strings.Contains(s.text, name) {
			out = append(out, s)
		}
	}
	return out
}

// The card leaves the queue on the delta that says it started, without waiting
// for the call to finish — which for a subagent is the whole point, because
// that is the only line the person watching has for minutes.
func TestSubagentCardStartsOnTheRunningDelta(t *testing.T) {
	sink, act := liveFixture(t)
	act.Save(core.EvMessageUpdated, queuedSubagent(act.ID()))
	sink.awaitTrail(t, func(segs []turnSeg) bool {
		lines := toolSegs(segs, "SUBAGENT")
		return len(lines) == 1 && lines[0].state == core.StateQueued
	}, "showed the queued call at all")

	act.Emit(core.EvToolDelta, map[string]any{
		"sessionID": act.ID(), "messageID": "msg_live_1", "partID": "part_live_1",
		"tool": "subagent", "callID": "call_live_1", "state": core.StateRunning,
	})
	segs := sink.awaitTrail(t, func(segs []turnSeg) bool {
		lines := toolSegs(segs, "SUBAGENT")
		return len(lines) == 1 && lines[0].state == core.StateRunning
	}, "moved the subagent card to running")

	// 待执行 is the queue's word. A row still carrying it after the delta would
	// mean the state moved without the line that renders it moving with it.
	for _, s := range toolSegs(segs, "SUBAGENT") {
		if strings.Contains(s.text, "待执行") {
			t.Fatalf("the running card still reads as queued: %q", s.text)
		}
	}
}

// A child that stops for a person says so, in the parent, with the address of
// the answer. Without the note the parent's only report is a spinner.
func TestParkedChildApprovalReachesTheParent(t *testing.T) {
	sink, act := liveFixture(t)
	act.Save(core.EvMessageUpdated, queuedSubagent(act.ID()))
	act.Emit(core.EvToolDelta, map[string]any{
		"sessionID": act.ID(), "messageID": "msg_live_1", "partID": "part_live_1",
		"tool": "subagent", "callID": "call_live_1", "state": core.StateRunning,
	})

	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "plan",
		Kind:    "waiting",
		Payload: map[string]any{"kind": "permission", "requestID": "per_1", "summary": "write internal/report.md"},
	})
	segs := sink.awaitTrail(t, func(segs []turnSeg) bool {
		for _, s := range toolSegs(segs, "plan") {
			if strings.Contains(s.text, "在等你批准") {
				return true
			}
		}
		return false
	}, "named the approval the child is parked on")
	for _, s := range toolSegs(segs, "plan") {
		if !strings.Contains(s.text, "ses_child_1") {
			t.Fatalf("the wait does not say where to answer it: %q", s.text)
		}
		if !strings.Contains(s.text, "本窗口弹窗可答") {
			t.Fatalf("the wait still sends the person to another screen: %q", s.text)
		}
		if !strings.Contains(s.text, "write internal/report.md") {
			t.Fatalf("the wait does not say what it is for: %q", s.text)
		}
	}

	// The line tells; the message answers. Without the relay the sentence
	// describes a door that was never built: the request id has to reach the
	// Update thread so the panel can raise the child's own request here.
	rm := sink.awaitMsg(t, func(m tea.Msg) bool {
		r, ok := m.(relayPermMsg)
		return ok && r.childSID == "ses_child_1" && r.requestID == "per_1"
	}, "relayPermMsg carrying the child's request")
	if got := rm.(relayPermMsg); got.sid != act.ID() || got.agent != "plan" {
		t.Fatalf("the relay names the wrong pair: %+v", got)
	}

	// Answering it has to undo the sentence: a stale "在等你批准" under a child
	// that is working again is worse than the silence this replaces.
	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "plan", Kind: "resumed",
	})
	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "plan",
		Kind:    "text",
		Payload: map[string]any{"field": "text", "delta": "继续干活"},
	})
	sink.awaitTrail(t, func(segs []turnSeg) bool {
		lines := toolSegs(segs, "继续干活")
		for _, s := range toolSegs(segs, "plan") {
			if strings.Contains(s.text, "在等你批准") {
				return false
			}
		}
		return len(lines) > 0
	}, "let the wait out after the answer")
	sink.awaitMsg(t, func(m tea.Msg) bool {
		r, ok := m.(relayPermResolvedMsg)
		return ok && r.childSID == "ses_child_1"
	}, "relayPermResolvedMsg telling the parent panel to re-check")
}

// What the child is inside reads as a tool row: one asterisk on the name, the
// same state mark in front as the parent's own rows, and the ✓ in the colour
// that means finished. The line sits under the parent's card, so two marks on
// one row and a mark that borrows the chip's colour instead of carrying its own
// are both read as noise.
func TestChildToolLineWearsOneGearAndTheStateMark(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	sink, act := liveFixture(t)
	act.Save(core.EvMessageUpdated, queuedSubagent(act.ID()))
	act.Emit(core.EvToolDelta, map[string]any{
		"sessionID": act.ID(), "messageID": "msg_live_1", "partID": "part_live_1",
		"tool": "subagent", "callID": "call_live_1", "state": core.StateRunning,
	})

	// childLine waits for the frame that shows the child's row as it is now and
	// returns that row.
	childLine := func(why string, want func(stripped string) bool) string {
		t.Helper()
		for _, s := range sink.awaitTrail(t, func(segs []turnSeg) bool {
			for _, x := range toolSegs(segs, "GLOB") {
				if strings.Contains(x.text, "explore") && want(ansi.Strip(x.text)) {
					return true
				}
			}
			return false
		}, why) {
			if strings.Contains(s.text, "explore") {
				return s.text
			}
		}
		return ""
	}

	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "explore",
		Kind:    "tool",
		Payload: map[string]any{"tool": "glob", "state": core.StateRunning},
	})
	running := childLine("showed the child's running row", func(s string) bool {
		for _, f := range spinFrames {
			if strings.Contains(s, f) {
				return true
			}
		}
		return false
	})
	if n := strings.Count(ansi.Strip(running), "*"); n != 1 {
		t.Fatalf("the child's row carries %d marks, want 1: %q", n, running)
	}
	// Everything in front of the mark is the state glyph: the agent's own chip
	// ends before it, so the asterisk's position is read on the styled line.
	if mark := running[:strings.Index(running, "*")]; !strings.Contains(mark, "217;119;6") {
		t.Fatalf("a running row must wear the busy mark in front: %q", running)
	}

	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "explore",
		Kind:    "tool",
		Payload: map[string]any{"tool": "glob", "state": core.StateDone},
	})
	done := childLine("marked the child's call finished", func(s string) bool {
		return strings.Contains(s, "✓")
	})
	if n := strings.Count(ansi.Strip(done), "*"); n != 1 {
		t.Fatalf("a finished row carries %d marks, want 1: %q", n, done)
	}
	mark := done[:strings.Index(done, "*")]
	if !strings.Contains(ansi.Strip(mark), "✓") {
		t.Fatalf("the finished mark must sit in front of the name: %q", done)
	}
	if !strings.Contains(mark, addStyle.Render("✓")) {
		t.Fatalf("the ✓ must be drawn in the finished colour, not the chip's: %q", done)
	}
}

// Every child delta has to release the lock it took. The switch used to answer
// an uninteresting one with a `continue` that skipped the unlock, and from that
// point no child feed could reach the screen again — a delegation that had said
// one thing it did not display went silent for good.
func TestUninterestingChildDeltaKeepsTheFeedAlive(t *testing.T) {
	sink, act := liveFixture(t)
	act.Save(core.EvMessageUpdated, queuedSubagent(act.ID()))
	act.Emit(core.EvToolDelta, map[string]any{
		"sessionID": act.ID(), "messageID": "msg_live_1", "partID": "part_live_1",
		"tool": "subagent", "callID": "call_live_1", "state": core.StateRunning,
	})
	// A delta carrying nothing to show: no field, no text.
	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "plan",
		Kind:    "text",
		Payload: map[string]any{"field": "state", "delta": ""},
	})
	act.Emit(core.EvSubagentDelta, core.SubagentDelta{
		RootCallID: "call_live_1", SessionID: "ses_child_1", Agent: "plan",
		Kind:    "text",
		Payload: map[string]any{"field": "text", "delta": "后来的那一条"},
	})
	sink.awaitTrail(t, func(segs []turnSeg) bool {
		return len(toolSegs(segs, "后来的那一条")) > 0
	}, "show what the child said after it")
}
