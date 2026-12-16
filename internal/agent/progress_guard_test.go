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
// prose is long enough for the plan gate and the plan nudge already fired, the
// reply must stand as the conclusion — no "act immediately" demand.
func TestNudgeStandsDownWhenTaskListIsClosed(t *testing.T) {
	pg := &progressGuard{noProgress: 3, planNudged: true}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, true, true /* hasTaskList */, false /* todoOpen */)
	if nudge != "" || notice != "" {
		t.Fatalf("closed task list still nudged: nudge=%q notice=%q", nudge, notice)
	}
	if pg.planBounced {
		t.Fatal("closed task list should not set the action bounce")
	}
}

// After acting, a prose reply is a conclusion, not a model dodging work. The
// plan nudge may have fired earlier, but the bounce must stand down.
func TestNudgeStandsDownAfterVisibleProgress(t *testing.T) {
	pg := &progressGuard{planNudged: true, sawProgress: true}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, true, false /* hasTaskList */, false)
	if nudge != "" || notice != "" {
		t.Fatalf("progressed turn still nudged: nudge=%q notice=%q", nudge, notice)
	}
}

// With no task list and no visible progress, the plan gate still fires once on a
// long prose reply — the weak-model case the guard exists for is unchanged.
func TestNudgeStillGatesUnplannedProse(t *testing.T) {
	pg := &progressGuard{noProgress: 3}
	nudge, notice := pg.nudge(proseMessage(guardProse), false, false, false /* hasTaskList */, false)
	if nudge == "" || !strings.Contains(notice, "先列计划再执行") {
		t.Fatalf("plan gate did not fire: nudge=%q notice=%q", nudge, notice)
	}
	// A second prose reply is the action bounce, still expected when nothing was done.
	nudge, notice = pg.nudge(proseMessage(guardProse), false, false, false, false)
	if nudge == "" || !strings.Contains(notice, "要求立即行动") {
		t.Fatalf("action bounce did not fire: nudge=%q notice=%q", nudge, notice)
	}
}

// An open task list still gets the close-out check, and an unfinished list does
// not suppress the plan gate's demands when the model only talks.
func TestNudgeStillClosesOpenTaskList(t *testing.T) {
	pg := &progressGuard{planNudged: true, planBounced: true}
	nudge, notice := pg.nudge(proseMessage("已经说明完毕。"), false, true, true /* hasTaskList */, true /* todoOpen */)
	if nudge == "" || !strings.Contains(notice, "任务清单还有未完成项") {
		t.Fatalf("close-out check did not fire: nudge=%q notice=%q", nudge, notice)
	}
}
