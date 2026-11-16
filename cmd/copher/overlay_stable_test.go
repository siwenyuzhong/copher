package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/session"
)

// overlayModel returns a model that looks like a resumed session: a real app over
// a throwaway database, a handful of history sessions, and a fixed 120x44
// terminal — the height has to be fixed for the assertions to mean anything.
func overlayModel(t *testing.T) *fullModel {
	t.Helper()
	dir := t.TempDir()
	db := filepath.Join(dir, "copher.db")
	t.Setenv("COPHER_DB", db)
	cfg := config.Default()
	cfg.Workdir = dir
	a, err := app.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		if _, err := a.Sessions.Create(ctx, session.CreateInput{
			Agent: cfg.DefaultAgent, Model: cfg.Model,
			Title:    fmt.Sprintf("select overlay session %d", i),
			Location: dir,
		}); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := a.Sessions.Create(ctx, session.CreateInput{
		Agent: cfg.DefaultAgent, Model: cfg.Model, Title: "current", Location: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := newFullModel(a, meta.ID, dir, db, "")
	m.width, m.height = 120, 44
	m.ready = true
	m.push("You › 上一次的问题")
	m.push("Copher › 上一次的回答")
	return m
}

// Typing in the palette filters the command list, and a list that shrank with
// every character took rows away from the viewport and gave them back to the
// composer: the whole screen moved per keystroke, which is exactly what the
// report "after /sessions, the / palette makes the page laggy" describes. The
// dialog now keeps the height it opened with.
func TestPaletteHeightStableWhileTyping(t *testing.T) {
	m := overlayModel(t)
	m.textarea.SetValue("/")
	m.updatePalette()
	if !m.paletteVisible {
		t.Fatal("palette did not open")
	}
	frame := m.View()
	wantFrame := lipgloss.Height(frame)
	if wantFrame != m.height {
		t.Fatalf("frame is %d rows, terminal is %d", wantFrame, m.height)
	}
	wantBox := lipgloss.Height(m.paletteView())
	wantVP := m.viewport.Height
	if len(m.paletteItems) < 2 {
		t.Fatalf("only %d palette items", len(m.paletteItems))
	}
	for _, v := range []string{"/s", "/se", "/ses", "/sess", "/sessi", "/session", "/sessions"} {
		m.textarea.SetValue(v)
		m.updatePalette()
		m.View()
		if got := lipgloss.Height(m.paletteView()); got != wantBox {
			t.Errorf("%q: palette box is %d rows, opened at %d", v, got, wantBox)
		}
		if got := lipgloss.Height(m.View()); got != wantFrame {
			t.Errorf("%q: frame is %d rows, opened at %d", v, got, wantFrame)
		}
		if m.viewport.Height != wantVP {
			t.Errorf("%q: viewport height moved %d -> %d", v, wantVP, m.viewport.Height)
		}
	}
	// A filter that stops matching closes the dialog: that is the one intentional
	// height change, and it happens once, not per character.
	m.textarea.SetValue("/sessionn")
	m.updatePalette()
	if m.paletteVisible {
		t.Fatal("palette stayed open with no matches")
	}
	if h := lipgloss.Height(m.View()); h != wantFrame {
		t.Fatalf("frame is %d rows after the palette closed, want %d", h, wantFrame)
	}
}

// The picker has the same shape: the session list is long, filtering cuts it to
// one row, and the box must not follow it down.
func TestPickerHeightStableWhileTyping(t *testing.T) {
	m := overlayModel(t)
	m.openSessionPicker()
	if m.picker == nil {
		t.Fatal("picker did not open")
	}
	if len(m.picker.all) < 6 {
		t.Fatalf("only %d sessions", len(m.picker.all))
	}
	m.View()
	wantBox := lipgloss.Height(m.pickerView())
	wantVP := m.viewport.Height
	for _, v := range []string{"sel", "select", "select overlay session 3", "zzz"} {
		m.textarea.SetValue(v)
		m.updatePalette()
		m.View()
		if got := lipgloss.Height(m.pickerView()); got != wantBox {
			t.Errorf("filter %q: picker box is %d rows, opened at %d", v, got, wantBox)
		}
		if m.viewport.Height != wantVP {
			t.Errorf("filter %q: viewport height moved %d -> %d", v, wantVP, m.viewport.Height)
		}
	}
	// A filter with no match still shows a box of the same height, so the frame
	// does not jump on the character that stops matching.
	if len(m.picker.items) != 0 {
		t.Fatalf("expected no matches, got %d", len(m.picker.items))
	}
}

// Switching sessions leaves a notice above the composer, and it expires six
// seconds later — right in the middle of typing /sessions. The row is reserved,
// so its expiry repaints one line instead of reflowing the screen.
func TestNoticeExpiryKeepsFrameHeight(t *testing.T) {
	m := overlayModel(t)
	m.note("switched to session: 帮我写一个计算器")
	m.textarea.SetValue("/s")
	m.updatePalette()
	want := lipgloss.Height(m.View())
	vp := m.viewport.Height
	if want != m.height {
		t.Fatalf("frame is %d rows, terminal is %d", want, m.height)
	}
	m.status.at = time.Now().Add(-time.Minute)
	if got := lipgloss.Height(m.View()); got != want {
		t.Fatalf("frame is %d rows after the notice expired, want %d", got, want)
	}
	if m.viewport.Height != vp {
		t.Fatalf("viewport height moved %d -> %d", vp, m.viewport.Height)
	}
}

// The padded rows hold space only: they must not steal a click from the entry
// above them, and the highlighted entry must still be where ovMap says it is.
func TestOverlayPaddingRowsMapToNothing(t *testing.T) {
	m := overlayModel(t)
	m.textarea.SetValue("/sessions")
	m.updatePalette()
	if len(m.paletteItems) != 1 {
		t.Fatalf("expected one match, got %d", len(m.paletteItems))
	}
	m.View()
	if len(m.ovMap) != len(m.ovPlain) {
		t.Fatalf("ovMap %d rows, ovPlain %d", len(m.ovMap), len(m.ovPlain))
	}
	hits := 0
	for i, idx := range m.ovMap {
		if idx < 0 {
			continue
		}
		hits++
		if got := m.overlayLineAt(m.ovTop + i); got != i {
			t.Fatalf("row %d does not map back: got %d", i, got)
		}
		if idx != m.paletteSel {
			t.Fatalf("row %d maps to item %d, highlight is %d", i, idx, m.paletteSel)
		}
	}
	if hits != 1 {
		t.Fatalf("%d rows mapped to items, want 1", hits)
	}
	// Clicking a padded row aims at nothing and leaves the highlight alone.
	last := len(m.ovMap) - 1
	if m.ovMap[last] != -1 {
		t.Fatalf("last row maps to %d, want no entry", m.ovMap[last])
	}
	m.overlaySelect(m.ovMap[last])
	if m.paletteSel != 0 {
		t.Fatalf("padded row moved the highlight to %d", m.paletteSel)
	}
}

// Typing `/` must offer every command, not just the first dozen: /terminal
// used to sit below the cut and only surfaced after typing "te". The list is
// kept whole; the box scrolls, and a tall terminal shows it all at once.
func TestPaletteListsEveryCommand(t *testing.T) {
	m := overlayModel(t)
	m.height = 53 // tall enough for the full built-in set (paletteRoom = height-24)
	m.viewport.Height = m.height - 12
	m.textarea.SetValue("/")
	m.updatePalette()
	if !m.paletteVisible {
		t.Fatal("palette did not open")
	}
	if len(m.paletteItems) != len(m.slashNames()) {
		t.Fatalf("palette has %d items, want all %d commands", len(m.paletteItems), len(m.slashNames()))
	}
	seen := map[string]bool{}
	for _, it := range m.paletteItems {
		seen[it.cmd] = true
	}
	for _, want := range []string{"/help", "/terminal", "/exit", "/mode", "/undo"} {
		if !seen[want] {
			t.Fatalf("%s missing from the palette", want)
		}
	}
	view := ansi.Strip(m.paletteView())
	if !strings.Contains(view, "/terminal") || !strings.Contains(view, "/exit") {
		t.Fatalf("the rendered window should show the tail of the list:\n%s", view)
	}
	// Narrowing still works, and the tail commands come right up.
	m.textarea.SetValue("/te")
	m.updatePalette()
	if len(m.paletteItems) != 1 || m.paletteItems[0].cmd != "/terminal" {
		t.Fatalf("/te should match /terminal alone, got %v", m.paletteItems)
	}
}
