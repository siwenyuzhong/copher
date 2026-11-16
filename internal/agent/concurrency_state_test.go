package agent

import (
	"context"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/tool"
)

// The scheduler was already parallel. What the interface showed was one tool at a
// time, because the runtime stamped `running` and started the clock at dispatch:
// a shell waiting forty seconds behind an edit looked busy for those forty seconds
// and then reported them as work. These tests pin the other half — the state that
// says "allowed, not yet started" — to the moment its wave actually takes it up.

// queuedCall is a call as the stream leaves it: arguments complete, nothing run.
// runTools is entered with this state in production (stream.go sets it when the
// arguments finish); a test that started from `running` would be asserting the bug.
func queuedCall(id, name, path string) *core.Part {
	return &core.Part{
		ID:   id,
		Type: core.PartTool,
		Tool: &core.ToolPart{
			CallID:   "call_" + id,
			Name:     name,
			RawInput: `{"path":` + jsonEncode(path) + `}`,
			State:    core.StateQueued,
		},
	}
}

// statesOf reads the tool states out of one published snapshot, keyed by call.
func statesOf(m *core.Message) map[string]string {
	out := map[string]string{}
	for _, p := range m.Parts {
		if p != nil && p.Tool != nil {
			out[p.Tool.CallID] = p.Tool.State
		}
	}
	return out
}

// counting the deltas per call is how "exactly once" gets checked: a begin() that
// fired twice would double-report a start, and one that never fired would leave a
// call that only ever appears finished.
func deltaCounts(deltas []toolDelta) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, d := range deltas {
		if out[d.callID] == nil {
			out[d.callID] = map[string]int{}
		}
		out[d.callID][d.state]++
	}
	return out
}

// waitFor answers whether the engine ever published a copy with exactly these calls
// in these states. It searches the snapshots already taken (never the live parts),
// which is what keeps -race out of the assertion: a state that was real for one
// publish is still proof the interface could have shown it.
func waitFor(h *fakeHost, want map[string]string, deadline time.Duration) *core.Message {
	stop := time.Now().Add(deadline)
	for {
		h.mu.Lock()
		for _, s := range h.snaps {
			got := statesOf(s)
			ok := true
			for callID, state := range want {
				if got[callID] != state {
					ok = false
					break
				}
			}
			if ok {
				h.mu.Unlock()
				return s
			}
		}
		h.mu.Unlock()
		if time.Now().After(stop) {
			return nil
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A call that has not been handed the floor says so, and is not charged for the
// time it spent waiting.
func TestQueuedIsVisibleAndNotChargedForItsWait(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	dir := t.TempDir()
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_queued", workdir: dir}

	// The read holds the floor for a quarter second; the shell is exclusive, so it
	// waits for the whole read-only phase. That wait is the thing under test.
	read := &editTool{name: "read", action: "read", mutates: false, tr: tr, delay: 250 * time.Millisecond}
	shell := &editTool{name: "shell", action: "shell", mutates: true, tr: tr}
	registry := map[string]tool.Tool{"read": read, "shell": shell}

	calls := []*core.Part{queuedCall("p1", "read", "a.txt"), queuedCall("p2", "shell", "")}
	asst := &core.Message{ID: "msg_q", Role: core.RoleAssistant, Parts: calls}
	if _, err := e.runTools(context.Background(), h, asst, calls, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}

	h.mu.Lock()
	snaps := append([]*core.Message(nil), h.snaps...)
	deltas := append([]toolDelta(nil), h.deltas...)
	h.mu.Unlock()
	if len(snaps) == 0 {
		t.Fatal("the engine published nothing")
	}

	// Dispatch leaves both calls waiting: allowed, arguments complete, and no start
	// clock. This is the snapshot the interface renders, which is the whole claim.
	first := statesOf(snaps[0])
	if first["call_p1"] != core.StateQueued || first["call_p2"] != core.StateQueued {
		t.Fatalf("the dispatch snapshot reported %v; both calls had run nothing yet", first)
	}
	for _, p := range snaps[0].Parts {
		if !p.Tool.StartedAt.IsZero() {
			t.Fatalf("%s had a start time (%v) while it was still queued", p.Tool.Name, p.Tool.StartedAt)
		}
	}

	// The wait is observable, not merely inferable from the clock: there is a
	// published copy in which the read has finished and the shell is still queued.
	// The step to running deliberately arrives on the delta stream instead of as a
	// snapshot (begin publishes no copy — see tools.go), so what a client holds
	// mid-step is "one started, its mate waiting", which is the queue.
	mid := waitFor(h, map[string]string{"call_p1": core.StateDone, "call_p2": core.StateQueued}, 50*time.Millisecond)
	if mid == nil {
		t.Fatalf("no snapshot ever showed the shell still waiting after the read finished: %v", statesOf(snaps[len(snaps)-1]))
	}

	for _, p := range calls {
		if p.Tool.State != core.StateDone {
			t.Fatalf("%s ended in %q (%q)", p.Tool.Name, p.Tool.State, p.Tool.Error)
		}
	}
	var readPart, shellPart *core.ToolPart
	for _, p := range calls {
		if p.Tool.Name == "read" {
			readPart = p.Tool
		} else {
			shellPart = p.Tool
		}
	}
	// The wait belongs to the queue, not to the call: the shell's own clock starts
	// when the read is over, and spans none of the time it spent behind it.
	if shellPart.StartedAt.Before(readPart.EndedAt) {
		t.Fatalf("the shell started at %v, before the read finished at %v", shellPart.StartedAt, readPart.EndedAt)
	}
	if spent := shellPart.EndedAt.Sub(shellPart.StartedAt); spent > 200*time.Millisecond {
		t.Fatalf("the shell's duration was %v, which includes its wait — the read alone held for 250ms", spent)
	}
	if waited := shellPart.StartedAt.Sub(readPart.StartedAt); waited < 200*time.Millisecond {
		t.Fatalf("the shell started only %v after the read: it was never queued behind it", waited)
	}

	counts := deltaCounts(deltas)
	for _, id := range []string{"call_p1", "call_p2"} {
		if counts[id][core.StateRunning] != 1 {
			t.Fatalf("%s reported %d start deltas, want exactly one: %v", id, counts[id][core.StateRunning], counts[id])
		}
		if counts[id][core.StateDone] != 1 {
			t.Fatalf("%s reported %d finish deltas: %v", id, counts[id][core.StateDone], counts[id])
		}
	}
	// The queued state travels with the published message, not as its own delta: a
	// client reading the stream still sees it, and the step does not pay N events
	// for a state that changes nothing about what is happening.
	for _, d := range deltas {
		if d.state == core.StateQueued {
			t.Fatalf("a queued delta was emitted for %s; the snapshot carries that state", d.callID)
		}
	}
	// And the start delta is ordered against the work: the shell is reported running
	// only after the read has been reported finished.
	var shellStart, readEnd time.Time
	for _, d := range deltas {
		switch {
		case d.callID == "call_p2" && d.state == core.StateRunning:
			shellStart = d.at
		case d.callID == "call_p1" && d.state == core.StateDone:
			readEnd = d.at
		}
	}
	if shellStart.Before(readEnd) {
		t.Fatalf("the shell was announced running at %v, before the read finished at %v", shellStart, readEnd)
	}
}

// Two exclusive calls in one batch: the second waits for the first, and both are
// visible as waiting rather than as working.
func TestExclusiveWavesQueueBehindEachOther(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	dir := t.TempDir()
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_excl", workdir: dir}

	first := &editTool{name: "shell_a", action: "shell", mutates: true, tr: tr, delay: 200 * time.Millisecond}
	second := &editTool{name: "shell_b", action: "shell", mutates: true, tr: tr}
	registry := map[string]tool.Tool{"shell_a": first, "shell_b": second}
	calls := []*core.Part{queuedCall("p1", "shell_a", ""), queuedCall("p2", "shell_b", "")}
	asst := &core.Message{ID: "msg_e", Role: core.RoleAssistant, Parts: calls}
	if _, err := e.runTools(context.Background(), h, asst, calls, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	if peak := tr.peak(); peak != 1 {
		t.Fatalf("peak concurrency = %d, want 1: exclusive waves must not overlap", peak)
	}
	a, b := calls[0].Tool, calls[1].Tool
	if b.StartedAt.Before(a.EndedAt) {
		t.Fatalf("shell_b started at %v while shell_a ran until %v", b.StartedAt, a.EndedAt)
	}
	if spent := b.EndedAt.Sub(b.StartedAt); spent > 150*time.Millisecond {
		t.Fatalf("shell_b's duration %v includes the wait behind shell_a", spent)
	}
	h.mu.Lock()
	snaps := append([]*core.Message(nil), h.snaps...)
	h.mu.Unlock()
	if s := statesOf(snaps[0]); s["call_p1"] != core.StateQueued || s["call_p2"] != core.StateQueued {
		t.Fatalf("the dispatch snapshot reported %v", s)
	}
	if waitFor(h, map[string]string{"call_p1": core.StateDone, "call_p2": core.StateQueued}, 50*time.Millisecond) == nil {
		t.Fatal("shell_b was never observable as waiting after shell_a finished")
	}
}

// A genuinely concurrent wave has to report N starts: the old single stamp-once
// behaviour was invisible here because every call shared the dispatch moment.
func TestConcurrentWaveStartsAreReportedPerCall(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	rv := newRendezvous(3)
	dir := t.TempDir()
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_par", workdir: dir}

	mk := func(name string) *editTool {
		return &editTool{name: name, action: name, mutates: false, rv: rv, tr: tr}
	}
	a, b, c := mk("grep"), mk("glob"), mk("read")
	registry := map[string]tool.Tool{"grep": a, "glob": b, "read": c}
	calls := []*core.Part{
		queuedCall("p1", "grep", "x"), queuedCall("p2", "glob", "y"), queuedCall("p3", "read", "z"),
	}
	asst := &core.Message{ID: "msg_p", Role: core.RoleAssistant, Parts: calls}
	if _, err := e.runTools(context.Background(), h, asst, calls, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	if peak := tr.peak(); peak != 3 {
		t.Fatalf("peak concurrency = %d, want 3", peak)
	}
	h.mu.Lock()
	deltas := append([]toolDelta(nil), h.deltas...)
	h.mu.Unlock()
	counts := deltaCounts(deltas)
	for _, id := range []string{"call_p1", "call_p2", "call_p3"} {
		if counts[id][core.StateRunning] != 1 || counts[id][core.StateDone] != 1 {
			t.Fatalf("%s: want one start and one finish, got %v", id, counts[id])
		}
	}
	// Every start is its own moment: three calls that rendezvous at the same time
	// still each get a delta, so the interface can spin three rows at once.
	var starts []time.Time
	for _, d := range deltas {
		if d.state == core.StateRunning {
			starts = append(starts, d.at)
		}
	}
	if len(starts) != 3 {
		t.Fatalf("got %d running deltas for a three-call wave", len(starts))
	}
}

// A permission refusal must leave the call ended, not stranded in the queue: the
// gate runs before the wave, so the queued state never gets a start it can outlive.
func TestRefusedCallNeverClaimsToRun(t *testing.T) {
	tr := &tracker{overlapped: map[string]bool{}}
	dir := t.TempDir()
	e, _ := waveEngine(t, 8, nil)
	h := &fakeHost{id: "ses_deny", workdir: dir, denyActions: map[string]bool{"shell": true}}

	shell := &editTool{name: "shell", action: "shell", mutates: true, tr: tr}
	read := &editTool{name: "read", action: "read", mutates: false, tr: tr}
	registry := map[string]tool.Tool{"shell": shell, "read": read}
	calls := []*core.Part{queuedCall("p1", "read", "a.txt"), queuedCall("p2", "shell", "")}
	asst := &core.Message{ID: "msg_d", Role: core.RoleAssistant, Parts: calls}
	if _, err := e.runTools(context.Background(), h, asst, calls, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	for _, p := range calls {
		if p.Tool.State == core.StateQueued || p.Tool.State == core.StateRunning {
			t.Fatalf("%s was left in %q — a call nobody will start must not look live", p.Tool.Name, p.Tool.State)
		}
	}
	// The gate refuses before the wave, so this call never got a start to outlive:
	// an error with no clock is exactly what a client needs to render "denied"
	// rather than "it worked, briefly".
	refused := calls[1].Tool
	if refused.State != core.StateError {
		t.Fatalf("the refused call ended in %q, want %q (%q)", refused.State, core.StateError, refused.Error)
	}
	if !refused.StartedAt.IsZero() {
		t.Fatalf("the refused call reports a start time %v — it never ran", refused.StartedAt)
	}
	h.mu.Lock()
	deltas := append([]toolDelta(nil), h.deltas...)
	h.mu.Unlock()
	for _, d := range deltas {
		if d.callID == "call_p2" && d.state == core.StateRunning {
			t.Fatal("a call refused by the permission layer was announced as running")
		}
	}
}
