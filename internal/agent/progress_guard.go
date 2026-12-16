package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/tool"
)

// Progress guard: the harness keeps a turn moving toward its task instead of
// reasoning or searching in a loop. Four bounded checks, each injected a small
// bounded number of times as a RoleSynthetic correction, so a weak model is
// pushed back to work and a strong model is never delayed:
//
//  1. plan gate    — a substantive prose reply that executed nothing and has no
//     task list gets a "write a 2–5 step plan and do step one" nudge (prose plan
//     when the todo tool is unavailable). A task list whose steps are all done or
//     skipped is a finished turn, not a missing plan: the reply stands.
//  2. action gate  — once a plan was demanded and ignored, and the turn still has
//     no visible progress and unfinished work, the model is bounced back to action;
//     once it has acted, or its task list is fully closed, the reply is accepted as
//     the final answer instead of being asked to "act immediately" again.
//  3. no-progress  — consecutive steps that changed nothing (no write-class call,
//     no todo state change) earn a nudge; once the streak reaches the longer
//     threshold the correction turns into a focus nudge that sends the model back
//     to its goal. The guard never concludes the turn on its own — the step,
//     call, time and repeated-failure ceilings are what bound a stuck turn.
//  4. todo close-out — a task list left with pending/in_progress items is checked
//     once: finish them or mark them skipped with a reason.
//
// The whole guard is gated by limits.progressGuard, and none of it runs once
// conclude() has begun (wrap != 0): a turn being wrapped up has had its search
// tools taken away and cannot satisfy another demand.

const (
	// emptyNudgeAt is where the correction goes in (a pure read/think streak);
	// noProgressFocusAt is where the correction becomes a focus nudge that sends
	// the model back to its goal instead of concluding the turn.
	emptyNudgeAt, noProgressFocusAt = 6, 12
	maxNoProgressNudges             = 2
	planGateMinRunes                = 40
	planGateAt                      = 2
)

const noProgressNudge = "[系统] 最近连续几步只有检索/读取，没有任何写入或任务清单变化，任务没有向前推进。不要再重复同样的搜索或反复思考：按已经得到的信息，下一步就直接调用能改变状态的工具（写文件、改文件、跑命令，或用 todo 记录进度）；先产出可见的进展，再补细节。确实只需读取就能回答时，立刻给出结论并结束。"

const noProgressFocusNudge = "[系统] 已经连续多步只有检索/读取，没有任何写入或任务清单变化，任务没有向前推进。不要再重复搜索或反复思考：回到用户当前的目标，先确认还差什么、下一步哪一次工具调用能真正推进任务，然后立刻执行它（写文件、改文件、跑命令，或用 todo 更新进度）。已经足够回答时就基于现有信息给出结论并交付。不要只把计划再说一遍。"

const unfinishedTodoNudge = "[系统] 任务清单里还有未完成（pending/in_progress）的步骤，但本回合已经准备结束了。请核对清单：还没做的步骤现在做完；确实无法完成或不该做的步骤，用 todo update 显式标成 skipped 并在回答里说明原因。不要把没做的事标成 done。"

const planGateNudgeTodo = "[系统] 上一条回复只给了文字说明，没有任何工具调用，也没有建立任务清单。请先把工作拆成 2–5 步写进 todo（todo create），然后把第一步立刻做掉：该调用的工具马上调用，该写的文件马上写；把计划说出来不等于完成任务。"

const planGateNudgeProse = "[系统] 上一条回复只给了文字说明，没有任何工具调用。请先用 2–5 步说清接下来的计划，然后立刻调用完成第一步所需的工具；把计划说出来不等于完成任务。"

const actionNudgeTodo = "[系统] 上一条回复只有说明、没有调用任何工具，任务还没有任何实际进展。请立即调用能推进任务的工具（写文件、改文件、跑命令，或用 todo 记录步骤），不要再只输出文字。"

const actionNudgeWork = "[系统] 上一条回复没有调用任何工具。如果任务还没完成，下一步就调用工具继续推进；如果已经完成，就直接给出最终结论并结束。"

// progressGuard is the per-turn guard state.
type progressGuard struct {
	noProgress  int  // consecutive steps with no actual progress
	emptyStreak int  // consecutive steps with no actual progress and no errors either
	nudges      int  // no-progress nudges injected
	looked      bool // the turn ran a read/search call (not just talked)
	planNudged  bool // the plan gate nudge was injected
	planBounced bool // the model ignored the plan nudge and was bounced once
	todoNudged  bool // the todo close-out check was injected
	sawProgress bool // the turn executed a state-changing call at all
	todoSeen    bool // the turn created/updated the task list
	todoState   string
}

// stepMadeProgress reports whether the tool calls this step executed changed
// something: a successful write-class call, or a todo call that mutated the task
// list (create/update/delete). Reads and searches are deliberately not progress.
func stepMadeProgress(ran []*core.Part, tools map[string]tool.Tool) bool {
	for _, p := range ran {
		if p == nil || p.Tool == nil || p.Tool.State == core.StateError {
			continue
		}
		name := p.Tool.Name
		if name == "todo" {
			if a, _ := callArgs(p)["action"].(string); a != "" && a != "list" {
				return true
			}
			continue
		}
		t, ok := tools[name]
		if !ok {
			continue
		}
		if t.Mutating() && callMutated(name, callArgs(p)) {
			return true
		}
	}
	return false
}

// textOnly reports a reply that is prose with no tool call — the shape the plan
// and action gates look at.
func textOnly(m *core.Message) bool {
	if m == nil || hasToolParts(m) || strings.TrimSpace(m.Text()) == "" {
		return false
	}
	return true
}

func hasToolParts(m *core.Message) bool {
	for _, p := range m.Parts {
		if p != nil && p.Type == core.PartTool {
			return true
		}
	}
	return false
}

// openTasks reports how many steps are still pending or in progress.
func openTasks(tasks []core.Task) int {
	n := 0
	for _, t := range tasks {
		if t.Status != core.TaskDone && t.Status != core.TaskSkipped {
			n++
		}
	}
	return n
}

// taskListStatus reports whether the session has a task list at all and whether
// any of its steps are still pending/in_progress. A nil task store or a read error
// means there is no list to reason about. "Fully closed" (exists but not open) is
// distinct from "no list": the former is finished work, the latter is unplanned.
func taskListStatus(ctx context.Context, tasks tool.TaskStore, h core.Host) (exists, open bool) {
	if tasks == nil {
		return false, false
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	list, err := tasks.ListTasks(c, h.ID())
	if err != nil {
		return false, false
	}
	return len(list) > 0, openTasks(list) > 0
}

// todoSnapshot renders the task list into something comparable, so a step that
// only reads the list back is not mistaken for a change.
func todoSnapshot(ctx context.Context, tasks tool.TaskStore, h core.Host) string {
	if tasks == nil {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	list, err := tasks.ListTasks(c, h.ID())
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, t := range list {
		b.WriteString(t.ID)
		b.WriteByte(':')
		b.WriteString(t.Status)
		b.WriteByte(';')
	}
	return b.String()
}

// nudge is the post-answer check, run when the model ended a reply in prose with
// nothing executed ahead of it. It returns the text to inject and its notice;
// empty means the reply stands as the answer.
//
// The plan gate needs a basis: the turn must have spent at least planGateAt steps
// without producing anything, and still have no task list to show for them. A
// first-step answer, or a read that was itself the answer, is not a model that
// needs a plan — it is a turn that is done, and the reply stands. The plan-gate
// bounce fires once when the model ignored that nudge and talked again, and the
// todo close-out fires once when a task list is left open.
//
// Both action gates depend on the state of the work, not just on the shape of the
// reply: a task list whose steps are all done/skipped means the work is finished,
// so a prose reply is its conclusion and no plan or immediate-action demand is
// injected. The bounce also stands down once the turn has shown real progress —
// an answer after acting is a conclusion, not a model dodging its task.
func (pg *progressGuard) nudge(asst *core.Message, inPlan, hasTodo, hasTaskList, todoOpen bool) (nudge, notice string) {
	if inPlan || !textOnly(asst) {
		// Plan mode's prose is a proposal the person is being asked to approve;
		// pushing the model back to work there would pre-empt that decision.
		return "", ""
	}
	if hasTaskList && !todoOpen {
		// A finished task list is a finished turn; the prose is its conclusion.
		// Do not ask for a plan or for immediate action that is no longer due.
		return "", ""
	}
	if !pg.planNudged && !pg.sawProgress && !pg.todoSeen && pg.noProgress >= planGateAt {
		pg.planNudged = true
		if len([]rune(strings.TrimSpace(asst.Text()))) < planGateMinRunes {
			// A one-line acknowledgement is not a plan the person is waiting on.
			return "", ""
		}
		if hasTodo {
			return planGateNudgeTodo, "只回复了文字没有行动，已提示先列计划再执行"
		}
		return planGateNudgeProse, "只回复了文字没有行动，已提示先列计划再执行"
	}
	if pg.planNudged && !pg.planBounced {
		pg.planBounced = true
		if pg.sawProgress {
			// It acted after the plan nudge; this reply is the conclusion.
			return "", ""
		}
		if hasTodo {
			return actionNudgeTodo, "只说了没做，要求立即行动"
		}
		return actionNudgeWork, "只说了没做，要求立即行动"
	}
	if !pg.todoNudged && todoOpen {
		pg.todoNudged = true
		return unfinishedTodoNudge, "任务清单还有未完成项，要求核对或显式跳过"
	}
	return "", ""
}

// step folds one executed step into the turn's progress state. It returns the
// correction to inject (empty when none) and the notice to show with it. A stuck
// turn is never concluded here: the correction is a nudge that asks the model to
// focus on its goal and act, while the turn's other ceilings still bound it.
//
// The thresholds are deliberately generous — they are meant to catch a model that
// is clearly stuck, not a long turn. A retrieval agent that reads forty sources
// before writing is a long turn, not a stuck one; the point of the guard is a turn
// that has no plan yet (not tracked), a turn with a plan that has stopped moving
// (noProgress after planning), and the "all talk, no action" plane above. The
// call and step ceilings still bound the long ones.
func (pg *progressGuard) step(ran, madeProgress bool, todo string) (nudge, notice string) {
	if ran {
		pg.looked = true
	}
	todoProgress := todo != pg.todoState
	pg.todoState = todo
	if todoProgress {
		pg.todoSeen = true
	}
	if madeProgress || todoProgress {
		pg.sawProgress = true
		pg.noProgress = 0
		pg.emptyStreak = 0
		return "", ""
	}
	if !madeProgress {
		// A step that failed rather than merely read. The same-call failure guard
		// and the call ceilings answer for repeated errors; counting a turn that is
		// debugging (search → fix → test → fix) here would force it into conclude
		// with the work half done.
		pg.emptyStreak++
	}
	pg.noProgress++
	if !pg.todoSeen {
		// No plan exists, so "no progress" has no target yet: the plan gate is the
		// answer for that, not the streak.
		return "", ""
	}
	if pg.nudges < maxNoProgressNudges && pg.emptyStreak >= emptyNudgeAt {
		pg.nudges++
		pg.emptyStreak = 0
		if pg.noProgress >= noProgressFocusAt {
			return noProgressFocusNudge, fmt.Sprintf("连续 %d 步没有实际进展，已注入聚焦目标提示", pg.noProgress)
		}
		return noProgressNudge, fmt.Sprintf("连续 %d 步没有实际进展，已注入纠偏提示", pg.noProgress)
	}
	return "", ""
}
