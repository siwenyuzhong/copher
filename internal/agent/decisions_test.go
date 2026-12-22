package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

func TestExtractDecisions(t *testing.T) {
	full := "OBJECTIVE\n优化上下文\nPLAN & STATUS\n1/2 done\nDONE\n定位根因\n" +
		"DECISIONS\n- 选择文件式日志，因为要按需加载\n- 压缩时提取段落落盘\n" +
		"IN FLIGHT\nnone\nNEXT\n跑测试\n"
	got := extractDecisions(full)
	if !strings.Contains(got, "选择文件式日志") || !strings.Contains(got, "压缩时提取段落落盘") {
		t.Fatalf("decisions not extracted:\n%s", got)
	}
	if strings.Contains(got, "跑测试") || strings.Contains(got, "IN FLIGHT") {
		t.Fatalf("extraction bled into the next section:\n%s", got)
	}

	cases := []struct{ name, summary, want string }{
		{"markdown heading", "## DECISIONS\n- 甲\n## NEXT\n乙", "甲"},
		{"bold heading", "**DECISIONS**\n- 甲\n**NEXT**\n乙", "甲"},
		{"inline heading", "DECISIONS — 选了X\nNEXT\n乙", "选了X"},
		{"lowercase heading", "Decisions\n- 甲\n", "甲"},
		{"none section", "DECISIONS\nnone\nNEXT\n乙", ""},
		{"empty section", "DECISIONS\n\nNEXT\n乙", ""},
		{"no heading", "OBJECTIVE\n甲\nDONE\n乙", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := extractDecisions(c.summary)
			if c.want == "" {
				if got != "" {
					t.Fatalf("want nothing, got %q", got)
				}
				return
			}
			if !strings.Contains(got, c.want) {
				t.Fatalf("want %q in %q", c.want, got)
			}
		})
	}
}

func TestAppendDecisionLogDedupAndCreate(t *testing.T) {
	dir := t.TempDir()
	block := "- 选择B因为A更简单\n- 另一个决定"
	if err := appendDecisionLog(dir, block); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".copher", "decisions.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the .copher log was not created: %v", err)
	}
	if n := strings.Count(string(data), "\n- "); n != 2 {
		t.Fatalf("want 2 entries, got %d:\n%s", n, data)
	}
	// The same fold again must not pile up duplicates.
	if err := appendDecisionLog(dir, block); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if n := strings.Count(string(data), "\n- "); n != 2 {
		t.Fatalf("dedup failed, want 2 entries, got %d:\n%s", n, data)
	}
	// A genuinely new decision is appended; a repeat of an old one is not.
	if err := appendDecisionLog(dir, "- 选择B因为A更简单\n- 新决定"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if n := strings.Count(string(data), "\n- "); n != 3 {
		t.Fatalf("want 3 entries after a new decision, got %d:\n%s", n, data)
	}
	if !strings.Contains(string(data), "新决定") {
		t.Fatalf("the new decision is missing:\n%s", data)
	}
}

func TestAppendDecisionLogCap(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	for i := 0; i < decisionLogCap+100; i++ {
		fmt.Fprintf(&b, "- 决定 %d\n", i)
	}
	if err := appendDecisionLog(dir, b.String()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, ".copher", "decisions.md"))
	if n := strings.Count(string(data), "\n- "); n != decisionLogCap {
		t.Fatalf("want the log capped at %d, got %d", decisionLogCap, n)
	}
	// The most recent decisions are the ones kept.
	if !strings.Contains(string(data), fmt.Sprintf("决定 %d", decisionLogCap+99)) {
		t.Fatal("the cap dropped the newest decisions instead of the oldest")
	}
}

func TestDecisionLogPointer(t *testing.T) {
	dir := t.TempDir()
	if decisionLogPointer(dir) != "" {
		t.Fatal("a project with no log must pay nothing")
	}
	var b strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&b, "- 决定 %d\n", i)
	}
	if err := appendDecisionLog(dir, b.String()); err != nil {
		t.Fatal(err)
	}
	ptr := decisionLogPointer(dir)
	for _, want := range []string{"<decision_log>", ".copher/decisions.md", "(20 decisions)", "read tool", "决定 19"} {
		if !strings.Contains(ptr, want) {
			t.Errorf("pointer missing %q:\n%s", want, ptr)
		}
	}
	// Progressive disclosure: the index is capped, the full rationale is not here.
	if n := strings.Count(ptr, "\n- "); n != 12 {
		t.Errorf("the resident index must cap at 12 titles, got %d:\n%s", n, ptr)
	}
	if strings.Contains(ptr, "决定 0\n") {
		t.Errorf("the oldest titles must fall out of the resident index:\n%s", ptr)
	}
}

// The pointer is resident only for an agent that can actually open the file: a
// primary agent holding read sees it, an internal prompt or an agent without read
// does not — naming a tool the agent lacks is an instruction it can only ignore.
func TestSystemPromptCarriesDecisionPointer(t *testing.T) {
	e, h := anchorEngine(t, nil)
	if err := appendDecisionLog(h.workdir, "- 选择文件式日志"); err != nil {
		t.Fatal(err)
	}
	withRead := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"read"}}, "")
	if !strings.Contains(withRead, "<decision_log>") {
		t.Errorf("a primary agent with read must see the decision index:\n%s", withRead)
	}
	internal := e.systemPrompt(h, config.Agent{Mode: "internal", Tools: []string{"read"}}, "")
	if strings.Contains(internal, "<decision_log>") {
		t.Errorf("an internal prompt carries the decision index:\n%s", internal)
	}
	noRead := e.systemPrompt(h, config.Agent{Mode: "primary", Tools: []string{"todo"}}, "")
	if strings.Contains(noRead, "<decision_log>") {
		t.Errorf("an agent without read must not be told to read the log:\n%s", noRead)
	}
}
