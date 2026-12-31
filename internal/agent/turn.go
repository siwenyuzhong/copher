package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/tool"
)

// failCorrectAt and failConcludeAt say what a repeated identical failure costs:
// three earns a correction in the transcript, six means the correction was not
// read and the turn is withdrawn to its deliverables.
const failCorrectAt, failConcludeAt = 3, 6

// answerAction is how one answer with no tool calls leaves the step loop.
type answerAction int

const (
	answerContinue answerAction = iota
	answerBreak
	answerReturn
)

// answerState carries the turn state the no-tool-call branch reads. The branch
// is the largest single decision in the loop — truncation resume, empty reply,
// steering, the progress guard, plan approval, the verification gate and the
// reviewer — and keeping it in Run made the loop hard to read and the branch
// impossible to test on its own.
//
// Counters point at the loop's variables: the branch increments them and the
// next step must see that increment, so a copy would silently reset a budget.
type answerState struct {
	e   *Engine
	ctx context.Context
	h   core.Host

	asst      *core.Message
	truncated bool

	agentName  string
	model      string
	promptText string
	agentCfg   config.Agent
	toolMap    map[string]tool.Tool
	pg         *progressGuard
	// loopDelivery marks the narrow one-shot delivery step after a repetition-
	// exhausted turn: no progress guard may send it back for more "work".
	loopDelivery bool

	sawMutation   bool
	acceptanceRan bool
	touched       []string
	verifyLimit   int
	reviewLimit   int

	maxTruncResume int
	maxEmptyRetry  int

	truncs       *int
	empties      *int
	wrap         *int
	verifyRounds *int
	reviewRounds *int

	room         func(int) bool
	rebind       func()
	conclude     func(string)
	injectSteers func() int
	// onReasoningRetry arms the next request to turn thinking off for one step.
	onReasoningRetry func()
}

func (a *answerState) handle() (answerAction, error) {
	e, ctx, h := a.e, a.ctx, a.h
	asst, truncated := a.asst, a.truncated
	agentName, model, promptText := a.agentName, a.model, a.promptText
	agentCfg, toolMap, pg := a.agentCfg, a.toolMap, a.pg
	room, rebind, conclude, injectSteers := a.room, a.rebind, a.conclude, a.injectSteers

	// A reply cut off by the output cap is a half sentence, not an answer.
	// Resume it with a synthetic nudge instead of ending the turn: without
	// this the user sees the agent stop mid-thought and no error anywhere.
	if truncated && room(1) {
		if *a.truncs < a.maxTruncResume {
			*a.truncs++
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Agent: agentName, Model: model,
				Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
					Text: "[系统] 上一条回复达到输出长度上限被截断。请从中断处原样继续，不要重复已输出的内容；需要调用工具时直接调用。"}},
				CreatedAt: time.Now().UTC(),
			})
			h.Emit(core.EvNotice, map[string]any{
				"level":   "info",
				"message": fmt.Sprintf("输出达到长度上限，自动续写 %d/%d", *a.truncs, a.maxTruncResume),
			})
			return answerContinue, nil
		}
		// The resume budget is spent. An error here would throw away
		// everything already streamed; the same forced conclusion a stuck
		// turn gets delivers it instead. A turn that is already concluding
		// keeps its partial answer, says where it stopped, and ends cleanly.
		if *a.wrap == 0 {
			conclude(fmt.Sprintf("回复已 %d 次达到输出长度上限。", *a.truncs))
			return answerContinue, nil
		}
		asst.Parts = append(asst.Parts, &core.Part{ID: newPartID(), Type: core.PartText, State: core.StateDone,
			Text: "（回复反复达到输出长度上限，已在此收尾。调大配置里该模型的 output，或把问题拆小，可拿到完整内容。）"})
		h.UpdateMessage(asst)
	}
	if !answered(asst) {
		// Nothing actionable came back: no answer and no call. A thought
		// alone belongs here too. It is not an answer — it is the model
		// thinking out loud and then stopping, and treating it as one ends
		// the turn on a full reasoning block with nothing under it, which
		// reads as the agent giving up for no reason. Ask again rather than
		// end the turn on an error the person has to notice and retry by
		// hand. The empty assistant message this step saved is not sent back
		// into the prompt: the request builder drops a message with neither
		// text nor calls.
		if room(1) && *a.empties < a.maxEmptyRetry {
			*a.empties++
			if hasReasoning(asst) && a.onReasoningRetry != nil {
				a.onReasoningRetry()
			}
			nudge, notice := emptyReplyNudge(asst)
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Agent: agentName, Model: model,
				Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
					Text: nudge}},
				CreatedAt: time.Now().UTC(),
			})
			h.Emit(core.EvNotice, map[string]any{
				"level":   "info",
				"message": fmt.Sprintf("%s %d/%d", notice, *a.empties, a.maxEmptyRetry),
			})
			return answerContinue, nil
		}
		if hasReasoning(asst) && a.conclude != nil {
			// A model that keeps thinking without answering cannot be argued into
			// answering by another nudge. End the turn through the normal conclusion
			// ladder (tools narrowed, then prose-only) so the user gets a delivered
			// result instead of a failed turn on every "继续".
			a.conclude("模型连续只输出思考、没有给出回答或调用工具。")
			asst.Parts = append(asst.Parts, &core.Part{ID: newPartID(), Type: core.PartText, State: core.StateDone,
				Text: "（模型连续只输出思考，没有给出回答或调用工具，已按已有进展收尾。）"})
			h.UpdateMessage(asst)
			return answerBreak, nil
		}
		err := errors.New("model returned an empty response")
		if *a.empties > 0 {
			err = fmt.Errorf("%w (%d retries)", err, *a.empties)
		}
		asst.Error = err.Error()
		h.UpdateMessage(asst)
		return answerReturn, err
	}
	// A steer that arrived during the answer belongs to this turn; reading
	// it here continues one conversation instead of starting another.
	if room(1) && injectSteers() > 0 {
		return answerContinue, nil
	}
	// Progress guard: a weak model answers in prose with no tool call and no
	// work behind it. One nudge sends it back to work; after that the turn
	// concludes with whatever it has instead of stopping on a plan it never
	// acted on. Every guard still leaves the turn one step to answer, so the
	// force-answer path below keeps the last word.
	if pg != nil && room(2) && *a.wrap == 0 && !a.loopDelivery {
		taskListExists, taskListOpen := taskListStatus(ctx, e.tasks, h)
		if nudge, notice := pg.nudge(asst, h.Meta().Mode == core.ModePlan, toolMap["todo"] != nil, taskListExists, taskListOpen); nudge != "" {
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Agent: agentName, Model: model,
				Parts:     []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: nudge}},
				CreatedAt: time.Now().UTC(),
			})
			h.Emit(core.EvNotice, map[string]any{"level": "info", "message": notice})
			return answerContinue, nil
		}
	}
	// In plan mode the answer is a proposal, not work. The client decides
	// whether it becomes work; approving retargets the session and this same
	// turn carries on into execution.
	if room(1) && !a.loopDelivery && e.approvePlan(ctx, h) {
		rebind()
		if pg != nil {
			// An approved plan is acting. The continuation that follows is the
			// plan's execution, so the plan gate must not demand a plan from it.
			pg.executed = true
		}
		return answerContinue, nil
	}
	// A turn that rewrote files and ran nothing that could have failed them
	// has not verified the work, whatever it just reported. Ask for the check
	// once, then let it finish: the gate closes the gap between "I changed it"
	// and "I changed it and it builds", which is the common miss, and does not
	// turn into a second loop that never converges.
	//
	// wrap must be 0. A turn already forced to conclude has had its retrieval
	// and run tools taken away — demanding evidence from it is a demand it
	// physically cannot meet, and the turn would burn its remaining steps.
	if agentCfg.VerificationWanted(e.cfg.Verification.Enabled) &&
		a.sawMutation && !a.acceptanceRan && *a.verifyRounds < a.verifyLimit &&
		*a.wrap == 0 && !a.loopDelivery && room(1) {
		*a.verifyRounds++
		h.AppendMessage(&core.Message{
			ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
			Agent: agentName, Model: model,
			Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
				Text: "[系统] 本回合改动了工作区的文件，但没有运行任何可能失败的检查。先用项目自己的工具验证这些改动：格式化、构建、跑覆盖改动部分的测试，把实际运行的命令和它的结果一起说清楚；确实无法验证就直说哪里验证不了、为什么，不要把未验证的改动描述成已完成的。验证写完之后，把原本要交给用户的那份回答完整地重新给一遍——用户要看到的是他问的东西，验证只是附在后面的说明。"}},
			CreatedAt: time.Now().UTC(),
		})
		h.Emit(core.EvNotice, map[string]any{
			"level":   "info",
			"message": fmt.Sprintf("改动后未运行任何检查，要求验证 %d/%d", *a.verifyRounds, a.verifyLimit),
		})
		return answerContinue, nil
	}
	// The reviewer looks at what the turn produced with fresh eyes. It runs
	// only on a turn that named files it wrote: there is nothing to judge in
	// an answer that only read the repository or another machine, and a child
	// session costs a real model run. The test is the touched list, not the
	// mutated flag — a reviewer handed "(no files)" and no git history cannot
	// judge anything honestly, and gets pushed into inventing findings or
	// demanding artifacts for a change that never happened.
	//
	// Budget: one review round is one spawn plus one step. The child's own
	// tool calls are not counted here — it answers to its own turn limits — so
	// the worst case this gate adds is two steps against MaxSteps and nothing
	// against MaxToolCalls. The last two steps belong to conclude() already, so
	// a task that finished its work inside the budget still gets to finish it.
	if e.spawn != nil &&
		agentCfg.ReviewWanted(e.cfg.Review.Enabled) &&
		len(a.touched) > 0 && *a.reviewRounds < a.reviewLimit &&
		*a.wrap == 0 && !a.loopDelivery && room(1) {
		*a.reviewRounds++
		brief := reviewBrief(promptText, a.touched, a.acceptanceRan, asst.Text(), reviewChanges(ctx, h.Workdir(), a.touched))
		pass, findings, reviewed := e.reviewTurn(ctx, h, brief)
		if !pass {
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Agent: agentName, Model: model,
				Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
					Text: "[系统] 复核智能体不认可本回合的改动，认为它尚未完成。以下是它指出的问题，请逐条处理：能修的就修，判断不成立的那条要说明为什么不成立，不要默认接受。处理完后重新给出结论。\n\n" + findings}},
				CreatedAt: time.Now().UTC(),
			})
			h.Emit(core.EvNotice, map[string]any{
				"level":   "warn",
				"message": fmt.Sprintf("复核未通过，退回修改 %d/%d", *a.reviewRounds, a.reviewLimit),
			})
			return answerContinue, nil
		}
		// A pass is worth saying out loud: without it the user cannot tell
		// "reviewed and clean" from "never reviewed". Which is exactly why a turn
		// the reviewer could not judge must not claim this line — the warn notice
		// above already said it was let through unreviewed, and following that with
		// "复核通过" reads as a second opinion that overruled the first.
		if reviewed {
			h.Emit(core.EvNotice, map[string]any{"level": "info", "message": "复核通过"})
			// And it is worth leaving behind, not just flashing. The notice is
			// gone in a second and the reviewer's own session was never
			// anybody's to find; the judgement belongs beside the work it
			// judges, in the same conversation, where it can be re-read after
			// the toast faded.
			passed := "[系统] 复核智能体已通过本回合的改动。"
			if comment := strings.TrimSpace(findings); comment != "" {
				passed += "\n\n它的意见：\n\n" + core.ClipBytes(comment, 4000)
			}
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Agent: agentName, Model: model,
				Parts:     []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: passed}},
				CreatedAt: time.Now().UTC(),
			})
		}
	}
	// One more read before the turn lets go: a steer that arrived while
	// the reviewer was working (and cut that review short) is the user
	// redirecting this conversation, not starting a new one. Consumed
	// here it stays inside the turn; left in the mailbox, finishRun would
	// requeue it and the person watches their interjection turn into a
	// message that waits.
	if room(1) && injectSteers() > 0 {
		return answerContinue, nil
	}
	return answerBreak, nil
}

// moderateOutput ends a turn whose model was blocked by a provider-side content
// filter. The gateway's "Output data may contain inappropriate content." is
// about what the model wanted to say, not about this machine: re-running the
// same turn hits the same silence. What already streamed is kept, a sentence
// explains the gap, and the turn is treated as answered.
func (e *Engine) moderateOutput(h core.Host, asst *core.Message, calls []*core.Part, agentName, model, reason string) string {
	note := "（这一段被模型侧的内容审核拦下，已省略。前面的内容不受影响。）"
	if asst == nil || strings.TrimSpace(asst.Text()) == "" {
		note = "模型侧的内容审核拦下了这段回复，这里没有可展示的内容。要它就把问题换个说法再问一次。"
	}
	if asst == nil {
		h.AppendMessage(&core.Message{
			ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleAssistant,
			Agent: agentName, Model: model,
			Parts:     []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: note}},
			CreatedAt: time.Now().UTC(),
		})
	} else {
		// 半路被裁的正文与思考还挂在 streaming 上：这一回合到此为止不会再有 delta
		// 了，不收尾的话，对话里那一行会永远闪着一个还在输出的光标。
		for _, p := range asst.Parts {
			if p != nil && p.Tool == nil && p.State == core.StateStreaming {
				p.State = core.StateDone
			}
		}
		// 这一列里的调用都还没跑过（跑过的在 earlier step 里就收尾了）。审核把它们
		// 裁在半路时，留下的是一段残缺的 JSON 而不是那次调用：每一笔都要给个说法，
		// 不然历史里挂着一次没有结果的工具调用，下一句请求连发都发不出去。
		for _, p := range calls {
			if p != nil && p.Tool != nil {
				setToolError(p, "模型侧的内容审核拦下了这一回合，这次调用没有执行。")
			}
		}
		asst.Parts = append(asst.Parts, &core.Part{ID: newPartID(), Type: core.PartText, State: core.StateDone, Text: note})
		asst.CompletedAt = time.Now().UTC()
		h.UpdateMessage(asst)
	}
	e.log.Warn("provider content filter", "session", h.ID(), "model", model, "reason", reason)
	h.Emit(core.EvNotice, map[string]any{
		"level":   "warn",
		"message": "模型侧的内容审核拦下了这一段，已省略被拦下的部分；这一回合到此收尾。",
	})
	return core.TurnReasonFiltered + ": " + reason
}

// noteToolFailures turns a repeated identical failure into a correction and, at
// the second threshold, into a forced conclusion. A failing call is information;
// the same call failing the same way is a habit, and the turn should not pay for
// it until the step ceiling.
func (e *Engine) noteToolFailures(h core.Host, agentName, model string, ran []*core.Part, counts map[string]int, conclude func(string)) {
	for _, part := range ran {
		if part == nil || part.Tool == nil || part.Tool.State != core.StateError {
			continue
		}
		msg := part.Tool.Error
		if strings.TrimSpace(msg) == "" || strings.Contains(msg, "interrupted by user steering") {
			// A call the user interrupted is not the model's mistake to
			// learn from; counting it would punish a steer with a lecture.
			continue
		}
		sig := failureSignature(part.Tool.Name, msg)
		counts[sig]++
		n := counts[sig]
		if n == failCorrectAt {
			line := strings.SplitN(strings.TrimSpace(msg), "\n", 2)[0]
			if r := []rune(line); len(r) > 200 {
				line = string(r[:200])
			}
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Agent: agentName, Model: model,
				Parts: []*core.Part{{ID: newPartID(), Type: core.PartText, State: core.StateDone,
					Text: fmt.Sprintf("[系统] 工具 %q 已连续 %d 次以完全相同的错误失败：%s\n重复一次已被拒绝的调用不会得到不同的结果。改变方法：先读相关的文件或日志弄清失败原因，换一条命令、另一个路径或换一种工具；确实越不过这个障碍，就直说缺口并交付其余部分。下一条消息里不得出现一模一样的调用。", part.Tool.Name, n, line)}},
				CreatedAt: time.Now().UTC(),
			})
			h.Emit(core.EvNotice, map[string]any{
				"level":   "warn",
				"message": fmt.Sprintf("同一调用连续失败 %d 次，已注入纠偏提示（%s）。", n, part.Tool.Name),
			})
		}
		if n == failConcludeAt {
			conclude(fmt.Sprintf("%s 已连续失败 %d 次且错误完全相同。", part.Tool.Name, n))
		}
	}
}
