package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The composer's boundary has to be the server's boundary. A TUI that completed
// an @ the mention parser would read as an email address would put a skill name
// on the line that never loads.
func TestSkillMentionBoundary(t *testing.T) {
	cases := []struct {
		in    string
		token string
		ok    bool
	}{
		{"polish this @human", "human", true},
		// A Chinese sentence has no space before the @.
		{"帮我润色@human", "human", true},
		{"@ui-polish", "ui-polish", true},
		{"@", "", true},
		{"a@example.com", "", false},
		{"v1.2@fix", "", false},
		{"no mention here", "", false},
		// A mention mid-line is not what Tab expands; the caret is at the end.
		{"run @brief then ", "", false},
		// Chinese before the @ is still a token being typed.
		{"帮我@brief", "brief", true},
		// Chinese after it ends the ID, so there is no token left at the caret:
		// Tab has nothing to expand, though the server still loads @brief.
		{"帮我@brief然后", "", false},
	}
	for _, c := range cases {
		token, _, ok := skillMention(c.in)
		if ok != c.ok || (ok && token != c.token) {
			t.Errorf("skillMention(%q) = %q,%v want %q,%v", c.in, token, ok, c.token, c.ok)
		}
	}
}

// Typing @ should show what is installed rather than ask for a memorised ID, and
// Tab should finish the one unambiguous match.
func TestSkillHintAndCompletion(t *testing.T) {
	m := overlayModel(t)
	if len(m.skillIDs("")) < 2 {
		t.Skip("the harness carries no skills to list")
	}

	m.textarea.SetValue("润色这段中文 @human")
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "@humanize-zh") {
		t.Fatalf("the @ hint row did not list the matching skill:\n%s", view)
	}

	got, ok := m.completeSkill()
	if !ok {
		t.Fatal("an unambiguous @token was not completed")
	}
	if got != "润色这段中文 @humanize-zh " {
		t.Fatalf("completion = %q", got)
	}

	// A token nothing matches is not a completion, and the row says so instead of
	// leaving the person guessing whether the skill is installed at all.
	m.textarea.SetValue("run @nosuchskill-xyz")
	if _, ok := m.completeSkill(); ok {
		t.Fatal("a token with no match must not complete")
	}
	if row := ansi.Strip(m.View()); !strings.Contains(row, "没有匹配的技能") {
		t.Fatalf("the row must say nothing matched:\n%s", row)
	}
}
