package main

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A palette row is a command the user typed "/" to reach, so clicking it twice
// in quick succession runs it — the first click only aims, the second confirms
// the way Enter does. These tests pin both halves: the confirm fires on a fast
// second click and stays silent on a slow one, and the real press/release pair
// the terminal sends reaches the same path.

// paletteAim points the model at a single-row palette for cmd and returns the
// screen Y of that row, so a click can be aimed at it precisely.
func paletteAim(t *testing.T, m *fullModel, cmd string) int {
	t.Helper()
	m.textarea.SetValue(cmd)
	m.updatePalette()
	if !m.paletteVisible || len(m.paletteItems) == 0 || m.paletteItems[0].cmd != cmd {
		t.Fatalf("%q did not surface as the first palette row: %+v", cmd, m.paletteItems)
	}
	m.View()
	for i, idx := range m.ovMap {
		if idx == 0 {
			return m.ovTop + i
		}
	}
	t.Fatalf("no overlay row maps to the %q entry", cmd)
	return 0
}

func TestPaletteDoubleClickConfirms(t *testing.T) {
	m := overlayModel(t)
	paletteAim(t, m, "/model")

	// The first click only aims: the composer still holds what was typed.
	if cmd := m.overlaySelect(0); cmd != nil {
		t.Fatalf("the first click returned a cmd %v, want none", cmd)
	}
	if got := m.textarea.Value(); got != "/model" {
		t.Fatalf("the first click changed the composer to %q, want it left alone", got)
	}
	if m.paletteSel != 0 || m.palClickRow != 0 {
		t.Fatalf("the first click did not aim: sel=%d clickRow=%d", m.paletteSel, m.palClickRow)
	}

	// A second click on the same row inside the window confirms: /model is an
	// argument-taking command, so it is filled with a trailing space.
	m.overlaySelect(0)
	if got := m.textarea.Value(); got != "/model " {
		t.Fatalf("the double-click did not confirm /model: composer is %q", got)
	}
	if m.palClickRow != -1 {
		t.Fatalf("a confirmed click left the row armed at %d", m.palClickRow)
	}
}

func TestPaletteSlowSecondClickOnlyAims(t *testing.T) {
	m := overlayModel(t)
	paletteAim(t, m, "/model")

	m.overlaySelect(0)
	// Age the first click past the double-click window: a deliberate second
	// click a second later is still just aiming, not a confirm.
	m.palClickAt = time.Now().Add(-time.Second)
	m.overlaySelect(0)
	if got := m.textarea.Value(); got != "/model" {
		t.Fatalf("a slow second click confirmed: composer is %q, want /model", got)
	}
}

func TestPaletteDoubleClickRunsCommand(t *testing.T) {
	m := overlayModel(t)
	paletteAim(t, m, "/sessions")

	// /sessions opens the session picker rather than filling the composer; a
	// confirming double-click must reach runCommand and raise that overlay.
	m.overlaySelect(0)
	m.overlaySelect(0)
	if m.picker == nil {
		t.Fatal("the double-click on /sessions did not open the picker")
	}
	if got := m.textarea.Value(); got != "" {
		t.Fatalf("the composer was not cleared after running /sessions: %q", got)
	}
}

// The terminal sends a press and a release per click; two stationary pairs on
// the same palette row are the double-click. This drives those messages through
// update() with mouse reporting on, the way a real click arrives.
func TestPaletteMouseDoubleClickConfirms(t *testing.T) {
	m := overlayModel(t)
	m.mouseOn = true
	y := paletteAim(t, m, "/model")

	click := func() tea.Cmd {
		press := tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: 5, Y: y}
		_, _ = m.update(press)
		release := tea.MouseMsg{Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft, X: 5, Y: y}
		_, cmd := m.update(release)
		return cmd
	}

	if cmd := click(); cmd != nil {
		t.Fatalf("the first mouse click returned a cmd %v, want none", cmd)
	}
	if got := m.textarea.Value(); got != "/model" {
		t.Fatalf("the first mouse click confirmed early: composer is %q", got)
	}
	click()
	if got := m.textarea.Value(); got != "/model " {
		t.Fatalf("the mouse double-click did not confirm /model: composer is %q", got)
	}
}
