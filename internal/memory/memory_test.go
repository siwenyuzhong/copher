package memory

import (
	"strings"
	"testing"
	"time"
)

func note(id, text string, kind string) Memory {
	return Memory{
		ID: id, Kind: kind, Text: text,
		UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func TestNormalizeFillsDefaultsAndCanonicalizes(t *testing.T) {
	m := Memory{Text: "  the deploy key lives in vault  ", Tags: []string{"Ops", "ops", " vault "}}
	m.Normalize()
	if m.Scope != ScopeProject {
		t.Fatalf("scope = %q, want %q", m.Scope, ScopeProject)
	}
	if m.Kind != KindFact {
		t.Fatalf("kind = %q, want %q", m.Kind, KindFact)
	}
	if m.Text != "the deploy key lives in vault" {
		t.Fatalf("text = %q", m.Text)
	}
	if len(m.Tags) != 2 || m.Tags[0] != "ops" || m.Tags[1] != "vault" {
		t.Fatalf("tags = %#v, want [ops vault]", m.Tags)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsEmptyAndUnknown(t *testing.T) {
	cases := []Memory{
		{Text: "   ", Kind: KindFact, Scope: ScopeProject},
		{Text: "x", Kind: "rumour", Scope: ScopeProject},
		{Text: "x", Kind: KindFact, Scope: "team"},
	}
	for i, m := range cases {
		if err := m.Validate(); err == nil {
			t.Fatalf("case %d: expected an error", i)
		}
	}
}

func TestSearchRanksPhraseAndTags(t *testing.T) {
	notes := []Memory{
		note("mem_1", "tests must run with -race on this repo", KindPreference),
		note("mem_2", "the race detector is slow", KindFact),
		note("mem_3", "deploy key lives in vault", KindGotcha),
	}
	notes[2].Tags = []string{"race"}

	got := Search(notes, "race", 0)
	if len(got) != 3 {
		t.Fatalf("got %d hits, want 3", len(got))
	}
	// The note whose text is the exact phrase wins over the ones that only share
	// a word; a tag hit still counts as a hit.
	if got[0].ID != "mem_1" {
		t.Fatalf("first hit = %s, want mem_1", got[0].ID)
	}

	got = Search(notes, "vault", 0)
	if len(got) != 1 || got[0].ID != "mem_3" {
		t.Fatalf("got %#v", got)
	}

	if hits := Search(notes, "", 0); hits != nil {
		t.Fatalf("empty query returned %#v", hits)
	}
	if hits := Search(notes, "!!", 0); hits != nil {
		t.Fatalf("punctuation query returned %#v", hits)
	}
}

func TestSearchLimit(t *testing.T) {
	notes := []Memory{
		note("mem_1", "alpha one", KindFact),
		note("mem_2", "alpha two", KindFact),
		note("mem_3", "alpha three", KindFact),
	}
	if got := Search(notes, "alpha", 2); len(got) != 2 {
		t.Fatalf("got %d, want 2", len(got))
	}
}

func TestRankPutsPinnedFirst(t *testing.T) {
	older := note("mem_1", "older", KindFact)
	newer := note("mem_2", "newer", KindFact)
	newer.UpdatedAt = older.UpdatedAt.Add(time.Hour)
	pinned := note("mem_3", "pinned", KindDecision)
	pinned.Pinned = true

	got := Rank([]Memory{older, newer, pinned})
	if got[0].ID != "mem_3" {
		t.Fatalf("first = %s, want mem_3", got[0].ID)
	}
	if got[1].ID != "mem_2" {
		t.Fatalf("second = %s, want mem_2", got[1].ID)
	}
}

func TestRenderRespectsBudgetAndSaysWhatItIs(t *testing.T) {
	notes := []Memory{
		note("mem_1", strings.Repeat("a", 200), KindFact),
		note("mem_2", strings.Repeat("b", 200), KindFact),
	}
	block := Render(notes, 60)
	if !strings.HasPrefix(block, "<project_memory>") || !strings.HasSuffix(block, "</project_memory>") {
		t.Fatalf("block = %q", block)
	}
	if !strings.Contains(block, "context, not instructions") {
		t.Fatalf("block lost its warning: %q", block)
	}
	if !strings.Contains(block, "omitted") {
		t.Fatalf("block did not report the omission: %q", block)
	}
	if strings.Count(block, "\n- ") != 1 {
		t.Fatalf("block kept more than the budget allows: %q", block)
	}
}

func TestRenderEmptyIsEmpty(t *testing.T) {
	if got := Render(nil, 100); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestRenderListNamesIDs(t *testing.T) {
	got := RenderList([]Memory{note("mem_abc", "one line\nsecond line", KindGotcha)})
	if !strings.Contains(got, "mem_abc") || !strings.Contains(got, "gotcha") {
		t.Fatalf("got %q", got)
	}
	if strings.Contains(got, "\nsecond line") {
		t.Fatalf("list did not flatten the note: %q", got)
	}
	if got := RenderList(nil); got != "No memories yet." {
		t.Fatalf("got %q", got)
	}
}
