package memory

import (
	"strings"
	"testing"
)

func TestExpandSynonyms(t *testing.T) {
	got := expandSynonyms([]string{"deploy", "unknownword"})
	joined := " " + strings.Join(got, " ") + " "
	for _, want := range []string{"deploy", "release", "部署", "发布", "unknownword"} {
		if !strings.Contains(joined, " "+want+" ") {
			t.Fatalf("expandSynonyms(deploy) = %v, missing %q", got, want)
		}
	}
}

func TestSearchSynonymParaphrase(t *testing.T) {
	notes := []Memory{
		note("mem_1", "发布流程要用 release 脚本", KindDecision),
		note("mem_2", "unrelated note about caching", KindFact),
	}
	// "部署" is not literally in the note, but is a synonym of 发布/release.
	got := Search(notes, "部署", 0)
	if len(got) != 1 || got[0].ID != "mem_1" {
		t.Fatalf("synonym search = %#v, want mem_1", got)
	}
}

func TestDetectConflicts(t *testing.T) {
	notes := []Memory{
		note("mem_1", "enable the race detector in tests", KindDecision),
		note("mem_2", "disable the race detector in tests", KindDecision),
		note("mem_3", "tests run on CI", KindFact),
	}
	pairs := DetectConflicts(notes, 5)
	if len(pairs) != 1 || pairs[0].a.ID != "mem_1" || pairs[0].b.ID != "mem_2" {
		t.Fatalf("DetectConflicts = %#v, want the enable/disable pair", pairs)
	}
	// Chinese polarity pair.
	cn := []Memory{
		note("mem_1", "上传功能已启用", KindFact),
		note("mem_2", "上传功能已关闭", KindFact),
	}
	if pairs := DetectConflicts(cn, 5); len(pairs) != 1 {
		t.Fatalf("Chinese DetectConflicts = %#v, want 1 pair", pairs)
	}
}

func TestRenderTokenBudgetCountsCJK(t *testing.T) {
	// One CJK char costs ~1 token = 4 units. A 20-token budget (80 units) fits
	// the 12-char header-warning portion but must not admit a 40-char CJK note.
	notes := []Memory{note("mem_1", strings.Repeat("中", 40), KindFact)}
	block := Render(notes, 20)
	if !strings.Contains(block, "omitted") {
		t.Fatalf("CJK note should exceed a 20-token budget, got %q", block)
	}
	// The old byte/4 heuristic would have admitted it; make sure we do not.
	if strings.Count(block, "中") > 0 {
		t.Fatalf("CJK note leaked past token budget: %q", block)
	}
}

func TestRenderConflictsWarning(t *testing.T) {
	notes := []Memory{
		note("mem_1", "enable the cache layer", KindDecision),
		note("mem_2", "disable the cache layer", KindDecision),
	}
	block := Render(notes, 1200)
	if !strings.Contains(block, "<memory_conflicts>") {
		t.Fatalf("conflict warning missing from %q", block)
	}
}
