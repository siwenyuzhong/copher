//go:build unix

package main

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

// probeDarkBackground asks the terminal for its background colour and reads the
// reply itself, consuming every byte of it. It runs once, before bubbletea takes
// over stdin, so nothing it reads can reach the composer.
//
// termenv's reader is why this exists: it stops at the ESC of an ST terminator
// (leaving the trailing '\' in the buffer), gives up on replies longer than 25
// bytes, and aborts if the cursor report arrives before the colour. Terminal.app
// answers with ST and four-digit components, so the leftover typed itself into
// the input box as "11;rgb:…". Reading the whole exchange here leaves nothing
// behind, in raw mode so the reply is not echoed onto the screen either.
func probeDarkBackground() bool {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(uintptr(fd)) {
		return false
	}
	state, err := term.MakeRaw(uintptr(fd))
	if err != nil {
		return false
	}
	defer term.Restore(uintptr(fd), state)

	// OSC 11 asks for the background; the cursor report is the sentinel every
	// terminal answers even when it ignores the colour question.
	_, _ = os.Stdout.WriteString("\x1b]11;?\x1b\\\x1b[6n")

	var buf []byte
	var one [1]byte
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		var rs unix.FdSet
		rs.Set(fd)
		tv := unix.NsecToTimeval(int64(time.Until(deadline)))
		n, err := unix.Select(fd+1, &rs, nil, nil, &tv)
		if err != nil || n <= 0 {
			break
		}
		if _, err := unix.Read(fd, one[:]); err != nil {
			break
		}
		buf = append(buf, one[0])
		if dark, ok := bgFromReply(buf); ok {
			return dark
		}
	}
	dark, _ := bgFromReply(buf)
	return dark
}

// bgFromReply reports the shade only once the buffer holds a complete OSC 11
// colour and the cursor report, so the caller has consumed the whole exchange
// and neither half can leak onward into the program's input.
func bgFromReply(buf []byte) (dark bool, ok bool) {
	s := string(buf)
	i := strings.Index(s, "\x1b]11;")
	if i < 0 {
		return false, false
	}
	rest := s[i+5:]
	end := -1
	if j := strings.IndexByte(rest, '\x07'); j >= 0 {
		end = j
	}
	if j := strings.Index(rest, "\x1b\\"); j >= 0 && (end < 0 || j < end) {
		end = j
	}
	if end < 0 {
		return false, false
	}
	// The cursor report is the only thing carrying an uppercase R, so its
	// presence alongside an ESC[ means the sentinel has fully arrived.
	if !strings.Contains(s, "\x1b[") || !strings.ContainsRune(s, 'R') {
		return false, false
	}
	return bgIsDark(rest[:end]), true
}

// bgIsDark reads "rgb:RRRR/GGGG/BBBB" (one to four hex digits per channel) and
// returns whether HSL lightness — the same measure termenv uses — is under half.
func bgIsDark(color string) bool {
	parts := strings.Split(strings.TrimPrefix(color, "rgb:"), "/")
	if len(parts) != 3 {
		return false
	}
	var v [3]float64
	for i, p := range parts {
		if p == "" || len(p) > 4 {
			return false
		}
		n, err := strconv.ParseUint(p, 16, 32)
		if err != nil {
			return false
		}
		v[i] = float64(n) / float64(uint64(1)<<uint(4*len(p))-1)
	}
	hi, lo := v[0], v[0]
	for _, x := range v[1:] {
		if x > hi {
			hi = x
		}
		if x < lo {
			lo = x
		}
	}
	return (hi+lo)/2 < 0.5
}
