// Package pdfx pulls what text there is out of a PDF.
//
// The scope is deliberately small and stated in the output rather than hidden:
// only uncompressed and /FlateDecode content streams are read, only the text
// operators a generator actually emits are understood, and no font is decoded.
// That means a page whose text is drawn with an embedded subset font using a
// custom CID mapping can come back as glyph indexes instead of words, and a
// scanned page comes back as nothing at all. Those are properties of the file, not
// of a bug to fix here, and a reader who knows the difference is better served
// than one handed a confident-looking mistranscription.
package pdfx

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxInflatedBytes caps how much one stream is allowed to expand to, so a file
// built to exhaust memory only gets the cap.
const MaxInflatedBytes = 32 << 20

// Extract returns the text of a PDF, best effort. The note it appends says which
// parts of the file could not be read, so an empty answer is never mistaken for an
// empty document.
func Extract(data []byte) (string, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return "", errors.New("the file does not begin with the PDF header")
	}
	var b strings.Builder
	streams := list(data)
	unread := 0
	for _, s := range streams {
		if !s.decoded {
			unread++
			continue
		}
		text, ok := contentText(s.body)
		if !ok {
			continue
		}
		if text == "" {
			continue
		}
		b.WriteString(text)
		b.WriteString("\n")
	}
	if len(streams) == 0 {
		return "", errors.New("no content streams were found in the file")
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "", fmt.Errorf("the file holds %d stream(s) but no text could be read from them; "+
			"it is probably a scan or uses font encodings this reader does not decode", len(streams))
	}
	if unread > 0 {
		out += fmt.Sprintf("\n\n[ %d of %d streams could not be decoded ]", unread, len(streams))
	}
	return out, nil
}

// stream is one decompressed stream body together with the flag saying whether it
// could be read at all.
type stream struct {
	body    []byte
	decoded bool
}

// list walks the raw bytes and returns every stream body, inflating the ones whose
// dictionary claims /FlateDecode. A body that will not inflate is returned with
// decoded false so the caller can say so instead of pretending it was empty.
func list(data []byte) []stream {
	var out []stream
	pos := 0
	for {
		i := bytes.Index(data[pos:], []byte("stream"))
		if i < 0 {
			return out
		}
		start := pos + i + len("stream")
		// The header ends with either CRLF or LF before the first content byte.
		for start < len(data) && (data[start] == '\r' || data[start] == '\n') {
			start++
		}
		end := bytes.Index(data[start:], []byte("endstream"))
		if end < 0 {
			return out
		}
		body := trimEOL(data[start : start+end])
		// The dictionary that owns this stream sits in the bytes just before it, so
		// only that window is worth searching for a filter — and the window has to
		// stop at the previous stream, or one compressed object would make every
		// plain one after it look compressed.
		compressed := bytes.Contains(dictionary(data, start), []byte("/FlateDecode"))
		pos = start + end + len("endstream")
		if compressed {
			if inflated, err := inflate(body); err == nil {
				out = append(out, stream{body: inflated, decoded: true})
				continue
			}
			out = append(out, stream{decoded: false})
			continue
		}
		out = append(out, stream{body: body, decoded: true})
	}
}

// dictionary returns the bytes that own the stream starting at `at`: the window
// before it, cut at the previous stream so a filter named by an earlier object is
// not mistaken for this one's.
func dictionary(data []byte, at int) []byte {
	lo := at - 4096
	if lo < 0 {
		lo = 0
	}
	head := data[lo:at]
	if i := bytes.LastIndex(head, []byte("endstream")); i >= 0 {
		head = head[i+len("endstream"):]
	}
	return head
}

func trimEOL(b []byte) []byte {
	return bytes.TrimRight(bytes.TrimLeft(b, "\r\n"), "\r\n")
}

func inflate(body []byte) ([]byte, error) {
	// zlib-wrapped deflate is the usual case; a bare deflate stream is the fallback.
	var r io.Reader
	if len(body) >= 2 && body[0] == 0x78 {
		zr, err := zlib.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		r = zr
	} else {
		fr := flate.NewReader(bytes.NewReader(body))
		defer fr.Close()
		r = fr
	}
	out, err := io.ReadAll(io.LimitReader(r, MaxInflatedBytes))
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil
}

// contentText recognises the text-showing operators of a content stream. ok is
// false when the bytes are not a content stream at all, such as an image.
func contentText(s []byte) (text string, ok bool) {
	if !bytes.Contains(s, []byte("Tj")) && !bytes.Contains(s, []byte("TJ")) &&
		!bytes.Contains(s, []byte("T*")) && !bytes.Contains(s, []byte("Td")) {
		return "", false
	}
	var b strings.Builder
	inString := false
	esc := false
	octal := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inString:
			switch {
			case esc:
				esc = false
				switch c {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case 'b':
					b.WriteByte('\b')
				case 'f':
					b.WriteByte('\f')
				case '(', ')', '\\':
					b.WriteByte(c)
				default:
					// An escaped digit is the start of an octal byte value; PDF text is
					// Latin-1 before any CMap, so writing the byte back is all that is known.
					if c >= '0' && c <= '7' {
						octal = int(c - '0')
						for n := 0; n < 2 && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '7'; n++ {
							i++
							octal = octal*8 + int(s[i]-'0')
						}
						b.WriteByte(byte(octal & 0xFF))
					} else {
						b.WriteByte(c)
					}
				}
			case c == '\\':
				esc = true
			case c == ')':
				inString = false
			default:
				b.WriteByte(c)
			}
		case c == '(':
			// One space per string keeps the words a TJ array separates from becoming
			// one long run-on token.
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			inString = true
		case c == '\n' || c == '\r':
			// Line-drawing operators put one statement on each line, and a text
			// object that spans lines is only readable if the breaks survive.
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
		}
	}
	return normalise(b.String()), true
}

// normalise collapses the whitespace the operator plumbing leaves behind: one space
// per string, one break per line, no runs of either.
func normalise(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
