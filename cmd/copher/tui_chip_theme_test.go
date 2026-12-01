package main

import (
	"fmt"
	"image/color"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"copher/internal/core"
)

// The tool chip has one wash per family and one ink per canvas. Light canvases
// wear white — there the chip is the dark thing in the row. Dark canvases name
// the tool in the theme's own text colour, because bold #FFFFFF on a #121417
// page is the brightest object on the screen and every tool row glares. Softening
// that ink against a mid-tone wash costs contrast, and these tests are the
// receipts: the washes are asserted to stay exactly where the light theme put
// them, and the measured ratio is floored so the trade cannot quietly get worse.

// cubeLevels is the xterm 6x6x6 ramp's six steps; 232 and up are the greyscale
// ramp, #080808 in ten-unit steps. The washes are index colours (see the note on
// the downgrade above the styles), so measuring them means knowing what a
// terminal paints for an index.
var cubeLevels = []uint8{0, 95, 135, 175, 215, 255}

func chipRGB(t *testing.T, c lipgloss.Color) color.NRGBA {
	t.Helper()
	s := string(c)
	if hex := strings.TrimPrefix(s, "#"); len(hex) == 6 {
		v, err := strconv.ParseUint(hex, 16, 32)
		if err != nil {
			t.Fatalf("colour %q is not readable hex: %v", s, err)
		}
		return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}
	}
	i, err := strconv.Atoi(s)
	if err != nil || i < 16 || i > 255 {
		t.Fatalf("colour %q has no RGB to measure", s)
	}
	if i >= 232 {
		g := uint8(8 + (i-232)*10)
		return color.NRGBA{R: g, G: g, B: g, A: 255}
	}
	i -= 16
	return color.NRGBA{R: cubeLevels[i/36], G: cubeLevels[(i/6)%6], B: cubeLevels[i%6], A: 255}
}

// chipContrast is WCAG's ratio between two chip colours.
func chipContrast(t *testing.T, fg, bg lipgloss.Color) float64 {
	t.Helper()
	lum := func(c lipgloss.Color) float64 {
		r := chipRGB(t, c)
		f := func(v uint8) float64 {
			x := float64(v) / 255
			if x <= 0.03928 {
				return x / 12.92
			}
			return math.Pow((x+0.055)/1.055, 2.4)
		}
		return 0.2126*f(r.R) + 0.7152*f(r.G) + 0.0722*f(r.B)
	}
	a, b := lum(fg), lum(bg)
	if a < b {
		a, b = b, a
	}
	return (a + 0.05) / (b + 0.05)
}

// chipWashes are the five approved mid-tones, one per family. They are the
// look the light theme was signed off with, and a dark canvas is not allowed to
// deepen them — the ink is the only half that moves.
var chipWashes = map[string]lipgloss.Color{
	"subagent": "103", "shell": "137", "edit": "65", "webfetch": "68", "todo": "244",
}

// The row starts with the state mark's own foreground, so the pattern has to
// demand the background too — the first 38;2 in the row is not the chip's.
var chipSGR = regexp.MustCompile(`38;2;(\d+);(\d+);(\d+);48;5;(\d+)m`)

// chipPair reads the ink and the wash back out of a rendered row, so the test
// measures what reaches the screen rather than what the source says about it.
func chipPair(t *testing.T, tool string) (ink, wash lipgloss.Color) {
	t.Helper()
	r := toolLine(&core.ToolPart{Name: tool, State: core.StateDone,
		StartedAt: time.Now(), EndedAt: time.Now()}, "")
	m := chipSGR.FindStringSubmatch(r)
	if m == nil {
		t.Fatalf("%s lost its chip: %q", tool, r)
	}
	n := func(s string) int {
		v, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("%q is not a colour in %q", s, r)
		}
		return v
	}
	return lipgloss.Color(fmt.Sprintf("#%02X%02X%02X", n(m[1]), n(m[2]), n(m[3]))),
		lipgloss.Color(m[4])
}

// inkClose compares two hex inks with one unit of slack per channel: the
// adapter takes a colour through its own conversion and #E4E4E7 has been known
// to come back on the wire as 227;227;231. The look is the same, the assertion
// is not exact.
func inkClose(t *testing.T, a, b lipgloss.Color) bool {
	t.Helper()
	p := func(c lipgloss.Color) [3]uint8 {
		r := chipRGB(t, c)
		return [3]uint8{r.R, r.G, r.B}
	}
	ca, cb := p(a), p(b)
	for i := range ca {
		if ca[i] > cb[i] {
			if ca[i]-cb[i] > 1 {
				return false
			}
		} else if cb[i]-ca[i] > 1 {
			return false
		}
	}
	return true
}

func TestToolChipInkFollowsCanvas(t *testing.T) {
	prev := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	// The chip styles are package state; leave them as an unknown canvas reads.
	defer applyToolChipInk(toolChipInkLight)

	// A light canvas keeps what it has always worn: white on the mid-tone wash.
	applyToolChipInk(themeChipInk("light", false))
	for tool, want := range chipWashes {
		ink, wash := chipPair(t, tool)
		if ink != toolChipInkLight {
			t.Errorf("%s on a light canvas wears %q, want white", tool, ink)
		}
		if wash != want {
			t.Errorf("%s on a light canvas wears wash %q, want the approved %q", tool, wash, want)
		}
	}

	// A dark canvas moves the ink and nothing else.
	for _, name := range []string{"dark", "monokai"} {
		applyToolChipInk(themeChipInk(name, true))
		fg, _, _, ok := themeTerminalColors(name)
		if !ok {
			t.Fatalf("%s has no text ink to compare against", name)
		}
		for tool, want := range chipWashes {
			ink, wash := chipPair(t, tool)
			if ink == toolChipInkLight {
				t.Errorf("%s still paints pure white under %s", tool, name)
			}
			if !inkClose(t, ink, lipgloss.Color(fg)) {
				t.Errorf("%s under %s: ink %q is not the theme's text ink %q", tool, name, ink, fg)
			}
			if wash != want {
				t.Errorf("%s under %s: the wash moved to %q, want the approved %q", tool, name, wash, want)
			}
		}
	}
	// An unnamed theme on a dark terminal has no text colour to borrow; an
	// unthemed light terminal stays at white.
	if got := themeChipInk("", true); got != toolChipInkDark {
		t.Errorf("an unthemed dark canvas takes %q, want the built-in %q", got, toolChipInkDark)
	}
	if got := themeChipInk("", false); got != toolChipInkLight {
		t.Errorf("an unthemed light canvas takes %q, want white", got)
	}

	// Measured, every family on every canvas. The floor is what the trade
	// actually costs — the amber wash under dark's #E4E4E7 is the loosest pair
	// at 2.6:1 — and it is floored rather than tuned away because the wash is
	// the half the user asked to leave alone.
	for _, s := range []struct {
		label string
		dark  bool
	}{
		{"light", false}, {"beige", false}, {"pink", false}, {"dark", true}, {"monokai", true}, {"terminal-dark", true},
	} {
		ink := themeChipInk(s.label, s.dark)
		if s.label == "terminal-dark" {
			ink = toolChipInkDark
		}
		applyToolChipInk(ink)
		seen := map[string]string{}
		for tool, want := range chipWashes {
			gotInk, gotWash := chipPair(t, tool)
			if r := chipContrast(t, gotInk, gotWash); r < 2.5 {
				t.Errorf("%s canvas: %s wears %q on %q at %.2f:1, under the 2.5 floor", s.label, tool, gotInk, gotWash, r)
			}
			if gotWash != want {
				t.Errorf("%s canvas: %s wears %q, want %q", s.label, tool, gotWash, want)
			}
			if other, dup := seen[string(gotWash)]; dup {
				t.Fatalf("%s and %s share one wash (%s)", other, tool, gotWash)
			}
			seen[string(gotWash)] = tool
		}
	}

	// And a switch lands live: the ink changes, the wash does not, so /theme
	// needs no restart and no re-layout.
	applyToolChipInk(themeChipInk("light", false))
	before := toolLine(&core.ToolPart{Name: "webfetch", State: core.StateDone,
		StartedAt: time.Now(), EndedAt: time.Now()}, "")
	applyToolChipInk(themeChipInk("dark", true))
	after := toolLine(&core.ToolPart{Name: "webfetch", State: core.StateDone,
		StartedAt: time.Now(), EndedAt: time.Now()}, "")
	if before == after {
		t.Fatal("the chip ink did not change with the canvas")
	}
	for _, r := range []string{before, after} {
		if !strings.Contains(r, "48;5;68") {
			t.Errorf("the webfetch wash moved: %q", r)
		}
	}
	if !strings.Contains(ansi.Strip(after), "WEBFETCH") {
		t.Error("the name vanished from the dark chip")
	}
}
