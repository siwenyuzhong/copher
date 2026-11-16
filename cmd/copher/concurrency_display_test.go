package main

import (
	"strings"
	"testing"
	"time"

	"copher/internal/core"

	"github.com/charmbracelet/x/ansi"
)

// One phase word for the whole turn and one spinner for the whole row is what made
// a parallel batch look like a queue: three calls in flight read as "执行工具中"
// next to whichever seg happens to be last. The trail now gives every call its own
// line, spins only the ones the engine has taken up, and the heartbeat counts.

func TestQueuedToolLineWaitsInsteadOfWorking(t *testing.T) {
	queued := &core.ToolPart{Name: "shell", State: core.StateQueued, RawInput: `{"command":"go test"}`}
	line := ansi.Strip(toolLine(queued, spinFrames[0]))
	if !strings.Contains(line, "*") || !strings.Contains(line, "SHELL") {
		t.Fatalf("the queued row lost its tool: %q", line)
	}
	if !strings.Contains(line, "待执行") {
		t.Fatalf("a call that has not been handed the floor must say so: %q", line)
	}
	// The frame is the proof that work is happening to this call. Spending it on a
	// queue is the exact bug: the shell looked busy for as long as its wave-mates ran.
	if strings.ContainsAny(line, spinFramesAsString()) {
		t.Fatalf("the queued row is animating: %q", line)
	}

	running := &core.ToolPart{Name: "grep", State: core.StateRunning, RawInput: `{"pattern":"x"}`}
	if got := ansi.Strip(toolLine(running, spinFrames[0])); !strings.Contains(got, spinFrames[0]) {
		t.Fatalf("a running call must wear the current frame: %q", got)
	}
}

func spinFramesAsString() string { return strings.Join(spinFrames, "") }

// The duration a finished call reports is its own execution, and nothing else: a
// call that queued behind another has to be able to say "0.2s" rather than the
// forty seconds it spent waiting.
func TestQueuedTimeNeverReachesTheDuration(t *testing.T) {
	now := time.Now().UTC()
	shell := &core.ToolPart{
		Name:      "shell",
		State:     core.StateDone,
		RawInput:  `{"command":"ls"}`,
		StartedAt: now.Add(40 * time.Second),
		EndedAt:   now.Add(40*time.Second + 200*time.Millisecond),
	}
	line := ansi.Strip(toolLine(shell, ""))
	if !strings.Contains(line, "0.2s") {
		t.Fatalf("the row charges the shell its wait: %q", line)
	}
	if strings.Contains(line, "40.") {
		t.Fatalf("queue time leaked into the reported duration: %q", line)
	}
}

func TestHeartbeatCountsTheCallsInFlight(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.busy = true
	m.turnStart = time.Now().Add(-9 * time.Second)
	m.spinIdx = 0
	frame := spinFrames[0]
	one := &core.ToolPart{Name: "grep", State: core.StateRunning, RawInput: `{"pattern":"a"}`}
	two := &core.ToolPart{Name: "read", State: core.StateRunning, RawInput: `{"path":"b.go"}`}
	three := &core.ToolPart{Name: "shell", State: core.StateQueued, RawInput: `{"command":"go test"}`}
	m.liveTrail = []turnSeg{
		{kind: "tool", text: toolLine(one, frame), state: core.StateRunning},
		{kind: "tool", text: toolLine(two, frame), state: core.StateRunning},
		{kind: "tool", text: toolLine(three, frame), state: core.StateQueued},
	}
	m.render()

	// Every running row wears the frame at the same moment: one tick, three rows
	// moving. That is the whole claim the old single-row heartbeat could not make.
	lines := strings.Split(strings.Join(m.viewport.lines, "\n"), "\n")
	spinning := 0
	for _, l := range lines {
		s := ansi.Strip(l)
		if strings.Contains(s, "*") && strings.Contains(s, frame) {
			spinning++
		}
		if strings.Contains(s, "SHELL") && strings.Contains(s, frame) {
			t.Fatalf("the queued call is spinning beside the running ones: %q", s)
		}
	}
	if spinning != 2 {
		t.Fatalf("%d tool rows animate, want the two the engine took up: %q", spinning, ansi.Strip(strings.Join(m.viewport.lines, "\n")))
	}

	tail := strings.TrimRight(stripANSI(m.liveRow()), " ")
	for _, want := range []string{"并行 3 · 2 执行中 · 1 待执行", "Copher Working"} {
		if !strings.Contains(tail, want) {
			t.Fatalf("the heartbeat is missing %q: %q", want, tail)
		}
	}
}

// A turn with one call in flight must read exactly as it did before: the counting
// row exists to say "several at once", and on a single call that phrase is noise.
func TestSingleCallHeartbeatKeepsItsOwnWords(t *testing.T) {
	forceColor(t)
	m := overlayModel(t)
	m.busy = true
	m.turnStart = time.Now().Add(-3 * time.Second)
	m.spinIdx = 0
	one := &core.ToolPart{Name: "grep", State: core.StateRunning, RawInput: `{"pattern":"a"}`}
	m.liveTrail = []turnSeg{{kind: "tool", text: toolLine(one, spinFrames[0]), state: core.StateRunning}}
	m.render()
	tail := strings.TrimRight(stripANSI(m.liveRow()), " ")
	if !strings.Contains(tail, "执行工具中") {
		t.Fatalf("a lone call stopped naming its phase: %q", tail)
	}
	if strings.Contains(tail, "并行") {
		t.Fatalf("one call is not a parallel batch: %q", tail)
	}
}

// A call whose arguments are still streaming has not been dispatched, so it counts
// as waiting: the row must not claim it is executing.
func TestStreamingArgsCountsAsWaiting(t *testing.T) {
	m := overlayModel(t)
	m.liveTrail = []turnSeg{
		{kind: "tool", text: "a", state: core.StateStreaming},
		{kind: "tool", text: "b", state: core.StateRunning},
		{kind: "tool", text: "c", state: core.StateDone},
		{kind: "tool", text: "d", state: core.StateError},
		{kind: "reason", text: "e", state: core.StateRunning},
		{kind: "tool", text: "f"},
	}
	run, wait := m.liveToolCounts()
	if run != 1 || wait != 1 {
		t.Fatalf("liveToolCounts = (%d, %d), want (1, 1): a finished call and a thought must not count", run, wait)
	}
}
