package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// A switched-in session whose history is short leaves the transcript's
// viewport mostly empty, and pressing in that emptiness used to start
// nothing: contentLineAt only accepts rows that hold content, so the drag
// could not begin and the chat text could not be selected or copied. The
// start now clamps to the last content row while the pointer stays inside
// the viewport, and the composer below it still claims the press.
func TestDragAfterSessionSwitch(t *testing.T) {
	taken := captureClipboard(t)
	m := overlayModel(t)
	m.openSessionPicker()
	var target string
	for i, it := range m.picker.items {
		if it.value != m.sid {
			target = it.value
			m.picker.sel = i
			break
		}
	}
	if target == "" {
		t.Fatal("no other session to switch to")
	}
	m.update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.picker != nil {
		t.Fatal("the picker did not close on Enter")
	}
	if m.sid != target {
		t.Fatalf("Enter did not switch the session: %s vs %s", m.sid, target)
	}
	m.messages = []tb{{body: "text of the switched session"}, {body: "second line"}}
	m.viewport.Height = 40
	m.render()
	// Rows 4..43 are the viewport's; row 12 is empty space below two lines.
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 0, Y: 12})
	if !m.selActive {
		t.Fatalf("a press under the content started no drag (lines=%d)", len(m.plainLines))
	}
	if m.selStart != len(m.plainLines)-1 {
		t.Fatalf("the drag did not clamp to the last content row: %d", m.selStart)
	}
	m.update(tea.MouseMsg{Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft, X: 40, Y: 4})
	m.update(tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 40, Y: 4})
	got := taken()
	if !strings.Contains(got, "text of the switched session") || !strings.Contains(got, "second line") {
		t.Fatalf("the drag copied the wrong thing: %q", got)
	}
	// Below the viewport — the composer — a press is an edit, not a drag.
	m.update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 2, Y: 44})
	if m.selActive {
		t.Fatal("a press on the composer started a selection")
	}
}
