package agent

import (
	"strings"
	"testing"

	"copher/internal/core"
)

func proseMessage(text string) *core.Message {
	return &core.Message{Parts: []*core.Part{{Type: core.PartText, Text: text}}}
}

// guardProse 是一段真正“论文级”的散文：计划门针对的是这种用长篇解释替代干活
// 的回合，而不是每个没有清单的文字回答——后者是正常问答，不该被催。
const guardProse = "这是一段足够长的说明文字，用来表达已经做完的事情并给出最终结论：仓库的整体结构已经梳理清楚，入口在命令目录下，核心逻辑集中在内部包里，测试与源码同目录放置，构建脚本和依赖版本也都检查过了，没有发现阻碍工作的问题，接下来我准备先修改其中两个相关文件的实现细节，再补上对应的单元测试用例，然后完整跑一遍测试套件验证所有改动没有引入新的回归，整个流程预计需要几分钟时间，期间不需要任何人工介入，结果马上就能汇报出来。如果中途遇到无法绕开的阻塞，我会第一时间说明阻塞点在哪里、需要什么决策，而不是停在原地空转。"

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
