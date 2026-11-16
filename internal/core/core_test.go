package core

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Every summary in this program is measured in bytes and every one of them can be
// Chinese, so a cut at exactly n would routinely split a character in half and put a
// replacement rune where a title used to be.
func TestClipBytesNeverSplitsACharacter(t *testing.T) {
	text := strings.Repeat("a", 299) + "語末"
	if len(text) != 305 {
		t.Fatalf("test input is %d bytes, the assertion below is about byte counts", len(text))
	}
	got := ClipBytes(text, 300)
	if !utf8.ValidString(got) {
		t.Fatalf("cut at 300 produced invalid UTF-8: %q", got)
	}
	if got != strings.Repeat("a", 299) {
		t.Fatalf("ClipBytes = %q, want the whole character dropped", got)
	}
	// A boundary that lands between characters is not shortened any further, and a
	// string within the limit is returned untouched.
	if ClipBytes("abcd", 4) != "abcd" || ClipBytes("abcd", 0) != "abcd" {
		t.Fatal("ClipBytes must not touch a string that already fits")
	}
	if ClipBytes("語語", 1) != "" {
		t.Fatal("a limit inside the first character must give up on that character")
	}
	if ClipBytes("", 10) != "" {
		t.Fatal("empty in, empty out")
	}
}

// The mode cycle is what Shift+Tab walks and what a schema lists: a mode added to
// the constants but not to Modes would be unreachable, and one in Modes that
// ModeValid rejects would be a validation hole.
func TestModesAreListedAndValidatedTogether(t *testing.T) {
	want := []string{ModeDefault, ModeAccept, ModePlan, ModeBypass}
	if len(Modes) != len(want) {
		t.Fatalf("Modes = %v, want %v", Modes, want)
	}
	for i, m := range want {
		if Modes[i] != m {
			t.Fatalf("Modes[%d] = %q, want %q: the Shift+Tab cycle order is load-bearing", i, Modes[i], m)
		}
		if !ModeValid(m) {
			t.Fatalf("ModeValid(%q) = false for a listed mode", m)
		}
	}
	// A persisted session from before modes existed has no field at all, and that
	// reads as default rather than as an invalid mode.
	if !ModeValid("") {
		t.Fatal("the empty mode must count as default")
	}
	for _, bad := range []string{"Default", "plan ", "yolo", "bypass", "PASS"} {
		if ModeValid(bad) {
			t.Fatalf("ModeValid(%q) = true", bad)
		}
	}
}

func TestTaskValidAcceptsOnlyListedStates(t *testing.T) {
	for _, s := range TaskStatuses {
		if !TaskValid(s) {
			t.Fatalf("TaskValid(%q) = false for a listed state", s)
		}
	}
	for _, bad := range []string{"", "doing", "DONE", "in progress", "cancelled"} {
		if TaskValid(bad) {
			t.Fatalf("TaskValid(%q) = true", bad)
		}
	}
}

// Clone is what lets a caller build a reply while readers walk the same message, so
// it has to be deep: a shared Parts slice, Part or ToolPart would be a data race with
// a green test suite behind it.
func TestMessageCloneIsDeep(t *testing.T) {
	msg := &Message{
		ID:   "msg_1",
		Role: RoleAssistant,
		Parts: []*Part{
			{ID: "p0", Type: PartText, Text: "half a sentence"},
			nil,
			{ID: "p1", Type: PartTool, State: StateRunning, Tool: &ToolPart{
				CallID: "call_1",
				Name:   "edit",
				Input:  map[string]any{"path": "a.go"},
			}},
		},
	}
	cp := msg.Clone()
	if cp == msg {
		t.Fatal("Clone returned the same message")
	}
	cp.Parts[0].Text = "rewritten"
	cp.Parts[2].State = StateError
	cp.Parts[2].Tool.Output = "done"
	cp.Parts[2].Tool.Input["path"] = "b.go"
	cp.Parts[2].Tool.Input["extra"] = 1

	if got := msg.Parts[0].Text; got != "half a sentence" {
		t.Fatalf("cloning shared the Part: original text is now %q", got)
	}
	if msg.Parts[2].State != StateRunning {
		t.Fatalf("cloning shared the Part: original state is now %q", msg.Parts[2].State)
	}
	if msg.Parts[2].Tool.Output != "" {
		t.Fatalf("cloning shared the ToolPart: original output is now %q", msg.Parts[2].Tool.Output)
	}
	if got := msg.Parts[2].Tool.Input["path"]; got != "a.go" {
		t.Fatalf("cloning shared the input map: original path is now %v", got)
	}
	if _, ok := msg.Parts[2].Tool.Input["extra"]; ok {
		t.Fatal("cloning shared the input map: the clone added a key the original sees")
	}
	// A nil part is a slot a streamer has not filled yet. Dropping it would shift
	// every later index, so the clone has to keep it.
	if cp.Parts[1] != nil {
		t.Fatal("Clone filled a nil part slot")
	}
	if (*Message)(nil).Clone() != nil {
		t.Fatal("cloning nil must be nil, not a panic")
	}
}

func TestMessageTextJoinsOnlyTextParts(t *testing.T) {
	m := &Message{Parts: []*Part{
		{Type: PartReasoning, Text: "private thinking"},
		{Type: PartText, Text: "one "},
		{Type: PartTool, Tool: &ToolPart{Output: "tool output"}},
		{Type: PartText, Text: "two"},
		nil,
	}}
	if got := m.Text(); got != "one two" {
		t.Fatalf("Text() = %q, want %q", got, "one two")
	}
	if (*Message)(nil).Text() != "" {
		t.Fatal("Text on nil must be empty, not a panic")
	}
}
