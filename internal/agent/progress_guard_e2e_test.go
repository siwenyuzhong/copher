package agent_test

import (
	"strings"
	"testing"
)

// The weak-model failure this guard exists for is not a wrong answer: it is a
// turn that never executes anything and describes a plan instead of doing it.
// The checks are bounded — the plan gate fires at most once — so a strong
// model's long retrieval turn is untouched, and the whole guard is switched off
// by limits.progressGuard.

// A turn that only ever talks — no tool call of any kind — and answers with a
// long prose plan gets one correction: write the plan into the task list and do
// step one. The next reply stands as the answer instead of collecting a second
// nudge.
func TestProgressGuardAsksAProsePlanForAction(t *testing.T) {
	const prose = "我已经把这个仓库的结构看清楚了：入口在 cmd 下，核心逻辑在 internal 里，测试放在同目录。接下来我准备先确认构建脚本，再动手修改相关的两个文件，最后跑一遍测试验证改动，整个过程大概需要几分钟时间。"
	h, _ := scriptHarness(t,
		scriptTurn{text: prose},
		scriptTurn{text: "完成。"},
	)
	a, fail, notices := modelRun(t, h, "script/s1", "整理仓库")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	_, _, synthetic := answerText(a)
	if synthetic != 1 {
		t.Fatalf("synthetic corrections = %d, want exactly the plan nudge", synthetic)
	}
	joined := strings.Join(notices, " | ")
	if !strings.Contains(joined, "先列计划再执行") {
		t.Errorf("the plan gate never fired: %q", joined)
	}
}

// An ask-read-answer turn — the shape every question deserves — must pass
// untouched: reads are acting, and the prose after them is a conclusion drawn
// from evidence, not talk standing in for work.
func TestProgressGuardLetsAReadAnswerTurnStand(t *testing.T) {
	const answer = "这篇文章的核心是本体建模：把实体、关系与指标口径结构化后交给 Agent，配防幻觉机制与对抗复核，任务完成率从三成提到八成五，幻觉率降到不足一成，评测驱动本体持续优化。"
	h, _ := scriptHarness(t,
		scriptTurn{tool: "glob", args: `{"pattern":"*"}`},
		scriptTurn{tool: "glob", args: `{"pattern":"*"}`},
		scriptTurn{text: answer},
	)
	a, fail, notices := modelRun(t, h, "script/s1", "总结这篇文档")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	_, _, synthetic := answerText(a)
	if synthetic != 0 {
		t.Fatalf("synthetic corrections = %d, want none for a read-then-answer turn", synthetic)
	}
	if len(notices) != 0 {
		t.Fatalf("notices = %v, want none for a read-then-answer turn", notices)
	}
}

// A task list left half-open when the model stops is correctable: one check asks
// it to finish the steps or mark them skipped, and says so in the transcript.
func TestProgressGuardClosesAnOpenTaskList(t *testing.T) {
	h, _ := scriptHarness(t,
		scriptTurn{tool: "todo", args: `{"action":"create","subject":"step one"}`},
		scriptTurn{text: "我已经准备好了。"},
	)
	h.eng.SetTasks(h.st)
	a, fail, notices := modelRun(t, h, "script/s1", "做两件事")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	joined := strings.Join(notices, " | ")
	if !strings.Contains(joined, "任务清单还有未完成项") {
		t.Fatalf("the todo close-out never fired: %q", joined)
	}
	_, _, synthetic := answerText(a)
	if synthetic != 1 {
		t.Fatalf("synthetic corrections = %d, want exactly one close-out check", synthetic)
	}
}

// A mock interview: the assistant lays out steps as a task list and stops on a
// question for the person. The open list is expected mid-dialogue — no close-out
// nudge, and the question must stand as the turn's answer.
func TestProgressGuardLetsAnInterviewQuestionStand(t *testing.T) {
	h, _ := scriptHarness(t,
		scriptTurn{tool: "todo", args: `{"action":"create","subject":"第一题：TCP 三次握手"}`},
		scriptTurn{tool: "todo", args: `{"action":"create","subject":"第二题：TIME_WAIT"}`},
		scriptTurn{text: "第一题答得不错。接下来第二题：请解释 TIME_WAIT 状态的意义？"},
	)
	h.eng.SetTasks(h.st)
	a, fail, notices := modelRun(t, h, "script/s1", "模拟面试")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	text, _, synthetic := answerText(a)
	if synthetic != 0 {
		t.Fatalf("synthetic corrections = %d, want none while awaiting the user's answer", synthetic)
	}
	joined := strings.Join(notices, " | ")
	if strings.Contains(joined, "任务清单还有未完成项") {
		t.Fatalf("close-out nudged an interview waiting on the user: %q", joined)
	}
	if !strings.Contains(text, "TIME_WAIT") {
		t.Fatalf("the interview question was not the answer: %q", text)
	}
}

// Twelve steps that change nothing after the plan exists is a stuck turn, and
// the guard sends a focus nudge back to the goal instead of concluding the turn;
// the model still gets to answer.
func TestProgressGuardNudgesAStuckTurnWithoutConcluding(t *testing.T) {
	turns := []scriptTurn{{tool: "todo", args: `{"action":"create","subject":"scan"}`}}
	for i := 0; i < 12; i++ {
		turns = append(turns, scriptTurn{tool: "glob", args: `{"pattern":"*"}`})
	}
	turns = append(turns, scriptTurn{text: "扫描完毕，仓库里没有需要改动的地方。"})
	h, _ := scriptHarness(t, turns...)
	h.eng.SetTasks(h.st)
	h.cfg.Limits.MaxSteps = 40

	a, fail, notices := modelRun(t, h, "script/s1", "扫描仓库")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	joined := strings.Join(notices, " | ")
	if strings.Contains(joined, "已进入收尾") {
		t.Fatalf("the stuck turn was concluded instead of nudged: %q", joined)
	}
	if !strings.Contains(joined, "聚焦目标") {
		t.Fatalf("the focus nudge never fired: %q", joined)
	}
	text, _, _ := answerText(a)
	if !strings.Contains(text, "扫描完毕") {
		t.Fatalf("the turn did not get to answer: %q", text)
	}
}

// The switch is the point: a person whose long retrieval turn trips the guard once
// sets limits.progressGuard=false and gets none of it back.
func TestProgressGuardCanBeSwitchedOff(t *testing.T) {
	off := false
	h, _ := scriptHarness(t,
		scriptTurn{text: strings.Repeat("我先说明一下接下来的打算，然后再开始动手处理这些事情。", 4)},
		scriptTurn{text: "完成。"},
	)
	h.cfg.Limits.ProgressGuard = &off
	a, fail, notices := modelRun(t, h, "script/s1", "整理仓库")
	if fail != "" {
		t.Fatalf("the turn failed: %s", fail)
	}
	if _, _, synthetic := answerText(a); synthetic != 0 {
		t.Fatalf("synthetic corrections = %d, want none with the guard off", synthetic)
	}
	if len(notices) != 0 {
		t.Fatalf("notices = %v, want none with the guard off", notices)
	}
}
