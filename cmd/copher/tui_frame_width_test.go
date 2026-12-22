package main

import (
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// No row of the assembled frame may fill the terminal's last column. A full-width
// row trips the console's auto-wrap: Windows conhost wraps the cursor the instant
// the last column is written (there is no deferred/pending wrap), so the renderer's
// following newline skips a row, the frame tears, and the composer's placeholder
// ghosts as a second "Ask anything..." row stacked under the first. lipgloss's
// JoinVertical pads every row to the widest one, which silently undoes the width-1
// the chrome aims for — so the invariant is pinned on the final, joined frame.
func TestFrameNeverFillsTheLastColumn(t *testing.T) {
	for _, width := range []int{120, 80, 50} {
		dir, a := tabApp(t)
		r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
		r.Update(tea.WindowSizeMsg{Width: width, Height: 40})
		frame := r.View()
		for i, row := range strings.Split(frame, "\n") {
			if w := lipgloss.Width(row); w >= width {
				t.Fatalf("width %d: row %d fills the terminal (%d cells): %q",
					width, i, w, ansi.Strip(row))
			}
		}
		// The fix must not cost the placeholder its single appearance.
		if n := strings.Count(ansi.Strip(frame), "Ask anything"); n != 1 {
			t.Fatalf("width %d: placeholder appears %d times, want 1", width, n)
		}
	}
}
