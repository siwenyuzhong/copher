package agent

import (
	"strings"
	"testing"

	"copher/internal/config"
)

// The sentence a session is told about its children's delegating has to come from the
// budget it actually has: at the limit the subagent tool is removed from a child, and
// one level of headroom is a child that can in fact call it.
func TestNestingNoteFollowsTheBudget(t *testing.T) {
	cases := []struct {
		depth  int
		levels int // subagentDepth as configured
		want   string
	}{
		{depth: 0, levels: 0, want: "cannot spawn further"},
		{depth: 1, levels: 1, want: "cannot spawn further"},
		{depth: 0, levels: 2, want: "1 more level"},
		{depth: 1, levels: 3, want: "1 more level"},
		{depth: 0, levels: 3, want: "2 more level"},
		{depth: 0, levels: -1, want: "without a limit"},
	}
	for _, c := range cases {
		ag := config.Agent{SubagentDepth: c.levels}
		got := nestingNote(ag, c.depth)
		if !strings.Contains(got, c.want) {
			t.Errorf("depth %d with subagentDepth %d said %q, want it to mention %q",
				c.depth, c.levels, got, c.want)
		}
	}
}
