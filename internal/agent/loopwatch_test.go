package agent

import (
	"strconv"
	"strings"
	"testing"
)

func TestLoopWatchCatchesDegenerateReasoning(t *testing.T) {
	cases := map[string]string{
		"reasoning loop": strings.Repeat("让我读 MessageItem 1-60。继续。我需要看 UserRow。读。", 60),
		"markup echo":    strings.Repeat("在中文区与英文区 files.copyPath 行后加 tree.title 与 tree.hint。", 40),
		"english loop":   strings.Repeat("Let me read the first 60 lines of MessageItem. Continue. I need to see UserRow. ", 40),
		// Every segment here is under the 8-rune sentence floor; the turn that
		// motivated this case burned five minutes on exactly this cycle.
		"short phrase cycle": strings.Repeat("好。执行。好。我执行。好。让我执行。好。执行。好。我执行。好。最终。好。执行。", 60),
		"single short echo":  strings.Repeat("执行。", 600),
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			var w loopWatch
			var acc strings.Builder
			fired := false
			for _, chunk := range splitChunks(text, 200) {
				acc.WriteString(chunk)
				if looping, _, _ := w.looping(acc.String()); looping {
					fired = true
					break
				}
			}
			if !fired {
				t.Fatalf("watch never fired on %d bytes of repetition", len(text))
			}
		})
	}
}

func TestLoopWatchLeavesProseAlone(t *testing.T) {
	var prose strings.Builder
	for i := 0; i < 120; i++ {
		prose.WriteString("不同的句子编号")
		prose.WriteString(strconv.Itoa(i))
		prose.WriteString("：这一行讨论的是完全不同的主题，比如构建系统、测试策略或者界面渲染的细节。")
	}
	// A few repeated boilerplate lines, far below the threshold.
	code := strings.Repeat("if err != nil {\n\treturn err\n}\n", 3)
	text := prose.String() + code + strings.Repeat("好的。", 200)

	var w loopWatch
	var acc strings.Builder
	for _, chunk := range splitChunks(text, 200) {
		acc.WriteString(chunk)
		if looping, _, _ := w.looping(acc.String()); looping {
			t.Fatalf("watch fired on legitimate text at %d bytes", acc.Len())
		}
	}
}

func TestLoopWatchLeavesShortDiverseProseAlone(t *testing.T) {
	// A Q&A transcript: the answer repeats verbatim two hundred times, but the
	// questions around it are all different. That is prose, not an echo.
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString("问")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("：这一项可以通过吗？答：可以。依据见清单第")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("条。")
	}
	var w loopWatch
	var acc strings.Builder
	for _, chunk := range splitChunks(b.String(), 200) {
		acc.WriteString(chunk)
		if looping, _, _ := w.looping(acc.String()); looping {
			t.Fatalf("watch fired on diverse short sentences at %d bytes", acc.Len())
		}
	}
}

func splitChunks(s string, n int) []string {
	var out []string
	for len(s) > 0 {
		if n > len(s) {
			n = len(s)
		}
		out = append(out, s[:n])
		s = s[n:]
	}
	return out
}
