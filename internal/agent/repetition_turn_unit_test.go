package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"copher/internal/core"
	"copher/internal/provider"
)

// roundTripEvents mimics SQLite's AppendEvent -> Events: saved event payloads
// come back from JSON with numbers decoded as float64, not int.
func roundTripEvents(t *testing.T, evs []core.Event) []core.Event {
	t.Helper()
	raw, err := json.Marshal(evs)
	if err != nil {
		t.Fatal(err)
	}
	var out []core.Event
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type replayHost struct {
	fakeHost
	evs []core.Event
}

func (h *replayHost) Events() []core.Event { return h.evs }

func TestRepetitionTurnStateSurvivesJSONRoundTrip(t *testing.T) {
	evs := roundTripEvents(t, []core.Event{
		{Type: core.EvTurnStarted, Data: map[string]any{"promptID": "p1"}},
		{Type: evLoopBreak, Data: map[string]any{"promptID": "p1", "breaks": 1, "cuts": 1}},
		{Type: evLoopBreak, Data: map[string]any{"promptID": "p1", "breaks": 2, "cuts": 2}},
		{Type: evLoopExhausted, Data: map[string]any{"promptID": "p1", "cuts": 3, "exhausted": true}},
		{Type: core.EvTurnStarted, Data: map[string]any{"promptID": "p1", "loopBreaks": 2, "loopCuts": 3, "loopExhausted": true}},
	})
	h := &replayHost{evs: evs}
	breaks, cuts, exhausted := repetitionTurnState(h, "p1")
	if breaks != 2 || cuts != 3 || !exhausted {
		t.Fatalf("replayed state = (%d, %d, %v), want (2, 3, true)", breaks, cuts, exhausted)
	}
	if got := lastTurnPromptID(h); got != "p1" {
		t.Fatalf("lastTurnPromptID = %q, want p1", got)
	}
	// A new task prompt starts with a clean budget.
	if b, c, ex := repetitionTurnState(h, "p2"); b != 0 || c != 0 || ex {
		t.Fatalf("new prompt state = (%d, %d, %v), want clean", b, c, ex)
	}
}

func TestRepetitionTurnStateRecognizesPreMarkerSessions(t *testing.T) {
	// Sessions created before loop.break/loop.exhausted only have turn.finished
	// with a "concluded: 输出反复陷入重复循环。" reason. Their continuation must
	// still inherit the exhausted budget instead of getting a fresh one.
	evs := roundTripEvents(t, []core.Event{
		{Type: core.EvTurnStarted, Data: map[string]any{"promptID": "p1"}},
		{Type: core.EvTurnFinished, Data: map[string]any{"reason": "concluded: 输出反复陷入重复循环。"}},
		{Type: core.EvTurnStarted, Data: map[string]any{"promptID": "p2"}},
	})
	h := &replayHost{evs: evs}
	breaks, cuts, exhausted := repetitionTurnState(h, "p2")
	if breaks != 0 || cuts != 0 || !exhausted {
		t.Fatalf("legacy exhausted state = (%d, %d, %v), want exhausted", breaks, cuts, exhausted)
	}
	if !promptIsContinuation("继续") || promptIsContinuation("解释一下同步逻辑") {
		t.Fatal("promptIsContinuation misclassified a prompt")
	}
}

func TestFoldLoopCutsCompressesConsecutiveCutsAndNotices(t *testing.T) {
	in := []provider.Message{
		{Role: "user", Text: "任务"},
		{Role: "assistant", Text: "（" + loopCutMarker + "，已中断，省略约 100 字的复读。）"},
		{Role: "user", Text: "[系统] " + loopCorrectionMarker + "（同一句话被反复输出），已中断生成。"},
		{Role: "assistant", Text: "（" + loopCutMarker + "，已中断，省略约 200 字的复读。）"},
		{Role: "user", Text: "[系统] " + loopCorrectionMarker + "（同一句话被反复输出），已中断生成。"},
		{Role: "assistant", Text: "（" + loopCutMarker + "，已中断，省略约 300 字的复读。）"},
		{Role: "user", Text: "继续"},
		{Role: "assistant", Text: "任务已完成。"},
	}
	out := foldLoopCuts(in)
	joined := ""
	for _, m := range out {
		joined += m.Role + ":" + m.Text + "\n"
	}
	if strings.Contains(joined, loopCutMarker) || strings.Contains(joined, loopCorrectionMarker) {
		t.Fatalf("folded messages still carry raw cut markers: %q", joined)
	}
	if !strings.Contains(joined, "此前有 3 条输出因陷入重复循环被中断并省略") {
		t.Fatalf("folded messages lost the count summary: %q", joined)
	}
	if len(out) != 3 || !strings.HasPrefix(out[0].Text, "任务") || out[1].Text != "继续" || out[2].Text != "任务已完成。" {
		t.Fatalf("folded messages = %+v", out)
	}
}
