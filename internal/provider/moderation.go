package provider

import "strings"

// 内容审核的辨认。
//
// 网关把自己的内容过滤拦下来时说的是各家方言：OpenAI 兼容层的 finish_reason、阿里百炼
// 的 "Output data may contain inappropriate content"、Gemini 的 SAFETY、Anthropic 的
// refusal。它们只有一个共同的含义 —— 被拦下的是这段文字，不是这台机器。
//
// 所以这里只认错误的文字（流内的 provider error、非 2xx 的响应体），不认模型正说出来
// 的内容：一个 agent 在回答里写 "safety" 是再普通不过的事，那是正文，不是拒绝。
var moderationMarks = []string{
	"inappropriate content",
	"content_filter",
	"content filter",
	"content policy",
	"contentpolicy",
	"policy violation",
	"policyviolation",
	"data_inspection_failed",
	"datainspectionfailed",
	"prohibited content",
	"prohibited_content",
	"safety settings",
	"responsible ai",
	"was flagged",
	"flagged as",
	"内容审核",
	"审核不通过",
	"审核未通过",
	"涉嫌违规",
	"违规内容",
	"敏感内容",
	"不适宜内容",
}

// ContentFiltered reports whether a provider error is its own content filter
// refusing to deliver text. It is not a fault in the runtime, not a question of
// prompt size, and not something a retry can fix: what the gateway wanted to say
// is simply not coming. Callers owe the user a sentence saying so in their own
// language, not a line of vendor English painted as a failure.
func ContentFiltered(err error) bool {
	if err == nil {
		return false
	}
	body := strings.ToLower(err.Error())
	for _, m := range moderationMarks {
		if strings.Contains(body, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

// FilteredFinish reports whether a provider's finish reason is a content block
// rather than an output cap. "content_filter" is what an OpenAI-compatible gateway
// sends when it stops mid-reply without raising an error at all: the stream ends,
// the sentence stops in the middle, and nothing anywhere says why.
func FilteredFinish(finish string) bool {
	switch strings.ToLower(finish) {
	case "content_filter", "safety", "recitation", "prohibited_content", "blocked", "refusal", "image_safety":
		return true
	default:
		return false
	}
}
