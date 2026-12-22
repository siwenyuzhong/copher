package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// The counts row used to lose its plural "s": it was laid out one cell short of
// the edge, JoinVertical padded it back to the rule's full width, and the final
// crop to width-1 then cut the last glyph. A narrow terminal made it worse —
// the cut landed mid-word and the edge glyph's pending-wrap repaint turned
// "skill" into "skillll". The word must arrive whole through the real frame
// pipeline at every width, ellipsized rather than silently shortened.
func TestTopBarCountsRow(t *testing.T) {
	dir, a := tabApp(t)
	nSkills := 0
	if a.Skills != nil {
		nSkills = len(a.Skills.List())
	}
	for _, width := range []int{120, 80, 60, 40, 30} {
		r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
		r.Update(tea.WindowSizeMsg{Width: width, Height: 40})
		var top string
		for _, row := range strings.Split(ansi.Strip(r.View()), "\n") {
			if strings.Contains(row, "MCP") {
				top = row
				break
			}
		}
		if top == "" {
			t.Fatalf("width %d: frame has no counts row", width)
		}
		if width >= 80 && nSkills != 1 {
			want := fmt.Sprintf("%d skills", nSkills)
			if !strings.Contains(top, want) {
				t.Errorf("width %d: counts row lost the plural %q: %q", width, want, top)
			}
		}
		// A narrow row may ellipsize the counts, but "skill" without its "s"
		// is only honest with a "…".
		if strings.Contains(top, "skill") && !strings.Contains(top, "skills") && !strings.Contains(top, "…") {
			t.Errorf("width %d: counts row shows a bare truncated \"skill\": %q", width, top)
		}
	}
}
