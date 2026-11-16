package provider

import (
	"errors"
	"fmt"
	"testing"
)

// 网关拒绝"说这段话"的那些说法，一家一句：认不全，用户就会在某一家身上重新看见那行红字。
func TestContentFilteredRecognizesModerationRefusals(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"openai in-stream", errors.New("provider error: Output data may contain inappropriate content.")},
		{"openai content policy", errors.New("provider error: The response was filtered due to the prompt triggering our content policy.")},
		{"azure responsible ai", &HTTPError{Status: 403, Body: `{"error":{"code":"ResponsibleAIPolicyViolation"}}`}},
		{"dashscope inspection", errors.New("provider error: <400> InternalError.Algo.DataInspectionFailed: Input text data may contain inappropriate content.")},
		{"gemini in-stream", errors.New("provider error: Response was blocked due to PROHIBITED_CONTENT")},
		{"中文网关", errors.New("provider error: 内容审核未通过，请修改输入后重试")},
		{"中文网关违规", errors.New("provider error: 输入涉嫌违规，已拒绝")},
		{"flagged", errors.New("provider error: This message was flagged as potential spam.")},
	}
	for _, c := range cases {
		if !ContentFiltered(c.err) {
			t.Errorf("%s: not recognized as a content filter refusal: %v", c.name, c.err)
		}
	}
}

// 反过来：能重试、能压缩、该报错的那些失败，不能被当成"审核拦下了"而静悄悄收尾。
func TestContentFilteredLeavesOtherFailuresAlone(t *testing.T) {
	cases := []error{
		nil,
		errors.New("provider returned 429: too many requests"),
		errors.New("provider returned 500: internal server error"),
		&HTTPError{Status: 400, Body: "This model's maximum context length is 8192 tokens"},
		errors.New("connection refused"),
		errors.New("provider error: invalid api key"),
		errors.New("provider returned 404: model not found"),
		// 工具输出里出现"safety"不算：那是正文，不是拒绝。这条守的是只认错误文字这一条线。
		errors.New("tool error: grep: no matches for safety"),
	}
	for _, err := range cases {
		if ContentFiltered(err) {
			t.Errorf("mistaken for a content filter refusal: %v", err)
		}
	}
}

func TestFilteredFinish(t *testing.T) {
	for _, f := range []string{"content_filter", "Content_Filter", "safety", "prohibited_content", "refusal", "recitation"} {
		if !FilteredFinish(f) {
			t.Errorf("finish %q should read as a content block", f)
		}
	}
	for _, f := range []string{"", "stop", "length", "max_tokens", "tool_calls", "end_turn", "stop_sequence"} {
		if FilteredFinish(f) {
			t.Errorf("finish %q is not a content block", f)
		}
	}
}

// 包装过的错误也要认得：engine 拿到的是 fmt.Errorf 串过的一层。
func TestContentFilteredSeesThroughWrapping(t *testing.T) {
	err := fmt.Errorf("model %s: %w", "gpt-4o-mini", errors.New("provider error: Output data may contain inappropriate content."))
	if !ContentFiltered(err) {
		t.Fatalf("a wrapped refusal was not recognized: %v", err)
	}
}
