package agent

import "testing"

// A refusal for size that the engine cannot recognise is a turn that dies with
// its gauge at 100%: the auto-compaction that would have saved it never runs
// and the user is left the /compact hint. The vendors words the same 400
// differently enough that each family here was a real miss at some point.

func TestLooksOversized(t *testing.T) {
	oversized := []string{
		`this model's maximum context length is 8192 tokens. however, your request has 12000 input tokens`,
		`{"error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`,
		`range of input length should be [1, 32768]`,
		`reduce your prompt to at most 100000 characters`,
		`too many tokens in prompt`,
		`上下文超出窗口限制`,
	}
	for _, body := range oversized {
		if !looksOversized(400, body) {
			t.Fatalf("a size refusal was missed: %q", body)
		}
	}
	if !looksOversized(413, `entity too large`) {
		t.Fatal("a 413 was not read as size")
	}
	notOversized := []string{
		`rate limit exceeded`,
		`tpm limit reached`,
		`invalid api key`,
		`model not found`,
	}
	for _, body := range notOversized {
		if looksOversized(429, body) || looksOversized(400, body) {
			t.Fatalf("a non-size failure was read as size: %q", body)
		}
	}
}
