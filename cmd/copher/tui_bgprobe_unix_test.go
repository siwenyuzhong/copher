//go:build unix

package main

import "testing"

// The probe must read the whole reply, not just the part termenv's reader could
// stomach: an ST terminator (Terminal.app), a BEL terminator, four-digit colour
// components, and the cursor report in either order. Anything less left bytes in
// the buffer that bubbletea then typed into the composer.
func TestBGProbeConsumesEveryReplyShape(t *testing.T) {
	cases := []struct {
		name string
		buf  string
		dark bool
		ok   bool
	}{
		{"bel dark", "\x1b]11;rgb:0000/0000/0000\x07\x1b[1;1R", true, true},
		{"st dark", "\x1b]11;rgb:1c1c/1c1c/1c1c\x1b\\\x1b[1;1R", true, true},
		{"bel light", "\x1b]11;rgb:ffff/ffff/ffff\x07\x1b[1;1R", false, true},
		{"st light", "\x1b]11;rgb:faf9/ffff/f5f0\x1b\\\x1b[1;1R", false, true},
		{"cursor first", "\x1b[1;1R\x1b]11;rgb:0000/0000/0000\x07", true, true},
		{"two digit", "\x1b]11;rgb:00/00/00\x07\x1b[1;1R", true, true},
		{"no terminator yet", "\x1b]11;rgb:0000/0000/0000", false, false},
		{"no cursor report yet", "\x1b]11;rgb:0000/0000/0000\x07", false, false},
		{"no colour at all", "\x1b[1;1R", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dark, ok := bgFromReply([]byte(c.buf))
			if ok != c.ok || (ok && dark != c.dark) {
				t.Fatalf("bgFromReply(%q) = %v,%v want %v,%v", c.buf, dark, ok, c.dark, c.ok)
			}
		})
	}
}

func TestBGIsDarkLightness(t *testing.T) {
	cases := []struct {
		color string
		dark  bool
	}{
		{"rgb:0000/0000/0000", true},
		{"rgb:ffff/ffff/ffff", false},
		{"rgb:1c1c/1c1c/1c1c", true},
		{"rgb:80/80/80", false}, // lightness exactly half is not dark
		{"rgb:7f/7f/7f", true},
		{"rgb:ffff/0000/0000", false}, // pure red, lightness 0.5
		{"nonsense", false},
		{"rgb:gggg/0000/0000", false},
		{"rgb:0000/0000", false},
	}
	for _, c := range cases {
		if got := bgIsDark(c.color); got != c.dark {
			t.Fatalf("bgIsDark(%q) = %v want %v", c.color, got, c.dark)
		}
	}
}
