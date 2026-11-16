// Package attach turns the files a prompt carries into what a model can read:
// pictures stay pictures, documents come back as text.
package attach

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"copher/internal/core"
	"copher/internal/pdfx"
)

// The bounds here are stated instead of discovered: a provider that refuses a
// request full of pictures is a much worse failure than one prompt that says which
// attachment was dropped.
const (
	// MaxImageBytes is the largest picture one attachment may carry.
	MaxImageBytes = 20 << 20
	// MaxImages is how many pictures one prompt may carry.
	MaxImages = 8
	// MaxTextBytes is the largest document read as text.
	MaxTextBytes = 200 << 10
)

// Picture is one image, still as bytes: who carries them to the model decides
// whether they are stored, inlined, or encoded, so they are not encoded here.
type Picture struct {
	Mime  string
	Bytes []byte
}

// Content is what one attachment contributed to a prompt.
type Content struct {
	// Text is inlined into the prompt. It is empty for a picture.
	Text string
	// Picture is non-nil when the model is supposed to look at the bytes rather
	// than read them.
	Picture *Picture
	// Raw is the file as it arrived, before any of the conversions above: the text
	// of a PDF is what an extractor made of it, and a copy handed to the tools has
	// to be the original. Nil wherever there is no text to have carried.
	Raw []byte
	// Note records something the reader should know about this attachment, such as
	// a picture that was too large to send.
	Note string
}

// Sniff names the MIME type of a picture from its leading bytes, which is the only
// honest way to find out: a file called .png that holds a JPEG is a JPEG.
func Sniff(data []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", true
	case len(data) > 2 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg", true
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif", true
	case len(data) > 12 && bytes.HasPrefix(data, []byte("RIFF")) &&
		bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp", true
	}
	return "", false
}

// Read decides what a model should see of one attachment. workdir resolves a
// relative path; the returned Content never holds bytes that were not readable.
func Read(a core.Attachment, workdir string) Content {
	name := a.Name
	if name == "" {
		name = a.Path
	}
	data, err := bytesOf(a, workdir)
	if err != nil {
		return Content{Note: fmt.Sprintf("%s could not be read: %s", displayName(name), err)}
	}
	if mime, ok := Sniff(data); ok {
		if len(data) > MaxImageBytes {
			return Content{Note: fmt.Sprintf("%s is a %s of %d bytes, over the %d byte image limit",
				displayName(name), mime, len(data), MaxImageBytes)}
		}
		return Content{Picture: &Picture{Mime: mime, Bytes: data}}
	}
	switch {
	case strings.EqualFold(filepath.Ext(name), ".pdf") || bytes.HasPrefix(data, []byte("%PDF-")):
		text, err := pdfx.Extract(data)
		if err != nil {
			return Content{Note: fmt.Sprintf("%s is a PDF whose text could not be extracted: %s",
				displayName(name), err)}
		}
		return Content{Text: clip(text, name), Raw: data}
	case strings.EqualFold(filepath.Ext(name), ".ipynb"):
		text, err := Notebook(data)
		if err != nil {
			return Content{Note: fmt.Sprintf("%s is not a readable notebook: %s", displayName(name), err)}
		}
		return Content{Text: clip(text, name), Raw: data}
	default:
		if len(data) > MaxTextBytes {
			return Content{Text: clip(string(data), name), Raw: data,
				Note: fmt.Sprintf("%s truncated to %d bytes", displayName(name), MaxTextBytes)}
		}
		return Content{Text: string(data), Raw: data}
	}
}

// bytesOf collects the attachment's bytes from whichever source carries them:
// inline base64 first, then the text the caller already read, then the path.
func bytesOf(a core.Attachment, workdir string) ([]byte, error) {
	if a.Data != "" {
		data, err := base64.StdEncoding.DecodeString(a.Data)
		if err != nil {
			return nil, fmt.Errorf("its base64 payload is malformed: %w", err)
		}
		return data, nil
	}
	if a.Text != "" {
		return []byte(a.Text), nil
	}
	if a.Path == "" {
		return nil, errors.New("it carries neither bytes nor a path")
	}
	path := filepath.Clean(a.Path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(workdir, path)
	}
	// A cap of one byte more than the largest thing any attachment may be turns an
	// oversized file into a stated fact rather than a silent cut.
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(MaxImageBytes)+1))
	if err != nil {
		return nil, err
	}
	return data, nil
}

func displayName(name string) string {
	if name == "" {
		return "An attachment"
	}
	if len(name) > 80 {
		return name[:80] + "…"
	}
	return name
}

// Clip keeps text inside a byte budget, cutting at a rune boundary so a document
// that ends mid-emoji does not arrive as replacement characters. The note says how
// much was left off rather than pretending the document ended where the cut fell.
func Clip(text, name string, budget int) string {
	if len(text) <= budget {
		return text
	}
	cut := budget
	for cut > 0 && text[cut]&0xC0 == 0x80 {
		cut--
	}
	return text[:cut] + fmt.Sprintf("\n\n[ %s truncated after %d bytes ]", displayName(name), budget)
}

func clip(text, name string) string { return Clip(text, name, MaxTextBytes) }

// Notebook renders a Jupyter notebook as the linear document a model can read:
// markdown, then each code cell with the text it produced.
func Notebook(data []byte) (string, error) {
	var nb struct {
		Cells []struct {
			CellType string          `json:"cell_type"`
			Source   json.RawMessage `json:"source"`
			Outputs  []struct {
				OutputType string                     `json:"output_type"`
				Text       json.RawMessage            `json:"text"`
				Data       map[string]json.RawMessage `json:"data"`
			} `json:"outputs"`
		} `json:"cells"`
	}
	if err := json.Unmarshal(data, &nb); err != nil {
		return "", err
	}
	var b strings.Builder
	for i, c := range nb.Cells {
		fmt.Fprintf(&b, "\n--- cell %d (%s) ---\n%s\n", i+1, c.CellType, text(c.Source))
		for _, o := range c.Outputs {
			if t := text(o.Text); t != "" {
				fmt.Fprintf(&b, "output:\n%s\n", t)
				continue
			}
			for _, key := range []string{"text/plain", "text/html", "application/json"} {
				if raw, ok := o.Data[key]; ok {
					fmt.Fprintf(&b, "output (%s):\n%s\n", key, text(raw))
					break
				}
			}
		}
	}
	if b.Len() == 0 {
		return "", errors.New("the notebook has no cells")
	}
	return b.String(), nil
}

// text accepts both spellings a notebook uses for a string field: one string, or
// the list of lines ipynb writes out.
func text(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var lines []string
	if err := json.Unmarshal(raw, &lines); err == nil {
		return strings.Join(lines, "")
	}
	// A cell output can hold a structure instead of text; showing its JSON is more
	// useful to a model than dropping it.
	return string(raw)
}
