package shell

import (
	"strings"
	"testing"
)

func TestSanitizeKeepsWhatPaints(t *testing.T) {
	cases := []string{
		"\x1b[31mred\x1b[0m",
		"\x1b[2J\x1b[H",
		"\x1b[10;20H",
		"\x1b[3d",
		"\x1b[K",
		"\x1b[?25l",
		"\x1b[?1049h",
		"\x1b[?1049l",
		"text\x1b[1;2;3Hmore",
	}
	for _, in := range cases {
		if got := Sanitize(in); got != in {
			t.Fatalf("Sanitize(%q) = %q, want it painted", in, got)
		}
	}
}

func TestSanitizeDropsWhatReachesOutsideTheScreen(t *testing.T) {
	cases := []struct{ in, want string }{
		// A window title is the classic one: the tab a person is looking at is renamed
		// by a program on the far side.
		{"\x1b]0;Copher terminal\x07ready", "ready"},
		{"\x1b]2;title\x1b\\done", "done"},
		// OSC 8 is a hyperlink whose target the renderer may offer to open.
		{"a\x1b]8;;http://evil\x07b\x1b]8;;\x07", "ab"},
		// OSC 52 asks the terminal to write the clipboard.
		{"\x1b]52;c;aGVsbG8=\x07", ""},
		// A DCS can carry a file, and an APC or PM is a private protocol the renderer
		// is expected to understand.
		{"before\x1bP1;2somesystem;file\x1b\\after", "beforeafter"},
		{"\x1b_x\x07\x1b^y\x07", ""},
		// Modes and requests: bracketed paste and mouse tracking change how input is
		// handled, and device attributes make the renderer answer, which is a write.
		{"keep\x1b[?2004hkeep\x1b[?1000hkeep", "keepkeepkeep"},
		{"keep\x1b[c\x1b[5n\x1b[8;24;80tkeep", "keepkeep"},
		{"keep\x1b[4hkeep\x1b[?1hkeep", "keepkeepkeep"},
		// A private mode with subparameters is a different question than the mode alone.
		{"\x1b[?1;2h", ""},
		// C0 that controls the device rather than carrying text. Bell and NUL go; the
		// line breaks a pager uses stay.
		{"a\x00b\ac\nd\re\x0bf", "abc\nd\re\vf"},
		// A two-character escape moves nothing on the grid.
		{"a\x1b7b\x1bc", "ab"},
	}
	for _, c := range cases {
		if got := Sanitize(c.in); got != c.want {
			t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSanitizeCarriesASequenceAcrossChunks(t *testing.T) {
	// A ring is read in 32KB pieces and an escape sequence does not respect the cut.
	f := &Sanitizer{}
	var b strings.Builder
	b.WriteString(f.Feed("first\x1b"))
	b.WriteString(f.Feed("]0;til"))
	b.WriteString(f.Feed("e\x07"))
	b.WriteString(f.Feed("second\x1b[31"))
	b.WriteString(f.Feed("mred"))
	b.WriteString(f.Flush())
	b.WriteString(f.Feed("\x1b[0m end"))
	got := b.String()
	want := "firstsecond\x1b[31mred\x1b[0m end"
	if got != want {
		t.Fatalf("chunked = %q, want %q", got, want)
	}
}

func TestSanitizeDropsAnUnterminatedRun(t *testing.T) {
	// A program that opens a sequence and never ends it must not hold every later byte
	// in a buffer, and must not print the half of it it did send.
	long := "\x1b[" + strings.Repeat("1;", maxCSI+40) + "Hrest"
	if got := Sanitize(long); got != "rest" {
		t.Fatalf("unterminated CSI = %q", got)
	}
	osc := "\x1b]" + strings.Repeat("x", maxStringRun+100) + "tail"
	got := Sanitize(osc)
	// The body past the bound arrives as text, which is the documented trade: the
	// screen loses its tidiness instead of losing the session.
	if strings.Contains(got, "\x1b") || !strings.HasSuffix(got, "tail") {
		t.Fatalf("unterminated OSC = %q", got)
	}
	// A stream that ends mid-sequence is not output either.
	if got := Sanitize("text\x1b[3"); got != "text" {
		t.Fatalf("trailing partial = %q", got)
	}
}

func TestSanitizeLeavesUTF8Alone(t *testing.T) {
	in := "已整理完成，文件保存在 news.md\n"
	if got := Sanitize(in); got != in {
		t.Fatalf("multibyte = %q, want it untouched", got)
	}
	// A colour around it survives, the text does not lose bytes.
	if got := Sanitize("\x1b[32m" + in + "\x1b[0m"); !strings.Contains(got, in) {
		t.Fatalf("coloured multibyte = %q", got)
	}
}

func TestStripSequencesIsPlainText(t *testing.T) {
	in := "\x1b[?1049h\x1b[1;1H\x1b[31mNAME\x1b[0m  CPU\r\nhtop   3.2%\x1b]0;t\x07\n\x00\x1b[K"
	want := "NAME  CPU\r\nhtop   3.2%\n"
	if got := StripSequences(in); got != want {
		t.Fatalf("StripSequences(%q) = %q, want %q", in, got, want)
	}
	// What a model needs survives: the words and the shape of the lines.
	if !strings.Contains(StripSequences(in), "htop") {
		t.Fatal("the program's own output was lost")
	}
}

func TestStripSentinels(t *testing.T) {
	token := "call_1"
	markers := sentinelMarker + token
	in := "line one\n" + markers + ":begin\nthe command's output\n" +
		markers + ":end:0\nline four"
	want := "line one\n\nthe command's output\n\nline four"
	if got := StripSentinels(in); got != want {
		t.Fatalf("StripSentinels = %q, want %q", got, want)
	}

	// A program that printed its last line without a break runs into the marker, and
	// the marker still has to go without taking the text with it.
	glued := "total 8" + markers + ":end:3"
	if got := StripSentinels(glued); got != "total 8" {
		t.Fatalf("glued = %q", got)
	}

	// The echoed command line the far shell prints carries the marker inside a longer
	// line. The marker is ours and goes; the command the person is reading does not.
	echoed := "$ echo " + markers + ":begin; uptime"
	if got := StripSentinels(echoed); got != "$ echo ; uptime" {
		t.Fatalf("echoed = %q", got)
	}

	// Text that merely mentions the prefix is not a marker.
	almost := "grep __CPHER_REMOTE__ log.txt"
	if got := StripSentinels(almost); got != almost {
		t.Fatalf("a near miss was rewritten: %q", got)
	}
	if got := StripSentinels("nothing here"); got != "nothing here" {
		t.Fatalf("plain text = %q", got)
	}
}

func TestStripSentinelsAfterAnsi(t *testing.T) {
	// The two projections are meant to be composed: a remote terminal is colour and
	// markers at once.
	in := "\x1b[1m" + sentinelMarker + "abc:end:1\x1b[0m\nreal line\n"
	want := "\nreal line\n"
	if got := StripSentinels(StripSequences(in)); got != want {
		t.Fatalf("composed = %q, want %q", got, want)
	}
}
