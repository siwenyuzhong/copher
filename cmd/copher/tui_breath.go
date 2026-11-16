package main

import (
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// The turn's heartbeat is a row of small squares breathing in place. It
// replaced a saucer: a brand mark shrunk into a cell grid either shows nothing
// at the emoji's two cells or needs three rows of chrome before it is
// recognisable, and the heartbeat is one line of status, not a picture. Squares
// carry the same news with no artwork at all — the row is alive because its
// shade moves, and that is the whole claim a heartbeat has to make.
//
// A cell of space between the squares is what makes them read as several small
// boxes instead of one bar; the row is still a fixed breathWidth cells wide, so
// the phase words beside it never slide.
//
// The shades walk between the page's ink and its canvas, so the breath reads as
// a light/dark rhythm on a dark, light or monokai page instead of a coloured
// badge on one of them. plateDark follows the page (applyInputPlate sets it at
// boot and /theme swaps it live); the two ramps below are the same breath in
// the two inks. Neither ramp dips all the way into its canvas: the dim end is
// lifted far enough to stay visible on #121417 and on monokai's #272822, so no
// square blinks out and the row never looks broken for a frame.
//
// breathPeriod is the length of one in-and-out breath in spinner ticks; the
// wave runs one full cycle across the row, so the band of light travels while
// the whole row swells and fades.
const (
	breathSquares = 6
	breathWidth   = 2*breathSquares - 1
	breathPeriod  = 24
)

var (
	breathRampDark = []lipgloss.Color{
		"#4E4E57", "#74747F", "#9C9CA7", "#C7C7CE", "#F2F2F4",
	}
	breathRampLight = []lipgloss.Color{
		"#B9B9C2", "#8E8E99", "#63636D", "#38383F", "#121215",
	}
)

// breathRow paints the row at one instant of the breath. Every square takes a
// sine phase offset by its place in the row, so neighbouring squares differ by
// a step of the wave rather than the whole row blinking in unison. The width is
// always breathWidth, which keeps the phase words beside it from sliding.
func breathRow(ticks int) string {
	ramp := breathRampLight
	if plateDark {
		ramp = breathRampDark
	}
	last := float64(len(ramp) - 1)
	var b strings.Builder
	for i := 0; i < breathSquares; i++ {
		if i > 0 {
			b.WriteString(" ")
		}
		phase := 2 * math.Pi * (float64(ticks)/float64(breathPeriod) - float64(i)/float64(breathSquares))
		v := 0.5 + 0.5*math.Sin(phase)
		ink := ramp[int(math.Round(v*last))]
		b.WriteString(lipgloss.NewStyle().Foreground(ink).Render("█"))
	}
	return b.String()
}
