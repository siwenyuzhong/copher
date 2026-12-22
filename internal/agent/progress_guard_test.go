package agent

import (
	"strings"
	"testing"

	"copher/internal/core"
)

func proseMessage(text string) *core.Message {
	return &core.Message{Parts: []*core.Part{{Type: core.PartText, Text: text}}}
}

const guardProse = "这是一段足够长的说明文字，用来表达已经做完的事情并给出结论，超过计划闸所需的四十个字门槛，不应该再被要求立即行动。"

// A task list whose steps are all done/skipped is finished work. Even when the
// prose is long enough for the plan gate, the reply must stand as the
// conclusion — no "write a plan" demand.
func TestNudgeStandsDownWhenTaskListIsClosed(t *testing.T) {
	pg := &progressGuard{noProgress: 3}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, true, true /* hasTaskList */, false /* todoOpen */)
	if nudge != "" || notice != "" {
		t.Fatalf("closed task list still nudged: nudge=%q notice=%q", nudge, notice)
	}
}

// A turn that executed tools — a read-only retrieval counts — has acted. Its
// prose reply is a conclusion drawn from evidence: the ask-read-answer shape a
// question deserves must never be sent back to "write a plan and act".
func TestNudgeStandsDownAfterExecutingTools(t *testing.T) {
	pg := &progressGuard{executed: true, noProgress: 3}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, false, false /* hasTaskList */, false)
	if nudge != "" || notice != "" {
		t.Fatalf("executed turn still nudged: nudge=%q notice=%q", nudge, notice)
	}
	if pg.planNudged {
		t.Fatal("executed turn should not consume the plan nudge")
	}
}

// With no tool call of any kind in the whole turn and no task list, the plan
// gate fires once on a long prose reply — the weak-model case the guard exists
// for is unchanged. A second prose reply stands instead of collecting a second
// correction.
func TestNudgeStillGatesUnplannedProse(t *testing.T) {
	pg := &progressGuard{noProgress: 3}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, false, false /* hasTaskList */, false)
	if nudge == "" || !strings.Contains(notice, "先列计划再执行") {
		t.Fatalf("plan gate did not fire: nudge=%q notice=%q", nudge, notice)
	}
	nudge, notice = pg.nudge(proseMessage(guardProse), false, false, false, false)
	if nudge != "" || notice != "" {
		t.Fatalf("second prose reply was nudged again: nudge=%q notice=%q", nudge, notice)
	}
}

// A short acknowledgement is not a plan the person is waiting on; the gate
// stays silent and its single shot is not spent on it.
func TestNudgeIgnoresShortProse(t *testing.T) {
	pg := &progressGuard{}
	nudge, _ := pg.nudge(proseMessage("已经说明完毕。"), false, false, false, false)
	if nudge != "" {
		t.Fatalf("short prose was nudged: %q", nudge)
	}
	if pg.planNudged {
		t.Fatal("short prose should not consume the plan nudge")
	}
}

// A turn that ends by asking the person something is waiting on them, not
// abandoning the list. No close-out, no plan gate: the question must stand.
func TestNudgeStandsDownWhenAwaitingUserReply(t *testing.T) {
	pg := &progressGuard{}
	ask := proseMessage("第一题：请解释 TCP 三次握手的过程？")
	if nudge, notice := pg.nudge(ask, false, true, true, true); nudge != "" || notice != "" {
		t.Fatalf("a question-ended turn with an open list was nudged: nudge=%q notice=%q", nudge, notice)
	}
	if pg.todoNudged || pg.planNudged {
		t.Fatal("a question-ended turn must not spend either guard's shot")
	}
}

// An open task list still gets the close-out check — and it wins over the plan
// gate, which keeps its shot for a later reply without a list to close.
func TestNudgeStillClosesOpenTaskList(t *testing.T) {
	pg := &progressGuard{}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, true, true /* hasTaskList */, true /* todoOpen */)
	if nudge == "" || !strings.Contains(notice, "任务清单还有未完成项") {
		t.Fatalf("close-out check did not fire: nudge=%q notice=%q", nudge, notice)
	}
	if pg.planNudged {
		t.Fatal("close-out check should not consume the plan nudge")
	}
}
