package pdfx

import (
	"bytes"
	"compress/zlib"
	"strings"
	"testing"
)

// doc assembles the smallest file the reader has to cope with: a header and
// content streams with the dictionaries that describe them.
func doc(streams ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	for _, s := range streams {
		sep := strings.Index(s, "\x00")
		dict, body := s, ""
		if sep >= 0 {
			dict, body = s[:sep], s[sep+1:]
		}
		b.WriteString("1 0 obj\n" + dict + "\nstream\n" + body + "\nendstream\nendobj\n")
	}
	return b.Bytes()
}

func zipped(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

const page = `BT
/F1 12 Tf
72 700 Td
(Hello from the PDF) Tj
(second line of text) Tj
ET`

func TestExtractReadsACompressedStream(t *testing.T) {
	out, err := Extract(doc("<< /Filter /FlateDecode /Length 100 >>\x00" + zipped(t, page)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hello from the PDF") || !strings.Contains(out, "second line of text") {
		t.Fatalf("the text did not come back: %q", out)
	}
}

func TestExtractReadsAnUncompressedStream(t *testing.T) {
	out, err := Extract(doc("<< /Length 100 >>\x00" + page))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hello from the PDF") {
		t.Fatalf("a plain stream should be read as it is: %q", out)
	}
}

func TestOneBrokenStreamDoesNotTakeTheOthersDown(t *testing.T) {
	// The second object claims /FlateDecode and holds noise. Reading it is
	// impossible; saying so is not optional, or the missing text looks like a
	// document that never had it.
	out, err := Extract(doc(
		"<< /Filter /FlateDecode /Length 100 >>\x00"+zipped(t, page),
		"<< /Filter /FlateDecode /Length 8 >>\x00not deflate at all"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Hello from the PDF") {
		t.Fatalf("the readable stream was lost: %q", out)
	}
	if !strings.Contains(out, "1 of 2 streams could not be decoded") {
		t.Fatalf("the unreadable stream is not reported: %q", out)
	}
}

func TestAScanIsNamed(t *testing.T) {
	_, err := Extract(doc("<< /Subtype /Image /Width 8 >>\x00" + string([]byte{0, 1, 2, 3, 255, 9})))
	if err == nil || !strings.Contains(err.Error(), "probably a scan") {
		t.Fatalf("a page with no text has to be told as such, got %v", err)
	}
}

func TestEscapesAndOctalsSurvive(t *testing.T) {
	out, err := Extract(doc("<< /Length 60 >>\x00" + `BT
(a\(b\)c \041 end
next) Tj
ET`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "(b)c") {
		t.Fatalf("escaped parentheses were mangled: %q", out)
	}
	if !strings.Contains(out, "!") {
		t.Fatalf(`\041 should become "!": %q`, out)
	}
}

func TestACompressedStreamDoesNotInheritThePreviousFilter(t *testing.T) {
	// A plain object that follows a compressed one is plain. Reading the filter out
	// of the neighbouring dictionary would inflate bytes that were never inflated
	// and lose the text without a word about it.
	out, err := Extract(doc(
		"<< /Filter /FlateDecode /Length 100 >>\x00"+zipped(t, page),
		"<< /Length 20 >>\x00BT (plain text here) Tj ET"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "plain text here") {
		t.Fatalf("the second stream was treated as compressed: %q", out)
	}
}

func TestRejectsWhatIsNotAByteStreamAtAll(t *testing.T) {
	if _, err := Extract([]byte("<html>not a pdf</html>")); err == nil ||
		!strings.Contains(err.Error(), "does not begin with the PDF header") {
		t.Fatalf("a non-PDF should be refused: %v", err)
	}
	if _, err := Extract([]byte("%PDF-1.4\nno streams here\n")); err == nil ||
		!strings.Contains(err.Error(), "no content streams") {
		t.Fatalf("a header with nothing in it should be refused: %v", err)
	}
}

func TestNormaliseKeepsOneLinePerTextObject(t *testing.T) {
	got := normalise("  hello \n\n   world  \n\n\n")
	if got != "hello\nworld" {
		t.Fatalf("blank and padded lines should collapse: %q", got)
	}
}
