package agent

import (
	"context"
	"strings"
	"time"

	"copher/internal/core"
	"copher/internal/id"
)

// injectSteers turns the prompts the user handed to the running turn into user
// messages, so the next request reads them. It reports how many were folded in.
func (e *Engine) injectSteers(ctx context.Context, h core.Host, agentName, model string) int {
	st := h.TakeSteers()
	if len(st) == 0 {
		return 0
	}
	for _, p := range st {
		text, attachments := e.promptAttachments(h, p)
		msg := &core.Message{
			ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleUser,
			Agent: agentName, Model: model,
			Parts:     append([]*core.Part{{ID: id.New("prt"), Type: core.PartText, Text: text, State: core.StateDone}}, attachments...),
			CreatedAt: time.Now().UTC(),
		}
		h.AppendMessage(msg)
		e.describeAttachedImages(ctx, h, model, attachments)
		// A steer is the same kind of decision as a prompt: an @id in it names a
		// procedure for this turn, and the composer offers the list mid-turn too.
		e.appendSkillMentions(ctx, h, text)
	}
	ids := make([]string, 0, len(st))
	for _, p := range st {
		ids = append(ids, p.ID)
	}
	h.Save(core.EvInboxInjected, map[string]any{
		"sessionID": h.ID(), "prompts": len(st), "promptIDs": ids, "inTurn": true,
	})
	return len(st)
}

// cleanTitle normalizes a model reply into something a session list can show. It
// returns "" when the reply is too long to be a title.
// cleanTitle folds the model's answer into something the session list can
// carry. A chatty model is rescued, not rejected: the first non-empty line
// wins, lead-ins like "标题：" go, the sentence after the first terminator
// goes, and a still-too-long head is cut to 40 runes at a word boundary —
// the same kind of head-clipping the first-prompt placeholder already does,
// so a shortened title from the model is strictly better than the fallback.
// Only an answer that survives all of that empty counts as a failure.
func cleanTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, "\"'“”「」`")
	lower := strings.ToLower(s)
	for _, lead := range []string{"标题是", "标题为", "标题：", "标题:", "题目：", "题目:", "the title is", "title is", "title:", "name:"} {
		if strings.HasPrefix(lower, lead) {
			s = strings.TrimSpace(s[len(lead):])
			break
		}
	}
	s = strings.TrimSpace(strings.TrimLeft(s, ":："))
	if i := strings.IndexAny(s, "。！？!?；;"); i > 0 {
		if head := strings.TrimSpace(s[:i]); head != "" {
			s = head
		}
	}
	s = strings.Trim(s, "\"'“”「」`")
	s = strings.TrimRight(s, ".,:;!?。，：；！？ ")
	if r := []rune(s); len(r) > 40 {
		cut := string(r[:40])
		if j := strings.LastIndexByte(cut, ' '); j > 20 {
			cut = cut[:j]
		}
		s = strings.TrimRight(cut, ".,:;!?。，：；！？ ")
	}
	return strings.TrimSpace(s)
}

// answered says whether a reply carries something the user can act on. Reasoning
// is deliberately not part of it: a model that thinks and then stops has produced
// no answer and no call, and a turn that ends there leaves the person with a
// thinking block and nothing else. Tool parts count even when no call parsed —
// the error they carry is something the next step has to read.
func answered(m *core.Message) bool {
	for _, p := range m.Parts {
		if p == nil {
			continue
		}
		switch p.Type {
		case core.PartText:
			if strings.TrimSpace(p.Text) != "" {
				return true
			}
		case core.PartTool:
			return true
		}
	}
	return false
}

func hasReasoning(m *core.Message) bool {
	for _, p := range m.Parts {
		if p != nil && p.Type == core.PartReasoning && strings.TrimSpace(p.Text) != "" {
			return true
		}
	}
	return false
}

// emptyReplyNudge chooses what to say to a reply that carried no answer and no
// call. A blank reply is a hiccup and only needs asking again; a reasoning-only
// reply is a model that never moved from thinking to doing, so it is told in
// words what thinking alone did not do.
func emptyReplyNudge(m *core.Message) (nudge, notice string) {
	if hasReasoning(m) {
		return "[系统] 上一条回复只有思考，没有给出回答，也没有调用工具。思考不会到达用户，也不会改变任何东西。请加快进度、结束空转的思考并做出动作：先用一两句话说明结论和接下来 2–4 步的计划，然后直接回答，或调用完成第一步所需的工具；不要跳过必要的验证与交付步骤，也不要在未确认的事实上给出结论。",
			"上一条回复只有思考，自动要求继续"
	}
	return "[系统] 上一条回复是空的（没有文字、思考，也没有工具调用）。请就当前情况直接给出回答，或调用工具继续；不要输出空内容。",
		"上一条回复为空，自动重问"
}
