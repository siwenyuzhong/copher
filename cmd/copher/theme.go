package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
)

// The desktop has always worn the same colour themes as the web UI — dark,
// light, monokai, beige and pink. /theme wears the same names here. A picked palette
// lands on config.Theme, because that is the one source applyTheme reads, and
// the name travels in a state file beside the database: rewriting a
// hand-authored config.jsonc from the TUI would drop its comments, the same
// bargain that keeps /model's last choice in last_model.

// themeNames is the palette list in the order /theme shows it.
func themeNames() []string {
	return []string{"dark", "light", "monokai", "beige", "pink"}
}

// themePalette maps a theme name onto the six overrides applyTheme reads.
// The accent slot is the brand's ink — the wordmark, the welcome logo, the
// tagline and the footer model. Dark canvases name it in their own foreground
// colour rather than leaning on the terminal's default, because several
// terminals answer an OSC 11 background request but ignore an OSC 10
// foreground one: the page turns dark and the brand stays black on it. The
// light theme leaves the slot empty — uncolored bold on paper is already the
// right ink there.
func themePalette(name string) (config.Theme, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "dark":
		// The built-in palette, restated so a switch resets a config file's
		// overrides — except the brand ink, which is the canvas foreground
		// spelled out rather than trusted to the terminal.
		return config.Theme{Accent: "#E4E4E7"}, true
	case "light":
		// The built-ins are tuned for a dark canvas; on paper the cyans and
		// ambers go pale, so every coloured slot steps one notch down. The
		// accent slot stays empty on purpose: on paper the terminal's own
		// ink is already the dark one the brand wants.
		return config.Theme{
			Info:  "#0E7490",
			OK:    "#15803D",
			Warn:  "#B45309",
			Error: "#DC2626",
			Muted: "#57534E",
		}, true
	case "monokai":
		// The classic canvas, with monokai's own cyan/green/amber for the
		// transcript slots. Pink is this palette's loudest colour and the
		// theme's signature, but it stays where monokai itself puts it —
		// on errors — rather than staining the brand, which wears monokai's
		// own off-white ink.
		return config.Theme{
			Accent: "#F8F8F2",
			Info:   "#66D9EF",
			OK:     "#A6E22E",
			Warn:   "#FD971F",
			Error:  "#F92672",
			Muted:  "#75715E",
		}, true
	case "beige":
		// The web UI's 米色 paper (#e8e4d9), spelled out in the same inks:
		// warm brown-black text and semantic colours deep enough to read on
		// linen. The brand slot stays empty like plain light — the wordmark,
		// the welcome line and the footer model wear the paper's own warm-black
		// terminal ink, not the info blue, which is reserved for links/info.
		return config.Theme{
			Info:  "#2F54A3",
			OK:    "#2F7D4E",
			Warn:  "#96690E",
			Error: "#BF3B30",
			Muted: "#5B5546",
		}, true
	case "pink":
		return config.Theme{
			Info:  "#D64078",
			OK:    "#2F8A63",
			Warn:  "#A56A1A",
			Error: "#C03551",
			Muted: "#7A5568",
		}, true
	}
	return config.Theme{}, false
}

// themeForcedPlate is the composer slab under a named theme: light and beige
// wear the pale grey board, dark and monokai the dark one, no matter what the
// host terminal says — the plate belongs to the theme then. An unnamed theme
// reports forced=false and leaves the call to the terminal's background
// probe, which is how the plate has always been settled.
func themeForcedPlate(name string) (dark bool, forced bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "light", "beige", "pink":
		return false, true
	case "dark", "monokai":
		return true, true
	}
	return false, false
}

// themeChipInk is the tool name's ink on the canvas a theme provides. A light
// page keeps white — there the wash is the dark thing in the row, and white is
// the only ink that reads on it. On a dark page the name takes the theme's own
// text colour instead: a hardcoded white is the brightest object on a #121417
// screen, which is what made every tool row glare. An unnamed theme on a dark
// terminal has no text colour to borrow, and takes the built-in soft white.
func themeChipInk(name string, dark bool) lipgloss.Color {
	if !dark {
		return toolChipInkLight
	}
	if fg, _, _, ok := themeTerminalColors(name); ok && fg != "" {
		return lipgloss.Color(fg)
	}
	return toolChipInkDark
}

// themeTerminalColors is what the terminal itself wears under a theme: the
// default text ink, the canvas and the cursor. The transcript is painted on
// the canvas the terminal provides, so a palette that only recolours the
// components leaves the page itself untouched — and that reads as "nothing
// changed". A named theme therefore owns the canvas too, over OSC 10/11/12,
// and the exit path hands the profile's own colours back over 110/111/112.
func themeTerminalColors(name string) (fg, bg, cursor string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "dark":
		return "#E4E4E7", "#121417", "#0891B2", true
	case "light":
		return "#1F2328", "#FAFAF9", "#0E7490", true
	case "monokai":
		return "#F8F8F2", "#272822", "#F92672", true
	case "beige":
		return "#2A2620", "#E8E4D9", "#2F54A3", true
	case "pink":
		return "#3A202C", "#FDF2F7", "#D64078", true
	}
	return "", "", "", false
}

// paintedTheme records that this process recoloured the terminal, so the
// exit path emits the reset sequences only when there is something to undo.
var paintedTheme bool

func applyTerminalTheme(name string) {
	fg, bg, cursor, ok := themeTerminalColors(name)
	if !ok || termenv.ColorProfile() == termenv.Ascii {
		return
	}
	// OSC 10 foreground, 11 background, 12 cursor; the ST terminator is the
	// form every terminal in scope understands.
	fmt.Fprintf(os.Stdout, "\x1b]10;%s\x1b\\\x1b]11;%s\x1b\\\x1b]12;%s\x1b\\", fg, bg, cursor)
	paintedTheme = true
}

// resetTerminalTheme puts the terminal's own colours back. Unsupported
// resets (a profile that never accepted the sets either) leave the colours
// as the theme put them, which is the same deal the set made.
func resetTerminalTheme() {
	if !paintedTheme {
		return
	}
	fmt.Fprint(os.Stdout, "\x1b]110\x1b\\\x1b]111\x1b\\\x1b]112\x1b\\")
	paintedTheme = false
}

func lastThemePath(stateDir string) string {
	return filepath.Join(stateDir, "last_theme")
}

// readLastTheme returns the name /theme picked last. A missing or corrupt
// file must not stop the TUI from starting.
func readLastTheme(stateDir string) string {
	raw, err := os.ReadFile(lastThemePath(stateDir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// saveLastTheme records the pick. It is best-effort UI state, so a failed
// write only costs the next restart its value.
func saveLastTheme(stateDir, name string) {
	if stateDir == "" || name == "" {
		return
	}
	_ = core.AtomicWrite(lastThemePath(stateDir), []byte(name+"\n"), 0o600, 0o700)
}

// currentThemeName is what the picker dots and what a bare /theme reports:
// an TUI that was never told is wearing the built-in dark.
func currentThemeName() string {
	if n := readLastTheme(app.StateDir()); n != "" {
		if _, ok := themePalette(n); ok {
			return strings.ToLower(n)
		}
	}
	return "dark"
}

// setTheme swaps the whole palette live. The styles are package values
// because every renderer reads them, so the switch lands on the next repaint
// — in every tab at once, which is the same deal the config theme always was.
func (m *fullModel) setTheme(name string) {
	name = strings.ToLower(strings.TrimSpace(name))
	th, ok := themePalette(name)
	if !ok {
		m.push(errStyle.Render("unknown theme: " + name + " — dark, light, monokai, beige or pink"))
		return
	}
	m.app.Cfg.Theme = th
	// A named theme owns the slab and the tool chips outright. Probing the
	// terminal here used to answer the colour question mid-run — and the
	// probe's reply, an OSC "11;rgb:…" plus a cursor report, arrived in
	// bubbletea's input stream and typed itself into the composer. The theme
	// already says what the plate, the chips and the canvas wear, so nothing
	// asks the terminal for anything any more.
	dark, _ := themeForcedPlate(name)
	applyInputPlate(dark)
	applyToolChipInk(themeChipInk(name, dark))
	// The textarea copied the plate into its text and cursor-line styles at
	// boot; those copies are what the composer still paints with, so the new
	// slab has to be handed to them by hand.
	for _, s := range []*textarea.Style{&m.textarea.FocusedStyle, &m.textarea.BlurredStyle} {
		s.Text = inputPlate
		s.CursorLine = inputPlate
	}
	applyPlaceholder(&m.textarea, th.Muted)
	// Re-anchor the component's render pointer. newFullModel focused the
	// textarea while it was still the local ta, and that Focus left a pointer
	// to ta's own style table behind when ta was copied into the model — the
	// View kept painting the boot plate over every swap made here, which is
	// how a pale placeholder patch survived in a dark slab. Focus on the
	// live copy points it back, with the focus state itself unchanged.
	if m.textarea.Focused() {
		m.textarea.Focus()
	} else {
		m.textarea.Blur()
	}
	applyTheme(m.app)
	applyTerminalTheme(name)
	saveLastTheme(app.StateDir(), name)
	// The memo remembers rows as they were wrapped — ink included. A finished
	// block's text never changes, so nothing else would notice that the page
	// underneath it has.
	m.blockMemo = nil
	m.render()
	m.note("主题已切换为 " + name)
}

// openThemePicker is /theme with nothing typed: one row per theme, the worn
// one marked the way the model picker marks its current.
func (m *fullModel) openThemePicker() {
	cur := currentThemeName()
	var all []pickerItem
	sel := 0
	for i, n := range themeNames() {
		var bits []string
		if n == cur {
			bits = append(bits, "● current")
			sel = i
		}
		all = append(all, pickerItem{value: n, label: n, desc: strings.Join(bits, "  ")})
	}
	m.picker = &picker{kind: "theme", all: all, items: all, sel: sel}
	m.textarea.Reset()
}
