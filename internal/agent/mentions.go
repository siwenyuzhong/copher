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
	// 后台技能执行线的正文是从用户那条 @ 复制过来的技能正文 + 原始指令，属机器
	// 文本。正文里引用自己的 @watch-task 是说明书，不是又一次请求；在这里再派生
	// 一条后台线会让同样的正文层层复制下去，直到 depth 上限拒绝最内层——一条指令
	// 弹出启动提示、上限报错和沿途每一层的通知。用户手动输入仍走正常路径。
	if h.Meta().SkillLine {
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
	if e.skills == nil || !strings.ContainsRune(text, '@') || h.Meta().SkillLine {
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
		// 后台技能是一条独立的执行线，不是当前会话的下级：它去别处看进度，不该
		// 继承调用方的深度预算。调用方（例如已经派到一层下级的 general）预算已
		// 用尽时，沿用 parent.Depth 会让这条线在动手前就被 depth limit 拒绝，
		// 于是通知卡立刻弹「失败」、却没有报告——正是 watch-task 要避免的情形。
		// SkillLine 则告诉引擎：这条线里的正文是机器指令，正文中出现的 @id
		// （技能正文常以自己的 @watch-task 举例）不能再被当成一次新的技能调用，
		// 否则每层子会话都会再派生一条，直到撞上 depth 上限——用户只发了一条
		// 指令，却收到启动、上限报错和沿途每一层的通知。
		res, err := e.spawn(bctx, parent, agent, prompt, core.SpawnOptions{FreshLine: true, SkillLine: true})
		level, title := "info", note+" 已完成"
		text := strings.TrimSpace(res.Text)
		// 子会话若把派给它的指令原文当结果吐回来（失败时常见），那不是报告：它
		// 会把整段技能正文塞进通知卡片和任务中心。剔掉这段回声，剩下的正文才
		// 是人要看的结果；什么都没剩下就按真正的错误记一笔。
		text = stripPromptEcho(text, prompt)
		if err != nil && text == "" {
			level, title, text = "error", note+" 失败", err.Error()
		} else if err != nil {
			// 报告已经写出来了，收尾那步的错只写在附注里。子会话末尾撞上深度上限
			// （它还想再派一层下级）时错的正是"这一层没派成"，人要看的是报告本身；
			// 把它当成整次失败，通知卡会先报一遍错、再报一遍成功，同一个任务两次结论。
			if !onlyTrailingStops(err) {
				level, title = "error", note+" 未正常完成"
			}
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

// stripPromptEcho removes a verbatim copy of the instructions we handed the
// child from the text it returned. A model that fails before it starts the actual
// work sometimes repeats its prompt (or quotes most of it) instead of answering;
// filing that as the report makes the desktop card show pages of skill markdown.
// Only a verbatim copy is dropped — an ordinary answer that happens to quote one
// line of the request is left alone.
func stripPromptEcho(text, prompt string) string {
	if text == "" || prompt == "" {
		return text
	}
	if i := strings.Index(text, prompt); i >= 0 {
		out := text[:i] + text[i+len(prompt):]
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return trimmed
		}
		return ""
	}
	return text
}

// onlyTrailingStops names the errors that stop a child's last step without
// invalidating what it already wrote: a turn that ran into its step limit, a
// run the user interrupted, and a delegation the depth budget refused. They are
// appended to the report as a footnote; a failure with nothing to show still is
// a failure.
func onlyTrailingStops(err error) bool {
	msg := err.Error()
	for _, s := range []string{"step limit", "depth limit", "context canceled", "interrupted"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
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
