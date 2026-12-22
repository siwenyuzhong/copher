package core_test

import (
	"testing"

	"copher/internal/core"
)

func TestAwaitsUserReply(t *testing.T) {
	waiting := []string{
		"那么，第一题：请解释 TCP 三次握手的过程？",
		"轮到你了。",
		"请作答。",
		"你的答案是什么?",
		"你怎么看?",
		"What do you think?",
		"  Over to you.  ",
	}
	for _, s := range waiting {
		if !core.AwaitsUserReply(s) {
			t.Errorf("AwaitsUserReply(%q) = false, want true", s)
		}
	}

	working := []string{
		"",
		"我已经完成了第一步，接下来继续第二步。",
		"这里的瓶颈是磁盘 IO 吗？我已经通过 iostat 确认了，确实是。",
		"任务清单里还剩两项，我现在继续处理。",
		"Done.",
	}
	for _, s := range working {
		if core.AwaitsUserReply(s) {
			t.Errorf("AwaitsUserReply(%q) = true, want false", s)
		}
	}
}
