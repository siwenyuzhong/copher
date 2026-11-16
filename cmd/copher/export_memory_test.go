package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// The export is the exchange itself: the user's prompts and steers plus the
// assistant's conclusions, in the order they happened. Reasoning, tool calls,
// runtime injections and compaction summaries are the machinery and stay out.
// A file that is already there is a keepsake of an earlier export and is left
// alone.
func TestExportMemoryWritesInputsAndConclusions(t *testing.T) {
	m := appModel(t)
	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	now := time.Now().UTC()
	act.AppendMessage(&core.Message{ID: "m1", Role: core.RoleUser, CreatedAt: now,
		Parts: []*core.Part{{ID: "p1", Type: core.PartText, Text: "第一条输入"}}})
	act.AppendMessage(&core.Message{ID: "m2", Role: core.RoleAssistant, CreatedAt: now,
		Parts: []*core.Part{
			{ID: "p2a", Type: core.PartReasoning, Text: "思考过程不该出现"},
			{ID: "p2b", Type: core.PartText, Text: "第一条结论"},
		}})
	act.AppendMessage(&core.Message{ID: "m3", Role: core.RoleSynthetic, CreatedAt: now,
		Parts: []*core.Part{{ID: "p3", Type: core.PartText, Text: "运行时注入不该出现"}}})
	act.AppendMessage(&core.Message{ID: "m4", Role: core.RoleUser, CreatedAt: now,
		Parts: []*core.Part{
			{ID: "p4", Type: core.PartText, Text: "插话也是输入"},
			{ID: "p5", Type: core.PartFile, Text: "截图.png"},
		}})
	act.AppendMessage(&core.Message{ID: "m5", Role: core.RoleAssistant, CreatedAt: now,
		Parts: []*core.Part{{ID: "p6", Type: core.PartTool, Tool: &core.ToolPart{
			CallID: "c1", Name: "shell", State: "done", Output: "工具输出不该出现",
		}}}})
	act.AppendMessage(&core.Message{ID: "m6", Role: core.RoleCompaction, CreatedAt: now, SummaryOf: 1,
		Parts: []*core.Part{{ID: "p7", Type: core.PartText, Text: "压缩摘要不该出现"}}})
	act.AppendMessage(&core.Message{ID: "m7", Role: core.RoleAssistant, CreatedAt: now,
		Parts: []*core.Part{{ID: "p8", Type: core.PartText, Text: "最终结论"}}})

	m.exportMemory("")
	entries, err := os.ReadDir(m.cwd())
	if err != nil {
		t.Fatal(err)
	}
	var path string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "copher-memory-") && strings.HasSuffix(e.Name(), ".txt") {
			path = filepath.Join(m.cwd(), e.Name())
		}
	}
	if path == "" {
		t.Fatal("no export file was written")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"# Copher 会话导出",
		"第一条输入", "第一条结论", "插话也是输入", "最终结论", "📎 截图.png",
		"[1]", "[2]", "[3]", "[4]", "· 用户", "· 结论",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("export misses %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"思考过程不该出现", "运行时注入不该出现", "工具输出不该出现", "压缩摘要不该出现"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("export leaked %q:\n%s", unwanted, got)
		}
	}
	// The question comes before its answer, not after all of them.
	if strings.Index(got, "第一条输入") > strings.Index(got, "第一条结论") {
		t.Fatalf("export lost the exchange order:\n%s", got)
	}

	// A second export to the same name refuses rather than clobbers.
	before := got
	m.exportMemory(path)
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != before {
		t.Fatal("an existing export was overwritten")
	}
}

func TestExportMemoryExplicitPathAndEmptySession(t *testing.T) {
	m := appModel(t)
	// Nothing said yet: no file, no panic.
	m.exportMemory(filepath.Join(m.cwd(), "empty.txt"))
	if _, err := os.Stat(filepath.Join(m.cwd(), "empty.txt")); !os.IsNotExist(err) {
		t.Fatalf("an empty session wrote a file anyway (err=%v)", err)
	}

	act, err := m.app.Sessions.Get(context.Background(), m.sid)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	act.AppendMessage(&core.Message{ID: "m1", Role: core.RoleUser, CreatedAt: time.Now().UTC(),
		Parts: []*core.Part{{ID: "p1", Type: core.PartText, Text: "写到我指定的地方"}}})
	dest := filepath.Join(m.cwd(), "sub", "dir", "inputs.txt")
	m.exportMemory(dest)
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("explicit path was not written: %v", err)
	}
	if !strings.Contains(string(raw), "写到我指定的地方") {
		t.Fatalf("export misses the input:\n%s", raw)
	}

	// No session on screen is a hint, not a crash.
	m.sid = ""
	m.exportMemory("")
}
