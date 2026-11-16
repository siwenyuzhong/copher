package main

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// pager is the transcript window.
//
// The bubbles viewport it replaces takes the whole transcript as one string and,
// on every call, re-splits it and measures the width of every line it ever held
// (it keeps the longest for a horizontal scroll this app never does). A frame asks
// for that once per stream chunk, once per drag and once per notice, so the cost
// of a keypress grew with the length of the session: ~10ms at three thousand
// history lines, on a path that only ever shows about thirty of them.
//
// render() already has the lines, so this takes them directly and slices the rows
// it displays. The scroll state is the same arithmetic the viewport used:
// YOffset counts content lines from the top, and the bottom is the last window
// that still fills the screen.
type pager struct {
	Width  int
	Height int

	// YOffset is the first content line of the window.
	YOffset int
	lines   []string
}

// maxYOffset is the largest offset that still fills the window, or 0 when the
// transcript is shorter than the screen.
func (p *pager) maxYOffset() int {
	return max(0, len(p.lines)-p.Height)
}

// AtBottom reports whether the window already shows the last line.
func (p *pager) AtBottom() bool {
	return p.YOffset >= p.maxYOffset()
}

// GotoBottom moves the window to the newest line.
func (p *pager) GotoBottom() { p.SetYOffset(p.maxYOffset()) }

// SetYOffset clamps the scroll position into the transcript.
func (p *pager) SetYOffset(n int) {
	p.YOffset = min(max(0, n), p.maxYOffset())
}

// SetLines replaces the content. A position that no longer exists — because the
// transcript shrank under it, or because the window got taller — falls back to the
// newest lines, which is what the user was looking at before.
func (p *pager) SetLines(lines []string) {
	p.lines = lines
	if p.YOffset > p.maxYOffset() {
		p.GotoBottom()
	}
}

// ScrollUp moves the window back n lines.
func (p *pager) ScrollUp(n int) {
	if n > 0 {
		p.SetYOffset(p.YOffset - n)
	}
}

// ScrollDown moves the window forward n lines.
func (p *pager) ScrollDown(n int) {
	if n > 0 {
		p.SetYOffset(p.YOffset + n)
	}
}

// PageUp scrolls back one screenful.
func (p *pager) PageUp() { p.ScrollUp(p.Height) }

// PageDown scrolls forward one screenful.
func (p *pager) PageDown() { p.ScrollDown(p.Height) }

// View draws the visible rows, padded to the window: a short transcript leaves
// blank rows below and a row wider than the terminal is cut rather than wrapped,
// because a wrapped row would add a line to the frame and move everything the
// mouse coordinates are mapped against.
func (p pager) View() string {
	h := max(0, p.Height)
	top := min(max(0, p.YOffset), len(p.lines))
	bottom := min(top+h, len(p.lines))
	st := lipgloss.NewStyle().
		Width(p.Width).
		Height(h).
		MaxHeight(h).
		MaxWidth(p.Width)
	if bodyInk != "" {
		// Rows the transcript already coloured keep their colour; this is the ink
		// for the rows that came from anywhere else — help text, a file with no
		// syntax in it — which on a dark canvas would otherwise be black.
		st = st.Foreground(lipgloss.Color(bodyInk))
	}
	return st.Render(strings.Join(p.lines[top:bottom], "\n"))
}
