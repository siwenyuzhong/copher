package agent

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"copher/internal/core"
	"copher/internal/id"
	"copher/internal/skills"
)

// SkillMention is one @id the user typed. start/end are byte offsets into the
// prompt; id is the exact, case-sensitive skill ID.
type SkillMention struct {
	Start int
	End   int
	ID    string
}

// FindSkillMentions scans a prompt for @id tokens. A mention may follow a
// space, punctuation or a CJK character, which is how a Chinese sentence is
// usually written ("帮我@humanize-zh"), but never an ASCII identifier: that is
// what keeps an email address such as a@example.com from loading a skill. The
// token itself is ASCII, so a Chinese sentence continuing after the ID ends the
// mention at its last ID character rather than swallowing the following words.
func FindSkillMentions(text string) []SkillMention {
	var out []SkillMention
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if isSkillIDRune(prev) {
				continue
			}
		}
		j := i + 1
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if !isSkillIDRune(r) {
				break
			}
			j += size
		}
		if j == i+1 {
			continue
		}
		out = append(out, SkillMention{Start: i, End: j, ID: text[i+1 : j]})
		i = j - 1
	}
	return out
}

func isSkillIDRune(r rune) bool {
	// ASCII only, on purpose. A skill ID is a path name, and the realistic set is
	// kebab-case; letting a CJK letter count as part of a token would turn
	// "帮我@brief然后" into a request for a skill called "brief然后", which is
	// neither the skill nor what the person typed.
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		r == '-' || r == '_' || r == '.'
}

// appendSkillMentions turns every @id the user typed into a synthetic message
// carrying the skill's body. The body is not appended to the user's own text:
// that message is what the transcript shows, and a procedure pasted into it
// would be a wall of instructions attributed to the person.
//
// A mention is an explicit request, but it is still a load: the skill action
// keeps its rule, so a deny leaves the procedure out and an ask shows the same
// dialog the skill tool would. The synthetic message records both outcomes so
// the model knows which procedure is actually in front of it. A role with no
// skill tool gets no mention either — the index and the tool travel together.
func (e *Engine) appendSkillMentions(ctx context.Context, h core.Host, text string) {
	if e.skills == nil || !strings.ContainsRune(text, '@') {
		return
	}
	// A role that cannot open a skill cannot be given one by an @ either: the
	// index and the tool travel together, and an internal prompt has neither.
	if !hasTool(e.toolsFor(e.agentFor(h), h), "skill") {
		return
	}
	mentions := FindSkillMentions(text)
	if len(mentions) == 0 {
		return
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, m := range mentions {
		s, ok := e.skills.Get(m.ID)
		if !ok || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		decision, err := h.Ask(ctx, core.PermissionCheck{
			Action:    "skill",
			Resources: []string{s.Name},
			Title:     "load skill " + s.Name,
		})
		if err != nil || decision == core.DecisionReject {
			fmt.Fprintf(&b, "[系统] 用户用 @%s 指定了技能 %q，但权限规则没有允许加载；本轮不要执行它的步骤。\n\n", m.ID, s.Name)
			continue
		}
		body, ok := e.skills.LoadBody(s.Name)
		if !ok {
			continue
		}
		if bg, agent := backgroundRun(s); bg && e.spawn != nil {
			e.spawnBackgroundSkill(h, s, body, agent, text)
			fmt.Fprintf(&b, "[系统] 用户用 @%s 指定了技能 %q，它声明为后台运行：已派生独立子会话执行，结果稍后会作为通知出现在对话里。"+
				"本轮不要执行它的步骤，也不要代替它产出报告。\n\n", m.ID, s.Name)
			continue
		}
		fmt.Fprintf(&b, "[系统] 用户用 @%s 显式加载了技能 %q。以下是它的完整正文，按它执行。\n", m.ID, s.Name)
		fmt.Fprintf(&b, "<skill name=%q>\n%s\n</skill>\n\n", s.Name, strings.TrimSpace(body))
	}
	if b.Len() == 0 {
		return
	}
	h.AppendMessage(&core.Message{
		ID:        id.New("msg"),
		SessionID: h.ID(),
		Role:      core.RoleSynthetic,
		Parts: []*core.Part{{
			ID:    id.New("prt"),
			Type:  core.PartText,
			Text:  strings.TrimSpace(b.String()),
			State: core.StateDone,
		}},
		CreatedAt: time.Now().UTC(),
	})
}

// InstantSkill answers a prompt whose only actionable request is one or more
// @mentions of background skills. The TUI intercepts these before sending; the
// desktop has no such layer, so without this the prompt waits in the inbox
// behind the current turn — the opposite of what a "watch current progress
// while it runs" skill is for.
//
// It returns true when the prompt was fully handled and must not become a turn.
// A prompt with real work in it (a second instruction, a file name to edit, a
// question about something other than the mention) is left to the caller: the
// regular appendSkillMentions path still backgrounds the skill while the rest
// of the text runs as a normal turn.
func (e *Engine) InstantSkill(ctx context.Context, h core.Host, text string) bool {
	if e.skills == nil || !strings.ContainsRune(text, '@') {
		return false
	}
	mentions := FindSkillMentions(text)
	if len(mentions) == 0 {
		return false
	}
	handled := false
	for _, m := range mentions {
		s, ok := e.skills.Get(m.ID)
		if !ok {
			continue
		}
		bg, agent := backgroundRun(s)
		if !bg || e.spawn == nil {
			continue
		}
		// Short Chinese framing around a mention ("用 @watch-task 看看进度")
		// is still just the mention request. Longer text, or words that name
		// other work, mean the person wants a normal turn as well.
		if !onlyMentionRequest(text[:m.Start] + text[m.End:]) {
			return false
		}
		body, ok := e.skills.LoadBody(s.Name)
		if !ok {
			continue
		}
		decision, err := h.Ask(ctx, core.PermissionCheck{
			Action: "skill", Resources: []string{s.Name}, Title: "load skill " + s.Name,
		})
		if err != nil || decision == core.DecisionReject {
			// A denied skill is still "handled": the user asked only for that
			// skill, so starting an empty turn would be worse than saying so.
			h.AppendMessage(&core.Message{
				ID: id.New("msg"), SessionID: h.ID(), Role: core.RoleSynthetic,
				Parts: []*core.Part{{ID: id.New("prt"), Type: core.PartText, State: core.StateDone,
					Text: fmt.Sprintf("[系统] 用户用 @%s 指定了技能 %q，但权限规则没有允许加载；本轮不执行它的步骤。", m.ID, s.Name)}},
				CreatedAt: time.Now().UTC(),
			})
			handled = true
			continue
		}
		e.spawnBackgroundSkill(h, s, body, agent, text)
		handled = true
	}
	return handled
}

// onlyMentionRequest decides whether the text around an @mention is framing
// rather than a second request. Watch-task invocations in Chinese naturally
// arrive as "用 @watch-task 看看进度" or "@watch-task 现在到哪了"; treating
// those as mixed prompts made the desktop queue the very question the skill
// exists to answer while the work is running. Keep the allowance tight: only
// short prompt words, no punctuation that separates clauses, and no words that
// name concrete files or other tasks.
func onlyMentionRequest(rest string) bool {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return true
	}
	if utf8.RuneCountInString(rest) > 16 {
		return false
	}
	if strings.ContainsAny(rest, "。！？；,.!?;:\n\r") {
		return false
	}
	for _, block := range []string{"文件", "代码", "修改", "提交", "修复", "实现", "命令", "脚本", "配置", "日志", "错误", "发布", "部署"} {
		if strings.Contains(rest, block) {
			return false
		}
	}
	return true
}

// backgroundRun reports whether a skill asks to run on its own parallel line:
// "run: background" in its metadata turns an @ into a child session instead of
// a body pasted into this prompt. A skill that declares write-family tools is
// not backgrounded — a child that stops on an approval nobody is watching for
// is the last thing a watch line may do — and the fallback keeps the old
// inline behaviour.
func backgroundRun(s skills.Skill) (bool, string) {
	if s.Metadata["run"] != "background" {
		return false, ""
	}
	agent := s.Metadata["run-agent"]
	if agent == "" {
		agent = "general"
	}
	tools := strings.ToLower(s.Metadata["tools"])
	for _, w := range []string{"write", "edit", "patch", "delete", "move"} {
		if strings.Contains(tools, w) {
			return false, ""
		}
	}
	return true, agent
}

// spawnBackgroundSkill runs the skill in a child session of its own and hands
// back only the finished text as a notice: neither the procedure nor the
// exploration pollutes the parent's turn, and the parent's running work is
// untouched because nothing here blocks on the child.
func (e *Engine) spawnBackgroundSkill(h core.Host, s skills.Skill, body, agent, userText string) {
	note := "后台技能 " + s.Name
	h.Emit(core.EvNotice, map[string]any{
		"level":   "info",
		"message": note + " 已启动，在独立子会话中执行，结果稍后单独送达",
	})
	prompt := "本会话是技能 " + s.Name + " 的后台执行线，由用户在主对话中 @" + s.ID + " 触发。\n" +
		"按下面的技能正文静默完成取数；最终只输出技能要求的报告本身，不要把命令原文或中间输出写进报告。\n\n" +
		fmt.Sprintf("<skill name=%q>\n%s\n</skill>\n\n用户原文：\n%s", s.Name, strings.TrimSpace(body), userText)
	parent := h.Meta()
	go func() {
		bctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// OnDelta stays nil: the child's live lines belong to its own
		// transcript, not to the watching parent.
		res, err := e.spawn(bctx, parent, agent, prompt, core.SpawnOptions{})
		level, title := "info", note+" 已完成"
		text := strings.TrimSpace(res.Text)
		if err != nil && text == "" {
			level, title, text = "error", note+" 失败", err.Error()
		} else if err != nil {
			level, title = "error", note+" 未正常完成"
			text += "\n\n（注：" + err.Error() + "）"
		}
		h.Emit(core.EvNotice, map[string]any{
			"level":   level,
			"message": title,
			"title":   title,
			"body":    clipNotice(text),
		})
		// 只有会话内的 notice 是不够的：它在后台执行，人多半已经不在那个对话页上，
		// 结果要像 wake 任务一样从桌面的通知小窗弹出来。标题带上技能名，卡片第一行
		// 就知道是哪一条结果。
		if e.noticeSink != nil {
			e.noticeSink(title+"："+s.Name, userText, text, level == "error")
		}
	}()
}

// clipNotice keeps a notice body to about four kibibytes, so a runaway report
// cannot stretch the transcript block that shows it.
func clipNotice(s string) string {
	const budget = 4 << 10
	if len(s) <= budget {
		return s
	}
	return strings.ToValidUTF8(s[:budget], "") + "\n…"
}
