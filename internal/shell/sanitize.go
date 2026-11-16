package shell

import (
	"regexp"
	"strings"
)

// A remote program writes into a terminal that is not its own. Half of what it
// writes is content and half is instructions for the thing doing the drawing, and
// the two arrive interleaved in one stream.
//
// The distinction that matters is not escape versus plain text: colour, cursor
// movement and erasure are what make a monitor like htop look live, and taking them
// out would hand a person a screen that appears broken in exchange for nothing. What
// is worth refusing is the sequences that reach outside the drawing — a window title,
// a hyperlink, the clipboard, a file — and the ones that ask the terminal to report
// something back, because a reply is a way to write into a machine's input.
//
// So the rule on a control sequence's final byte is a whitelist: a private mode
// survives only if it moves the screen or the cursor, and everything else is dropped.
// The projection meant for a model uses the same walk with no survivors, since colour
// carries it no information and a redrawn progress bar is one line a hundred times
// over.

// States of the walk.
const (
	stIdle = iota
	stEsc
	stCSI
	stString // an OSC/DCS/APC body being discarded
	stStringEsc
)

// drawnFinal are the CSI final bytes that only move what is already on the screen:
// cursor movement and positioning, erase, insert and delete, scroll, select graphic
// rendition, and save and restore of the cursor.
//
// Absent on purpose: "h" and "l" switch modes, "t" is a window operation, "g" clears
// tabs, and "c" and "n" make the terminal answer a question — a device attributes
// response is a renderer writing bytes back, which is the one thing a stream arriving
// from another machine must not arrange for.
const drawnFinal = "@ABDEFGHfJKLMmPrsSudX"

// privateDrawn are the DEC private modes that change the grid rather than the
// behaviour of whatever reads it: the alternate screens and the cursor's visibility.
// Bracketed paste, mouse reporting and modified key encodings are not in the list —
// they are how a remote program arranges to be handed input.
var privateDrawn = map[string]bool{"25": true, "47": true, "1047": true, "1049": true}

// maxCSI bounds a control sequence's parameter run, and maxStringRun a discarded
// string body. A program that never ends either is a way to make a filter hold bytes
// for ever.
const (
	maxCSI       = 128
	maxStringRun = 4096
)

// drawnSequence decides whether a finished CSI only paints. `body` is everything
// between the introducer and the final byte.
func drawnSequence(final byte, body string) bool {
	if strings.ContainsAny(body, "?><") {
		// A private sequence. The mode is the digits between the introducer and the
		// final byte; subparameters are refused, because "1;2" asks a different question
		// than "1" and no drawn mode needs one.
		if strings.ContainsRune(body, ';') {
			return false
		}
		mode := strings.Trim(body, "?<>")
		return (final == 'h' || final == 'l') && privateDrawn[mode]
	}
	return strings.IndexByte(drawnFinal, final) >= 0
}

// scanner walks a byte stream in chunks, holding back the part of a control sequence
// that has not arrived yet. A terminal's ring is read 32KB at a time and a sequence
// has no respect for that boundary.
type scanner struct {
	state    int
	pending  []byte
	overflow bool
	// keep decides whether a finished CSI survives. It is nil for the walk that takes
	// every sequence out.
	keep func(final byte, body string) bool
	out  []byte
}

func (s *scanner) reset() { s.state, s.pending, s.overflow = stIdle, s.pending[:0], false }

func (s *scanner) feed(chunk string) {
	for i := 0; i < len(chunk); i++ {
		b := chunk[i]
		switch s.state {
		case stIdle:
			switch {
			case b == 0x1b:
				s.pending = append(s.pending[:0], b)
				s.state = stEsc
			case b == 0x18 || b == 0x1a:
				// CAN and SUB abort whatever is in flight and are not content.
			case b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\b' && b != 0x0b && b != 0x0c:
				// Bell, shift in and out, NUL: these control the device rather than carry
				// text, and a NUL is a byte no renderer can show. Vertical tab and form
				// feed are line breaks a pager uses, so they stay.
			case b == 0x7f:
				// Delete is a key, not a command, and nothing here moves under it.
			default:
				s.out = append(s.out, b)
			}
		case stEsc:
			s.pending = append(s.pending, b)
			switch b {
			case '[':
				s.state = stCSI
			case ']', 'P', '_', '^', 'X':
				// Operating system, device control, application program, privacy and
				// message strings. These are the ones that carry a title, a hyperlink, a
				// clipboard write or a file, and none of them draw.
				s.reset()
				s.state = stString
			case 0x1b:
				// A doubled escape: the first one started nothing.
				s.pending = s.pending[:1]
			default:
				// A two-character form — save cursor, alternate charset, keypad — or
				// noise. None of them move the grid being painted.
				s.reset()
			}
		case stCSI:
			if len(s.pending) < maxCSI {
				s.pending = append(s.pending, b)
			} else {
				// The parameter run is longer than any sequence a renderer honours. Stop
				// collecting it but keep looking for the byte that ends it, so the
				// parameters cannot be handed back to the caller as text.
				s.overflow = true
			}
			if b >= 0x40 && b <= 0x7e {
				// The parameter run is everything between the introducer and the final
				// byte, which is itself already in the buffer.
				body := ""
				if len(s.pending) > 3 {
					body = string(s.pending[2 : len(s.pending)-1])
				}
				if s.keep != nil && !s.overflow && s.keep(b, body) {
					s.out = append(s.out, s.pending...)
				}
				s.reset()
				continue
			}
		case stString:
			switch {
			case b == 0x07: // BEL terminates
				s.reset()
			case b == 0x1b:
				// The other terminator is escape-backslash, and the backslash has to be
				// seen before anything is decided.
				s.state = stStringEsc
			case len(s.pending) >= maxStringRun:
				// The string is never terminated. Abandon it rather than swallow the
				// rest of the session: a program that opens an OSC and drops the
				// terminator would otherwise silence the screen for good, and the
				// handful of body bytes that now arrive as text is the cheaper failure.
				s.reset()
			default:
				s.pending = append(s.pending, b)
			}
		case stStringEsc:
			if b == '\\' {
				s.reset()
				continue
			}
			// Escape followed by anything else begins a new sequence inside a string
			// being discarded, so keep discarding from here.
			s.state = stString
		}
	}
}

// flush ends the stream. A sequence still open when the program died is not something
// a renderer can act on, so it is dropped rather than guessed at.
func (s *scanner) flush() { s.reset() }

// Sanitizer turns another machine's terminal output into the bytes a terminal may act
// on: the drawing survives, the requests do not. Its zero value is ready to use.
type Sanitizer struct{ sc scanner }

// Feed returns the part of chunk that is safe to hand to a renderer.
func (f *Sanitizer) Feed(chunk string) string {
	f.sc.keep = drawnSequence
	f.sc.out = f.sc.out[:0]
	f.sc.feed(chunk)
	return string(f.sc.out)
}

// Flush ends the stream and returns nothing: a half-sequence is not output.
func (f *Sanitizer) Flush() string {
	f.sc.flush()
	return ""
}

// Sanitize filters a whole stream in one call.
func Sanitize(s string) string {
	f := &Sanitizer{}
	return f.Feed(s) + f.Flush()
}

// StripSequences takes out every control sequence and control character, keeping text,
// tabs and line breaks. It is the projection a model reads.
func StripSequences(s string) string {
	sc := scanner{}
	sc.feed(s)
	sc.flush()
	return string(sc.out)
}

// sentinelLine matches a whole line that is one of the two boundary markers a remote
// command is asked to print; sentinelInline is the same token glued to the end of a
// line by a program that printed no break of its own.
var (
	sentinelLine   = regexp.MustCompile(`^\s*` + regexp.QuoteMeta(sentinelMarker) + `[A-Za-z0-9_-]{1,64}:(begin|end(:\d{1,10})?)\s*$`)
	sentinelInline = regexp.MustCompile(regexp.QuoteMeta(sentinelMarker) + `[A-Za-z0-9_-]{1,64}:(begin|end(:\d{1,10})?)`)
)

// StripSentinels removes the command-boundary markers from a projection meant for a
// model.
//
// A marker is ours and not the program's: it is what the far shell was told to echo so
// an exit status could be recovered. It stays in the raw stream, where it is the
// evidence that a command had a boundary at all, and a model that reads it back is
// shown its own bookkeeping instead of the server's output.
func StripSentinels(s string) string {
	if !strings.Contains(s, sentinelMarker) {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if sentinelLine.MatchString(line) {
			lines[i] = ""
			continue
		}
		lines[i] = sentinelInline.ReplaceAllString(line, "")
	}
	return strings.Join(lines, "\n")
}
