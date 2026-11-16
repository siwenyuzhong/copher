package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestRenderMarkdown(t *testing.T) {
	src := strings.Join([]string{
		"### 标题",
		"- 项目 **粗体**",
		"  - 嵌套 `code`",
		"1. 第一项",
		"- [ ] 未完成",
		"- [x] 已完成",
		"> 引用",
		"| 模块 | 作用 |",
		"| --- | --- |",
		"| session | 会话 |",
		"[链接](https://example.com) 和 ~~删除~~",
		"```python",
		"def main():",
		`    print("hi")`,
		"```",
		"---",
	}, "\n")
	want := []string{
		"▌ 标题",
		"• 项目 粗体",
		"  • 嵌套 code",
		"1. 第一项",
		"☐   未完成",
		"☑   已完成",
		"│ 引用",
		"  ╭─────────┬──────╮",
		"  │ 模块    │ 作用 │",
		"  ├─────────┼──────┤",
		"  │ session │ 会话 │",
		"  ╰─────────┴──────╯",
		"链接 https://example.com 和 删除",
		"  python",
		"  def main():",
		`      print("hi")`,
		"──────────────────────────────────────────────────────────────────────────────",
	}
	got := strings.Split(ansi.Strip(renderMarkdown(src, 80)), "\n")
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rendered:\n%q\nwant:\n%q", got, want)
	}
}
