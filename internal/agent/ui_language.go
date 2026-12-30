package agent

import (
	"strings"
)

// normalizeUILang keeps only the two languages the interface ships. An empty or
// unrecognized value means the client did not express a preference, so the
// persona's existing "language of the request" rule stays in charge.
func normalizeUILang(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "zh", "zh-cn", "zh_cn":
		return "zh"
	case "en", "en-us", "en_us":
		return "en"
	}
	return ""
}

const uiLangDirectiveZh = "当前界面语言：中文。这是用户明确选择的输出语言，优先于本回合提问、旧摘要、历史消息或既往任何语言指示的语种。" +
	"本回合每一次推理、每一次输出（包括「思考过程」/reasoning、内部推理通道、todo、计划、过程说明、工具调用前后的叙述以及最终回复）都必须只使用中文，不得夹杂英文叙述或整句英文；" +
	"即使代码、命令、文件路径、标识符、工具名与工具输出是英文，围绕它们的思考与说明也要用中文写，这些原文内容本身保持原样不翻译。" +
	"尤其不要在思考过程里写 Let's / Now / I need to / The ... 这类英文开头，也不要用英文复述步骤。"

const uiLangDirectiveEn = "Current UI language: English. This is the user's explicit output choice and overrides the language of the prompt, any older summary, history or any prior language instruction. " +
	"Every reasoning step and every output in this turn (the thinking process, internal reasoning channel, todos, plan, progress narration and final answer) must be in English only, with no Chinese narration or whole Chinese sentences; " +
	"code, commands, file paths, identifiers, tool names and quoted tool output stay verbatim, but the thinking and narration around them must be in English."

// withUILangDirective appends an authoritative language block to the system
// prompt. It replaces any previous block so a mid-turn steer that switches the
// interface language cannot leave two conflicting instructions in the prompt.
func withUILangDirective(system, lang string) string {
	lang = normalizeUILang(lang)
	if lang == "" {
		return system
	}
	directive := uiLangDirectiveEn
	if lang == "zh" {
		directive = uiLangDirectiveZh
	}
	const start = "<ui_language>\n"
	const end = "\n</ui_language>"
	if i := strings.Index(system, start); i >= 0 {
		if j := strings.Index(system[i:], end); j >= 0 {
			system = system[:i] + system[i+j+len(end):]
		}
	}
	return strings.TrimSpace(system) + "\n\n" + start + directive + end
}
