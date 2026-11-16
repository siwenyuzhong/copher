package agent

import (
	"strings"
	"testing"

	"copher/internal/core"
	"copher/internal/tool"
)

// The reviewer is a second model, so its output is only as reliable as the format it
// happens to choose. These are the shapes that have to survive that.

func TestParseVerdictReadsTheLineItLandsOn(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		pass     bool
		stated   bool
		contains string
		absent   string
	}{
		{name: "pass", text: "The change looks fine.\nVERDICT: pass", pass: true, stated: true, contains: "looks fine"},
		{name: "fail", text: "VERDICT: fail\n\n1. nil not checked", pass: false, stated: true, contains: "nil not checked"},
		// A review that weighs both ways has to be read from where it concluded, not
		// from the first option it mentioned.
		{name: "last wins", text: "If the tests cover this, VERDICT: pass would be right.\nBut they do not.\nVERDICT: fail", pass: false, stated: true, contains: "they do not"},
		{name: "case and spacing", text: "  verdict:  FAIL  ", pass: false, stated: true},
		{name: "no verdict", text: "I could not tell what this change does.", stated: false, contains: "could not tell"},
		// A sentence that merely contains the word is not a verdict: the gate must not
		// fire because the reviewer wrote prose.
		{name: "mid sentence", text: "The VERDICT: pass line you asked for is missing from your report.", stated: false},
		{name: "not a verdict word", text: "VERDICT: maybe", stated: false},
		{name: "trailing note kept", text: "missing error handling\nVERDICT: fail\nand the naming is off too", pass: false, stated: true, contains: "naming is off"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pass, findings, stated := parseVerdict(c.text)
			if stated != c.stated {
				t.Fatalf("stated = %v, want %v for %q", stated, c.stated, c.text)
			}
			if c.stated && pass != c.pass {
				t.Fatalf("pass = %v, want %v", pass, c.pass)
			}
			if c.contains != "" && !strings.Contains(findings, c.contains) {
				t.Fatalf("findings %q lost %q", findings, c.contains)
			}
			if c.absent != "" && strings.Contains(findings, c.absent) {
				t.Fatalf("findings %q still carries the verdict line", findings)
			}
		})
	}
}

func TestParseVerdictDropsItsOwnLine(t *testing.T) {
	_, findings, _ := parseVerdict("The parser ignores the trailing newline.\nVERDICT: fail")
	if strings.Contains(findings, "VERDICT") {
		t.Fatalf("the verdict marker was handed to the author as a finding: %q", findings)
	}
}

func TestTouchedPathsNamesWhatTheTurnWrote(t *testing.T) {
	tools := tool.Catalog(nil).List(nil, nil)
	byName := map[string]tool.Tool{}
	for _, tl := range tools {
		byName[tl.Name()] = tl
	}
	calls := []*core.Part{
		callPart("read", map[string]any{"path": "seen.go"}),
		callPart("write", map[string]any{"path": "a.go"}),
		callPart("edit", map[string]any{"to": "b.go"}),
		callPart("write", map[string]any{"path": "a.go"}),
		callPart("patch", map[string]any{"patch": "--- a\n+++ b"}),
	}
	got := touchedPaths(calls, byName)
	joined := strings.Join(got, ",")
	for _, want := range []string{"a.go", "b.go", "patch"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("touched paths %v lost %q", got, want)
		}
	}
	if strings.Contains(joined, "seen.go") {
		t.Fatalf("a read was reported as a change: %v", got)
	}
	if n := strings.Count(joined, "a.go"); n != 1 {
		t.Fatalf("a file written twice was listed %d times: %v", n, got)
	}
}

func TestReviewBriefTellsTheReviewerWhatItIsLookingAt(t *testing.T) {
	brief := reviewBrief("add the parser", []string{"parser.go", "parser_test.go"}, false, "I added the parser.", "")
	for _, want := range []string{"add the parser", "parser.go", "parser_test.go", "I added the parser", "ran no test"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief is missing %q:\n%s", want, brief)
		}
	}
	// The difference between "checked and passed" and "nothing was run" is the first
	// thing a reviewer needs to know.
	ran := reviewBrief("add the parser", nil, true, "done", "")
	if !strings.Contains(ran, "ran a test") {
		t.Fatalf("brief hid that a check ran:\n%s", ran)
	}
	if !strings.Contains(ran, "inspect the working tree") {
		t.Fatalf("an unnamed change left the reviewer with nothing to read:\n%s", ran)
	}
	// A real model was observed finishing a review without the verdict line, which
	// costs the gate its ability to tell a passing review from a broken one. The
	// end of the brief is the last thing before the answer, so the format lives there.
	if tail := ran[strings.LastIndex(ran, "\n")+1:]; !strings.Contains(tail, "VERDICT:") {
		t.Fatalf("the brief does not repeat the verdict format where it can be missed least:\n%s", ran)
	}
}

func TestClipBoundsAndSaysSo(t *testing.T) {
	long := strings.Repeat("line\n", 500)
	got := clipText(long, 120)
	if len(got) > 200 {
		t.Fatalf("clip did not bound the block: %d characters", len(got))
	}
	if !strings.Contains(got, "cut at") {
		t.Fatalf("a clipped block has to admit it was clipped: %q", got)
	}
	if short := clipText("short", 120); short != "short" {
		t.Fatalf("short text was altered: %q", short)
	}
}

func TestAppendUniqueKeepsOrder(t *testing.T) {
	got := appendUnique([]string{"b", "a"}, []string{"a", "c"})
	if strings.Join(got, ",") != "b,a,c" {
		t.Fatalf("got %v", got)
	}
}
