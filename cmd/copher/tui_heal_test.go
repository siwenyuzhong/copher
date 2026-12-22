package main

import (
	"path/filepath"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// The heal tick re-announces the unchanged terminal size so bubbletea's
// renderer drops its skip cache and repaints every row: that is what repairs
// ghost composer rows left behind by a stray write scrolling the alt screen.
// The size command comes first in the batch so the test can run it without
// waiting out the re-arm tick.
func TestHealTickReannouncesSize(t *testing.T) {
	dir, a := tabApp(t)
	r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	_, cmd := r.Update(healTickMsg(time.Now()))
	if cmd == nil {
		t.Fatal("heal tick scheduled no commands")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) < 2 {
		t.Fatalf("heal tick returned %T, want a batch of size + re-arm", cmd())
	}
	got, ok := batch[0]().(tea.WindowSizeMsg)
	if !ok {
		t.Fatalf("first heal command returned %T, want WindowSizeMsg", got)
	}
	if got.Width != 120 || got.Height != 40 {
		t.Fatalf("heal announced %dx%d, want the unchanged 120x40", got.Width, got.Height)
	}
}

// Before the first size arrives there is nothing to repaint; the tick must not
// announce a size. Construction may queue unrelated commands, so only the
// messages that arrive immediately are inspected.
func TestHealTickBeforeSizeOnlyRearms(t *testing.T) {
	dir, a := tabApp(t)
	r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
	_, cmd := r.Update(healTickMsg(time.Now()))
	if cmd == nil {
		t.Fatal("heal tick scheduled no re-arm")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		batch = tea.BatchMsg{cmd}
	}
	msgs := make(chan tea.Msg, len(batch))
	for _, c := range batch {
		go func(c tea.Cmd) { msgs <- c() }(c)
	}
	for i := 0; i < len(batch); i++ {
		select {
		case m := <-msgs:
			if _, ok := m.(tea.WindowSizeMsg); ok {
				t.Fatal("heal announced a size before the terminal sent one")
			}
		case <-time.After(100 * time.Millisecond):
			return // ticks are still in flight; nothing immediate to inspect
		}
	}
}

// The assembled frame must be exactly as tall as the terminal in every state:
// bubbletea drops the first rows of an over-tall frame, which shifts every row
// the mouse maps onto and tears the chrome off the top of the screen.
func TestFrameHeightMatchesTerminal(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{145, 49}, {120, 40}, {80, 24}, {50, 12}} {
		dir, a := tabApp(t)
		r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
		r.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		for _, palette := range []bool{false, true} {
			r.current().m.paletteVisible = palette
			frame := r.View()
			if n := lipgloss.Height(frame); n != sz.h {
				t.Fatalf("%dx%d palette=%v: frame is %d rows, want exactly %d",
					sz.w, sz.h, palette, n, sz.h)
			}
		}
	}
}

// A heal tick delivers the unchanged size; that must not clear a selection the
// user is holding — only a real resize renumbers rows.
func TestHealKeepsSelection(t *testing.T) {
	dir, a := tabApp(t)
	r := newTabbedModel(a, "", "", dir, filepath.Join(dir, "copher.db"), "warn")
	r.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m := r.current().m
	m.selActive, m.selComposer = true, true
	m.selStart, m.selEnd = 0, 1

	r.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if !m.selActive || !m.selComposer {
		t.Fatal("unchanged size cleared the selection")
	}
	r.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	if m.selActive {
		t.Fatal("a real resize kept a selection whose rows renumbered")
	}
}
