package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/core"
	"copher/internal/session"
)

// The hint-row tally is derived, not bookkept: the same messages must produce
// the same buckets no matter how often the session reloads, and the paths
// that do not exist in the arguments must not count.
func TestRebuildFileStatsDedupesByPath(t *testing.T) {
	toolMsg := &core.Message{Role: core.RoleAssistant, Parts: []*core.Part{
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "read", Input: map[string]any{"path": "a.go"}}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "read", Input: map[string]any{"path": "a.go"}}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "list_dir", Input: map[string]any{"path": "cmd"}}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "edit", RawInput: `{"path":"b.go","old_string":"x","new_string":"y"}`}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "move_file", Input: map[string]any{"path": "c.go", "to": "d.go"}}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "delete_file", Input: map[string]any{"path": "e.go"}}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "read_many", Input: map[string]any{"paths": []any{"f.go", 7, ""}}}},
		{Type: core.PartText, Text: "not a tool call"},
	}}
	m := &fullModel{}
	m.rebuildFileStats([]*core.Message{
		{Role: core.RoleUser, Parts: []*core.Part{{Type: core.PartText, Text: "hi"}}},
		toolMsg,
	})
	if got := len(m.fileReadSet); got != 3 {
		t.Errorf("read = %d (%v), want 3 (a.go, cmd, f.go)", got, m.fileReadSet)
	}
	if got := len(m.fileEditSet); got != 3 {
		t.Errorf("edit = %d (%v), want 3 (b.go, c.go, d.go)", got, m.fileEditSet)
	}
	if got := len(m.fileDelSet); got != 1 {
		t.Errorf("del = %d (%v), want 1 (e.go)", got, m.fileDelSet)
	}
	// The hint row shows the git idiom, not the buckets: the edit's one-for-one
	// line swap and the delete's one line estimate.
	if m.fileAdd != 1 || m.fileDel != 2 {
		t.Errorf("lines = +%d -%d, want +1 -2 (edit swapped one line, delete estimated one)", m.fileAdd, m.fileDel)
	}
	piece := m.fileStatsPiece()
	for _, want := range []string{"+1", "-2"} {
		if !strings.Contains(piece, want) {
			t.Errorf("tally piece %q lacks %q", piece, want)
		}
	}

	// A session that has touched nothing shows nothing at all.
	fresh := &fullModel{}
	fresh.rebuildFileStats(nil)
	if fresh.fileStatsPiece() != "" {
		t.Errorf("empty session should render no piece, got %q", fresh.fileStatsPiece())
	}
}

// The estimate follows the calls' own text: a write counts its content as added
// lines, a multi_edit counts every one of its edits, and a piece with only
// deletions still renders — an all-red change is a change.
func TestTallyLineChangesFollowsTheCalls(t *testing.T) {
	msg := &core.Message{Role: core.RoleAssistant, Parts: []*core.Part{
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "write", Input: map[string]any{
			"path": "new.go", "content": "a\nb\nc"}}},
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "multi_edit", RawInput: `{"path":"m.go","edits":[` +
			`{"oldString":"x\ny","newString":"x2"},{"oldString":"z","newString":"z1\nz2"}]}`}},
	}}
	add, del := tallyLineChanges(msg)
	if add != 3+3 || del != 2+1 {
		t.Errorf("lines = +%d -%d, want +6 -3 (write 3, edits 3/2 and 2/1)", add, del)
	}

	// A read-only session estimates nothing.
	reads := &core.Message{Role: core.RoleAssistant, Parts: []*core.Part{
		{Type: core.PartTool, Tool: &core.ToolPart{Name: "read", Input: map[string]any{"path": "a.go"}}},
	}}
	if add, del = tallyLineChanges(reads); add != 0 || del != 0 {
		t.Errorf("reads changed lines: +%d -%d", add, del)
	}

	m := &fullModel{}
	m.rebuildFileStats([]*core.Message{{
		Role: core.RoleAssistant,
		Parts: []*core.Part{{Type: core.PartTool, Tool: &core.ToolPart{
			Name: "delete_file", Input: map[string]any{"path": "gone.go"}}}},
	}})
	if m.fileAdd != 0 || m.fileDel != 1 {
		t.Errorf("delete = +%d -%d, want +0 -1", m.fileAdd, m.fileDel)
	}
	piece := m.fileStatsPiece()
	if !strings.Contains(piece, "-1") || strings.Contains(piece, "+") {
		t.Errorf("a deletion-only tally must still render red-only: %q", piece)
	}
}

// The two pieces that used to end the footer — the workspace and the tally — are
// what a narrow terminal cut off first, because the footer is the dense row. On
// the hint row they have room, and there the order of giving up is the path and
// then the counts: a person knows which project they opened, and the counts are
// what a "did it touch anything" glance is after.
func TestHintRowCarriesWorkspaceAndTally(t *testing.T) {
	m := overlayModel(t)
	m.busy = true
	m.turnStart = time.Now().Add(-12 * time.Second)
	m.fileReadSet = map[string]struct{}{"a.go": {}, "b.go": {}, "c.go": {}}
	m.fileEditSet = map[string]struct{}{"a.go": {}}
	m.fileAdd, m.fileDel = 3, 1
	wd := displayPath(m.cwd())
	if wd == "" {
		t.Skip("no workspace to look for")
	}

	// Room for everything: the hint, then the directory, then the counts, in
	// that order, and the footer has given both up.
	m.width = 200
	hint := ansi.Strip(m.liveHints())
	iPath := strings.Index(hint, wd)
	iTally := strings.Index(hint, "+3")
	if iPath < 0 || iTally < 0 {
		t.Fatalf("wide hint row lost a piece: %q", hint)
	}
	if iTally < iPath {
		t.Fatalf("the tally sits before the workspace: %q", hint)
	}
	if !strings.Contains(hint, "Esc 中断") {
		t.Fatalf("the affordance vanished behind the tail: %q", hint)
	}
	foot := ansi.Strip(m.footerLine())
	if strings.Contains(foot, wd) || strings.Contains(foot, "+3") {
		t.Fatalf("the footer still carries the moved pieces: %q", foot)
	}

	// The busy row's own text, needed twice below to size the row around it.
	const busyHint = "Esc 中断 · 点击或 ⌃O 折叠/展开思考"

	// Exactly the width the hint and the counts need: the directory is what goes,
	// and it goes before the counts do.
	m.width = lipgloss.Width(busyHint) + lipgloss.Width(dimStyle.Render(" · ")) +
		lipgloss.Width(m.fileStatsPiece()) + 1
	hint = ansi.Strip(m.liveHints())
	if strings.Contains(hint, wd) {
		t.Fatalf("the workspace survived where it does not fit: %q", hint)
	}
	if !strings.Contains(hint, "+3") || !strings.Contains(hint, "-1") {
		t.Fatalf("the tally went before the workspace: %q", hint)
	}

	// Room for nothing but the hint: both pieces go and the hint is untouched —
	// it is why the row exists at all.
	m.width = lipgloss.Width(busyHint) + 1
	if got := ansi.Strip(m.liveHints()); got != busyHint {
		t.Fatalf("the hint row negotiated away its own text: %q", got)
	}

	// An idle screen with no affordance still says where it is.
	m.busy = false
	m.width = 200
	if got := ansi.Strip(m.liveHints()); !strings.Contains(got, wd) {
		t.Fatalf("the idle row is silent about the workspace: %q", got)
	}
}

// The parent's own messages are only half the tally: what a delegated child
// read lives in the child's messages, never in the parent's, so a turn spent
// in subagents used to report the handful of files the parent touched itself.
// The tree walk answers from the record, which still holds a child that has
// been evicted from the live registry.
func TestTallyFileTreeIncludesDelegatedChildren(t *testing.T) {
	m := appModel(t)
	ctx := context.Background()

	parentTool := &core.Message{
		ID: "msg_parent", SessionID: m.sid, Role: core.RoleAssistant,
		Parts: []*core.Part{{Type: core.PartTool, Tool: &core.ToolPart{
			Name: "read", Input: map[string]any{"path": "parent.go"}}}},
	}
	toolMsg := func(sid, id string, parts ...*core.Part) *core.Message {
		return &core.Message{ID: id, SessionID: sid, Role: core.RoleAssistant, Parts: parts}
	}
	toolPart := func(name string, in map[string]any) *core.Part {
		return &core.Part{Type: core.PartTool, Tool: &core.ToolPart{Name: name, Input: in}}
	}

	kid := ""
	for _, c := range []struct {
		title  string
		nested bool
		file   string
	}{
		{title: "subagent: explore", file: "child.go"},
		{title: "subagent: grandchild", nested: true, file: "grandchild.go"},
	} {
		parent := m.sid
		if c.nested {
			parent = kid
		}
		meta, err := m.app.Sessions.Create(ctx, session.CreateInput{
			Title: c.title, Agent: "explore", Location: m.app.Cfg.Workdir, ParentID: parent,
		})
		if err != nil {
			t.Fatal(err)
		}
		kid = meta.ID
		act, err := m.app.Sessions.Get(ctx, meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		act.Save(core.EvMessageUpdated, toolMsg(meta.ID, "msg_"+meta.ID,
			// The child reads the parent's file too: two readings of one path
			// must still be one file in the tally.
			toolPart("read", map[string]any{"path": "parent.go"}),
			toolPart("read", map[string]any{"path": c.file}),
			toolPart("edit", map[string]any{"path": c.file}),
			// A search is not a file the child opened, and a delegation is not
			// a bucket of its own — its children are walked instead.
			toolPart("grep", map[string]any{"path": "."}),
			toolPart("subagent", map[string]any{"agent": "explore"}),
		))
	}

	got := tallyFileTree(ctx, m.app, m.sid, []*core.Message{parentTool})
	if len(got.read) != 3 {
		t.Errorf("read = %d (%v), want 3 (parent.go, child.go, grandchild.go)", len(got.read), got.read)
	}
	if len(got.edit) != 2 {
		t.Errorf("edit = %d (%v), want 2", len(got.edit), got.edit)
	}
	if len(got.del) != 0 {
		t.Errorf("del = %d (%v), want 0", len(got.del), got.del)
	}
	if got.sid != m.sid {
		t.Errorf("the tally must name the session it was taken for, got %q", got.sid)
	}

	// A walk that finds nothing but the root is the root's tally, not an empty one.
	alone := tallyFileTree(ctx, m.app, "ses_nobody", []*core.Message{parentTool})
	if len(alone.read) != 1 {
		t.Errorf("root-only read = %d, want 1", len(alone.read))
	}
}
