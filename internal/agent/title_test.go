package agent

import "testing"

func TestCleanTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  Refactor   the\n payment loop ", "Refactor the payment loop"},
		{`"Retry policy for uploads"`, "Retry policy for uploads"},
		{"Summarizing the diff.", "Summarizing the diff"},
		{"「登录流程」", "登录流程"},
		{"", ""},
		{".", ""},
		// A rambling answer is rescued to its first 40 runes, not thrown away:
		// a shortened model title beats the placeholder it replaces.
		{repeat("word ", 12), repeat("word ", 7) + "word"},
		{"标题：项目代码重构", "项目代码重构"},
		{"The title is: Greeting checks", "Greeting checks"},
		{"这是一段关于问候的对话。模型随后展开了解释……", "这是一段关于问候的对话"},
		{"\n\n  \n  \"Greeting the assistant\"  ", "Greeting the assistant"},
	}
	for _, c := range cases {
		if got := cleanTitle(c.in); got != c.want {
			t.Errorf("cleanTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}
