package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"copher/internal/config"
	"copher/internal/core"
)

// The plan is now a closed rounded box with the count in its top edge and the
// scroll hint in its bottom one. It must read as one piece of furniture (four
// corners, two side rails), carry a colour of its own so it never falls back to
// the terminal's black default, and cost the transcript no extra rows: the two
// edges take the place the bare header and hint already held.
func TestTaskPanelIsAStyledBox(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	m := appModel(t)
	m.tasks = []core.Task{
		{ID: "t1", Subject: "写 style.css", Status: core.TaskPending},
		{ID: "t2", Subject: "写 i18n.js", Status: core.TaskDone},
	}
	panel := ansi.Strip(m.taskPanel())
	for _, corner := range []string{"╭", "╮", "╰", "╯"} {
		if !strings.Contains(panel, corner) {
			t.Fatalf("the plan is not a closed box, %q is missing:\n%s", corner, panel)
		}
	}
	if !strings.Contains(panel, "│") {
		t.Fatalf("the plan has no side rails:\n%s", panel)
	}
	if !strings.Contains(panel, "Tasks 1/2") {
		t.Fatalf("the count is not set into the top edge:\n%s", panel)
	}

	// The boundary has a fixed neutral ink under every theme: no named theme
	// (where the header and open steps used to be plain black) and each named
	// palette. The edge colour is the one thing the panel must never lose.
	t.Cleanup(func() { m.app.Cfg.Theme = config.Theme{}; applyTheme(m.app) })
	for _, name := range []string{"", "dark", "light", "monokai", "beige", "pink"} {
		if name != "" {
			m.setTheme(name)
		}
		raw := m.taskPanel()
		if !strings.Contains(raw, "\x1b[3") {
			t.Fatalf("theme %q drew the box in the terminal's default ink: %q", name, raw)
		}
	}
}

// A plan is durable state, and the header's count and bar must answer it at the
// end of a turn even when no live event reached this tab. refreshTasks rereads
// the store at the boundary, so a task marked done there is what the reader sees.
func TestTurnEndRereadsThePlanFromTheStore(t *testing.T) {
	m := appModel(t)
	ctx := context.Background()
	task := core.Task{
		ID: "tsk_done", SessionID: m.sid, Subject: "a finished step",
		Status: core.TaskDone, Position: 0,
	}
	if err := m.app.Store.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	// The cache is deliberately stale: it is what the panel would be drawing
	// if the task.updated event had been missed.
	m.tasks = []core.Task{{ID: "tsk_done", SessionID: m.sid, Subject: "a finished step", Status: core.TaskPending, Position: 0}}
	if got := m.taskPanel(); strings.Contains(ansi.Strip(got), "1/1") {
		t.Fatal("the cached plan already reads done; the test needs a stale cache")
	}

	m.refreshTasks()
	plain := ansi.Strip(m.taskPanel())
	if !strings.Contains(plain, "Tasks 1/1") {
		t.Fatalf("the reread never reached the header: %s", plain)
	}
	if !strings.Contains(plain, "✓") {
		t.Fatalf("the reread never changed the step's mark: %s", plain)
	}
}

// Hovering a parked tab lights up its close box, and clicking that box closes
// the conversation without first switching to it. Every cell reserves the close
// column, so hovering cannot move the click map drawn by the previous frame.
func TestHoverClosesAnyTab(t *testing.T) {
	dir, a := tabApp(t)
	first := tabSession(t, a, "第一个会话")
	second := tabSession(t, a, "第二个会话")
	r := newTabbedModel(a, first, "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	r.addTab(second, "")
	if len(r.tabs) != 2 || r.active != 0 {
		t.Fatalf("setup: %d tabs, active %d", len(r.tabs), r.active)
	}
	r.tabBar()
	before := append([]tabHit(nil), r.hits...)

	// Find a column inside the second (parked) tab's cell, then hover it.
	var hoverX, closeX int = -1, -1
	for _, h := range r.hits {
		if h.kind == "tab" && h.idx == 1 {
			hoverX = h.lo + 1
		}
		if h.kind == "close" && h.idx == 1 {
			closeX = h.lo
		}
	}
	if hoverX < 0 || closeX < 0 {
		t.Fatalf("the parked tab has no cell or close box: %+v", r.hits)
	}
	r.Update(tea.MouseMsg{X: hoverX, Y: 0, Action: tea.MouseActionMotion})
	if r.hover != 1 {
		t.Fatalf("hovering the parked tab set hover=%d, want 1", r.hover)
	}
	bar := r.tabBar()
	if got := strings.Count(ansi.Strip(bar), "×"); got != 2 {
		t.Fatalf("hover should show two close boxes (active + hovered), got %d:\n%s", got, ansi.Strip(bar))
	}
	// The click map cannot move under the pointer: showing the × borrows a
	// reserved column, it never widens a cell.
	if len(r.hits) != len(before) {
		t.Fatalf("hover changed the hit count: %d -> %d", len(before), len(r.hits))
	}
	for i := range r.hits {
		if r.hits[i] != before[i] {
			t.Fatalf("hover moved cell %d: %+v -> %+v", i, before[i], r.hits[i])
		}
	}

	// The hovered close box closes that very tab, leaving the current one.
	r.Update(tea.MouseMsg{X: closeX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if len(r.tabs) != 1 || r.active != 0 || r.tab(0).m.sid != first {
		t.Fatalf("closing the parked tab left %d tabs, active %d, sid %q",
			len(r.tabs), r.active, r.tab(0).m.sid)
	}
}

// Hover is the affordance, not a prerequisite: a terminal that never reports
// pointer motion (1003 all-motion is not universal) can still close a parked
// tab by clicking its reserved close column.
func TestCloseColumnWorksWithoutHover(t *testing.T) {
	dir, a := tabApp(t)
	first := tabSession(t, a, "第一个会话")
	second := tabSession(t, a, "第二个会话")
	r := newTabbedModel(a, first, "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	r.addTab(second, "")
	r.tabBar()
	var closeX = -1
	for _, h := range r.hits {
		if h.kind == "close" && h.idx == 1 {
			closeX = h.lo
		}
	}
	if closeX < 0 {
		t.Fatalf("the parked tab has no close column: %+v", r.hits)
	}
	r.Update(tea.MouseMsg{X: closeX, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if len(r.tabs) != 1 || r.tab(0).m.sid != first {
		t.Fatalf("the close column did not dismiss the parked tab: %d tabs, sid %q",
			len(r.tabs), r.tab(0).m.sid)
	}
}
