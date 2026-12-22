package core

import "strings"

// AwaitsUserReply reports whether a message ends by asking the reader something,
// i.e. the assistant stopped so a person could answer rather than stopping because
// it ran out of steps. The sentry and the progress guard use this to tell
// "waiting for you" apart from "gave up mid-task": a conversation whose last
// assistant turn ends in a question is paused on a person and must not be nudged
// to carry on by itself.
//
// The signal is deliberately narrow to keep false positives low. A trailing
// question mark (ASCII or full-width) is the strong, unambiguous case. A short
// list of "over to you" phrases covers the common hand-offs that end on a full
// stop. A question mark in the middle of a message does not count — that is
// usually a rhetorical question the assistant answers in the same turn.
func AwaitsUserReply(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	// Strong signal: the message ends with a question mark.
	if strings.HasSuffix(s, "?") || strings.HasSuffix(s, "？") {
		return true
	}
	// "Over to you" endings that use a full stop or no punctuation at all.
	tail := strings.ToLower(strings.TrimRight(s, "。.!！~～ \t\n"))
	for _, phrase := range []string{
		"请回答", "请作答", "请给出你的答案", "请给出你的回答", "请告诉我你的",
		"你的答案", "你的回答", "你的看法", "你怎么看", "你选哪个",
		"轮到你", "该你了", "轮到你了", "等你回答", "等待你的回答", "期待你的回答",
		"你来回答", "请你选择", "请选择一个", "由你决定",
		"your turn", "over to you", "what do you think", "your answer",
	} {
		if strings.HasSuffix(tail, phrase) {
			return true
		}
	}
	return false
}
