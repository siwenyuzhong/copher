package quest

import (
	"fmt"
	"strings"

	"copher/internal/core"
)

// The brief is the only thing a round learns from the last one, so it carries the delta
// and nothing else. The spec — the goal, the requirements, the design — is already in the
// system prompt for every turn of this session; repeating it per round would spend tokens
// restating what did not change and blur the part that did: which command is red, which
// task is still open, what the reviewer said was missing.
//
// It also says, every round, who decides when this is over. A model that believes its own
// summary is the finish line will keep producing summaries.

// NextBrief composes the prompt for one round of work.
//
// findings is the reviewer's unmet complaint, if the judge said done and the whole-spec
// review did not agree; narrow names the bound the previous turn ran into, if it ran into
// one instead of converging.
func NextBrief(v *Verdict, round, maxRounds int, findings, narrow string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "第 %d/%d 轮。判定：%s\n\n", round, maxRounds, describeGap(v))

	if findings != "" {
		b.WriteString("验收命令与台账都过了，但整份 spec 的复核判 fail。缺的是：\n")
		b.WriteString(indent(firstNonEmpty(findings, "（复核没有给出内容）"), "  "))
		b.WriteString("\n请针对这份意见补，不要重跑已经绿的东西。\n\n")
	}

	if line := failingLine(v); line != "" {
		b.WriteString("没过的是：\n")
		b.WriteString(line)
		b.WriteString("\n")
	}

	if len(v.Open) > 0 {
		b.WriteString("台账里还欠：\n")
		b.WriteString(taskLines(v.Open, v.Ready))
		b.WriteString("\n")
	}

	if narrow != "" {
		// A turn that ended on a bound is out of room, not out of ideas, so the fix is a
		// smaller ask rather than the same ask repeated and hoped into convergence.
		one := ""
		if len(v.Ready) > 0 {
			one = v.Ready[0].Subject
		} else if len(v.Open) > 0 {
			one = v.Open[0].Subject
		}
		fmt.Fprintf(&b, "上一轮不是自己收尾的，是撞到了边界（%s）。这一轮只做一件事", narrow)
		if one != "" {
			fmt.Fprintf(&b, "：%s。", one)
		} else {
			b.WriteString("，范围由你按上面最小的缺口定。")
		}
		b.WriteString("做完这一件就停，不要在这轮里推进别的。\n\n")
	}

	b.WriteString("完成不由你宣布：上面那些命令跑绿、台账清空，这一轮才会停。")
	b.WriteString("把「做完了」写进回答没有任何作用，请把力气放在让它们真的过。\n")
	b.WriteString("目标见系统提示里的 <quest_spec>；本轮不需要重述它。")
	return b.String()
}

// failingLine lists what the judge ran and what it left, with the tail of the output that
// matters: a bare "exit 1" tells the model nothing it could act on.
func failingLine(v *Verdict) string {
	var b strings.Builder
	for _, c := range v.Commands {
		if !c.Skipped && c.Exit == 0 {
			continue
		}
		if c.Skipped {
			fmt.Fprintf(&b, "- `%s`：没有跑（%s）\n", c.Cmd, c.Reason)
			continue
		}
		fmt.Fprintf(&b, "- `%s`：退出 %d\n", c.Cmd, c.Exit)
		if out := tail(c.Output, 1200); out != "" {
			b.WriteString(indent(out, "    "))
			b.WriteString("\n")
		}
	}
	return b.String()
}

// taskLines writes the open ledger, naming what can be started now so the round does not
// begin by walking into a blocker.
func taskLines(open, ready []core.Task) string {
	readySet := make(map[string]bool, len(ready))
	for _, t := range ready {
		readySet[t.ID] = true
	}
	var b strings.Builder
	for _, t := range open {
		status := "未开工"
		switch t.Status {
		case core.TaskDoing:
			status = "进行中"
		case core.TaskPending:
			status = "未开工"
		}
		marker := ""
		switch {
		case readySet[t.ID]:
			marker = "  ← 现在可以开工"
		case len(t.BlockedBy) > 0:
			marker = fmt.Sprintf("  （还等 %d 项）", len(t.BlockedBy))
		}
		fmt.Fprintf(&b, "- %s（%s）%s\n", t.Subject, status, marker)
	}
	return b.String()
}

func indent(s, pad string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n")
}

// tail keeps the end of a stream: a test's conclusion is at the bottom, and the judge's
// own buffer already kept both ends of what the command said.
func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

func firstNonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
