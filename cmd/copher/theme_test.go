package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"copher/internal/app"
	"copher/internal/config"
)

func TestThemePalettesAndPlates(t *testing.T) {
	// dark is the built-in palette plus one stated override: the brand ink,
	// so a terminal that ignores OSC 10 still shows it in white.
	if th, ok := themePalette("dark"); !ok || th.Accent != "#E4E4E7" {
		t.Fatalf("dark palette = %+v ok=%v, want the white brand ink", th, ok)
	}
	if th, ok := themePalette(" LIGHT "); !ok || th.Info != "#0E7490" {
		t.Fatalf("light palette = %+v ok=%v, want the paper-darkened info", th, ok)
	}
	if th, ok := themePalette("Monokai"); !ok || th.Info != "#66D9EF" {
		t.Fatalf("monokai palette = %+v ok=%v, want the cyan info", th, ok)
	}
	// Beige is the web UI's 米色 paper: warm semantic inks, and a brand slot
	// left empty like light so the wordmark/welcome/footer wear the paper's
	// own warm-black terminal ink rather than the info blue.
	if th, ok := themePalette(" BEIGE "); !ok || th.Accent != "" || th.Error != "#BF3B30" || th.Info != "#2F54A3" {
		t.Fatalf("beige palette = %+v ok=%v, want the plain-ink brand, info blue and paper red", th, ok)
	}
	if th, ok := themePalette(" PINK "); !ok || th != (config.Theme{
		Info: "#D64078", OK: "#2F8A63", Warn: "#A56A1A", Error: "#C03551", Muted: "#7A5568",
	}) {
		t.Fatalf("pink palette = %+v ok=%v, want the desktop pink inks", th, ok)
	}
	if fg, bg, cur, ok := themeTerminalColors("pink"); !ok || fg != "#3A202C" || bg != "#FDF2F7" || cur != "#D64078" {
		t.Fatalf("pink canvas = %q/%q/%q ok=%v", fg, bg, cur, ok)
	}
	// The brand slot: dark canvases name their own foreground for it — light
	// papers need nothing, the terminal's ink is already dark there.
	if th, _ := themePalette("light"); th.Accent != "" {
		t.Fatalf("light paints the brand %q, wants the plain terminal ink", th.Accent)
	}
	for _, n := range []string{"dark", "monokai"} {
		th, _ := themePalette(n)
		if th.Accent == "" {
			t.Fatalf("theme %q leaves the brand to the terminal's default ink", n)
		}
	}
	if _, ok := themePalette("neon"); ok {
		t.Fatal("an invented theme name resolved to a palette")
	}
	// The plate follows the theme when one was picked; nothing else forces
	// it — a theme that exists always says what the slab wears, and the
	// startup path only probes the terminal when no theme was named at all.
	if dark, forced := themeForcedPlate("light"); !forced || dark {
		t.Fatal("light does not force the pale slab")
	}
	if dark, forced := themeForcedPlate("beige"); !forced || dark {
		t.Fatal("beige does not force the pale slab")
	}
	if dark, forced := themeForcedPlate("pink"); !forced || dark {
		t.Fatal("pink does not force the pale slab")
	}
	if dark, forced := themeForcedPlate("monokai"); !forced || !dark {
		t.Fatal("monokai does not force the dark slab")
	}
	if dark, forced := themeForcedPlate("dark"); !forced || !dark {
		t.Fatal("dark does not force the dark slab")
	}
	if _, forced := themeForcedPlate(""); forced {
		t.Fatal("an unpicked theme forces a plate instead of deferring")
	}
	// Every theme also names the canvas the terminal itself wears, so the
	// whole page repaints and not just the components.
	for _, n := range themeNames() {
		fg, bg, cur, ok := themeTerminalColors(n)
		if !ok || fg == "" || bg == "" || cur == "" {
			t.Fatalf("theme %q names no canvas: fg=%q bg=%q cursor=%q", n, fg, bg, cur)
		}
	}
}

func TestSetThemeLiveAndRemembered(t *testing.T) {
	m := appModel(t)
	m.setTheme("monokai")
	if m.app.Cfg.Theme.Info != "#66D9EF" {
		t.Fatalf("the live palette did not move to monokai: %+v", m.app.Cfg.Theme)
	}
	if got := readLastTheme(app.StateDir()); got != "monokai" {
		t.Fatalf("the pick was not remembered for the next start: %q", got)
	}
	if currentThemeName() != "monokai" {
		t.Fatalf("the remembered name reads back as %q", currentThemeName())
	}
	// The boot path is that file plus these two helpers; a restart has to land
	// on the same palette the running TUI wears.
	if th, _ := themePalette(readLastTheme(app.StateDir())); th != m.app.Cfg.Theme {
		t.Fatalf("a restart would repaint %+v, not the live %+v", th, m.app.Cfg.Theme)
	}

	// A name that is not a theme explains itself and changes nothing.
	before := m.app.Cfg.Theme
	m.setTheme("crimson")
	if m.app.Cfg.Theme != before {
		t.Fatalf("an unknown theme overwrote the palette: %+v", m.app.Cfg.Theme)
	}
}

// The styles are package values painted in place, so a theme whose overrides
// are empty does not merely "skip painting" — it has to hand the built-in ink
// back. A monokai → dark switch that only skipped left the brand wearing the
// previous theme's colour, which is exactly the bug this reports.
func TestApplyThemeTakesBackWhatAPreviousThemePainted(t *testing.T) {
	// Non-TTY profiles render styles with no escapes at all; ask for
	// truecolour so the sequences this test reads back actually exist.
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	m.setTheme("monokai")
	// A config accent rides the same channel; paint the brand on purpose and
	// read its escape sequence back out of a rendered line.
	m.app.Cfg.Theme.Accent = "#F92672"
	applyTheme(m.app)
	painted := brandStyle.Render("Copher")
	// 249;38;11x: truecolour rounds the hex, so match the leading digits.
	if !strings.Contains(painted, "38;2;249;38;11") {
		t.Fatalf("the accent never reached the brand: %q", painted)
	}
	m.app.Cfg.Theme = config.Theme{}
	applyTheme(m.app)
	if back := brandStyle.Render("Copher"); strings.Contains(back, "38;2;249;38;11") {
		t.Fatalf("the empty theme kept the painted colour: %q", back)
	}
	if back := brandStyle.Render("Copher"); strings.Contains(back, "\x1b[38") {
		t.Fatalf("the built-in brand wears no colour, but got: %q", back)
	}
}

// codeOf renders through the same truecolour path the app uses and returns
// just the SGR parameters, so assertions match the numbers lipgloss really
// emits rather than hex conversions the test guesses at.
func codeOf(style lipgloss.Style, prefix string) string {
	out := style.Render("X")
	i := strings.Index(out, prefix)
	if i < 0 {
		return "\x00impossible"
	}
	j := strings.Index(out[i:], "m")
	return out[i : i+j]
}

func inkCode(c string) string {
	return codeOf(lipgloss.NewStyle().Foreground(lipgloss.Color(c)), "38;2;")
}

func bgCode(c string) string {
	return codeOf(lipgloss.NewStyle().Background(lipgloss.Color(c)), "48;2;")
}

// /theme must repaint the composer itself, not only the styles copied around
// it: the textarea renders through a pointer to the style table it holds,
// which was aimed at the boot-time local when Focus ran inside
// newFullModel. A switch that left the pointer behind kept painting the
// startup plate — a pale placeholder patch sitting in a dark slab, the one
// detail no colour in the palette could explain away.
func TestComposerRepaintedByLiveThemeSwitch(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t) // no terminal to probe: the boot slab is the pale one
	m.setTheme("dark")
	out := m.textarea.View()
	if strings.Contains(out, bgCode("#D7D7D7")) {
		t.Fatalf("the live switch left the pale plate in the composer: %q", out)
	}
	if !strings.Contains(out, bgCode("#3F3F46")) {
		t.Fatalf("the dark slab never reached the composer: %q", out)
	}
	// The other direction: nothing of the dark theme may linger either.
	m.setTheme("light")
	out = m.textarea.View()
	if strings.Contains(out, bgCode("#3F3F46")) {
		t.Fatalf("the light switch left dark plate colouring: %q", out)
	}
	if !strings.Contains(out, bgCode("#D7D7D7")) {
		t.Fatalf("the light slab never reached the composer: %q", out)
	}
}

// The brand — the wordmark, the welcome logo, the tagline under it and the
// footer model — must wear the theme's own ink on a dark canvas. Uncoloured
// bold leans on the terminal's default foreground, and terminals that
// answer an OSC 11 background request but ignore the OSC 10 foreground one
// leave it black on black.
func TestBrandWearsDarkThemeInk(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)

	m := appModel(t)
	m.setTheme("dark")
	if got := brandStyle.Render("Copher"); !strings.Contains(got, inkCode("#E4E4E7")) {
		t.Fatalf("dark left the brand in the terminal's default ink: %q", got)
	}
	if got := welcomeInk.Render("Copher brings AI power, Empowering you."); !strings.Contains(got, inkCode("#E4E4E7")) {
		t.Fatalf("dark left the tagline uncoloured: %q", got)
	}
	m.setTheme("monokai")
	if got := brandStyle.Render("Copher"); !strings.Contains(got, inkCode("#F8F8F2")) {
		t.Fatalf("monokai left the brand uncoloured: %q", got)
	}
	// Back on paper the brand steps down to plain weight again — the built-in
	// ink there is already dark, and a theme that painted it would stain it.
	m.setTheme("light")
	if got := brandStyle.Render("Copher"); strings.Contains(got, "38;2;") {
		t.Fatalf("the light theme painted the brand: %q", got)
	}
	if got := welcomeInk.Render("x"); strings.Contains(got, "38;2;") {
		t.Fatalf("the light theme painted the tagline: %q", got)
	}
}

func TestThemePickerAndCommand(t *testing.T) {
	m := appModel(t)
	if out := m.runCommand("/theme light"); out != "done" {
		t.Fatalf("/theme light returned %q, want done", out)
	}
	if m.app.Cfg.Theme != (config.Theme{Info: "#0E7490", OK: "#15803D", Warn: "#B45309", Error: "#DC2626", Muted: "#57534E"}) {
		t.Fatalf("the command did not install the light palette: %+v", m.app.Cfg.Theme)
	}

	// Bare /theme opens the picker, and it dots the theme actually worn.
	m.picker = nil
	m.runCommand("/theme")
	if m.picker == nil || m.picker.kind != "theme" || len(m.picker.items) != 5 {
		t.Fatalf("bare /theme did not open a five-row picker: %+v", m.picker)
	}
	if m.picker.items[m.picker.sel].value != "light" {
		t.Fatalf("the picker highlights %q, not the worn light", m.picker.items[m.picker.sel].value)
	}

	// Enter on a row runs the same setTheme the command runs.
	m.picker.sel = 0 // dark
	m.applyPicker()
	if m.picker != nil {
		t.Fatal("applying the picker left the dialog open")
	}
	if m.app.Cfg.Theme != (config.Theme{Accent: "#E4E4E7"}) {
		t.Fatalf("dark kept the light overrides: %+v", m.app.Cfg.Theme)
	}
	if got := readLastTheme(app.StateDir()); got != "dark" {
		t.Fatalf("the picker choice was not remembered: %q", got)
	}
}
