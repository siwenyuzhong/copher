package attach

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"copher/internal/core"
)

var pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}

func put(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSniffTrustsBytesNotNames(t *testing.T) {
	cases := map[string][]byte{
		"image/png":  pngBytes,
		"image/jpeg": {0xFF, 0xD8, 0xFF, 0xE0, 'J', 'F', 'I', 'F'},
		"image/gif":  append([]byte("GIF89a"), 1, 2),
		"image/webp": append([]byte("RIFF\x00\x00\x00\x00WEBP"), 1, 2),
	}
	for mime, data := range cases {
		got, ok := Sniff(data)
		if !ok || got != mime {
			t.Fatalf("want %s, got %q (%v)", mime, got, ok)
		}
	}
	if _, ok := Sniff([]byte("just text")); ok {
		t.Fatal("text is not a picture")
	}
	// A file called .png that holds a JPEG is a JPEG, and the provider has to be
	// told which one it is being handed.
	if mime, _ := Sniff([]byte{0xFF, 0xD8, 0xFF, 'x'}); mime != "image/jpeg" {
		t.Fatalf("the header decides the type: %q", mime)
	}
}

func TestReadReturnsAPictureAsBytes(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, "shot.png", pngBytes)
	c := Read(core.Attachment{Type: "image", Path: path}, dir)
	if c.Picture == nil || c.Picture.Mime != "image/png" || string(c.Picture.Bytes) != string(pngBytes) {
		t.Fatalf("a picture should come back as a picture: %+v", c)
	}
	if c.Text != "" {
		t.Fatalf("a picture has no text to inline: %q", c.Text)
	}
}

func TestReadResolvesARelativePathAgainstTheWorkdir(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "note.txt", []byte("hello there"))
	c := Read(core.Attachment{Type: "file", Path: "note.txt"}, dir)
	if c.Text != "hello there" {
		t.Fatalf("a relative path should be found: %q", c.Text)
	}
}

func TestReadPrefersInlineBytesOverAPath(t *testing.T) {
	c := Read(core.Attachment{
		Type: "image",
		Name: "pasted.png",
		Data: base64.StdEncoding.EncodeToString(pngBytes),
		Path: "/does/not/exist.png",
	}, "/does/not/exist")
	if c.Picture == nil || string(c.Picture.Bytes) != string(pngBytes) {
		t.Fatalf("the bytes that arrived should win over a stale path: %+v", c)
	}
}

func TestReadSaysWhatItCouldNotDo(t *testing.T) {
	c := Read(core.Attachment{Type: "file", Path: "/no/such/file.txt"}, "/no/such")
	if c.Note == "" || !strings.Contains(c.Note, "could not be read") {
		t.Fatalf("a missing file has to be reported: %+v", c)
	}
	if c.Text != "" || c.Picture != nil {
		t.Fatal("a failed read contributes nothing else")
	}
	c = Read(core.Attachment{Type: "file", Name: "x.png", Data: "!! not base64 !!"}, "")
	if c.Note == "" || !strings.Contains(c.Note, "base64") {
		t.Fatalf("malformed bytes should be named: %+v", c)
	}
	c = Read(core.Attachment{}, "")
	if c.Note == "" {
		t.Fatal("an attachment carrying neither bytes nor a path should say so")
	}
	if !strings.Contains(c.Note, "An attachment") {
		t.Fatalf("an unnamed attachment still needs a subject: %q", c.Note)
	}
}

func TestReadExtractsPdfTextFromAPath(t *testing.T) {
	dir := t.TempDir()
	body := "BT\n/F1 12 Tf\n72 700 Td\n(text inside the pdf) Tj\nET"
	pdf := "%PDF-1.4\n1 0 obj\n<< /Length 60 >>\nstream\n" + body + "\nendstream\nendobj\n"
	path := put(t, dir, "report.pdf", []byte(pdf))
	c := Read(core.Attachment{Type: "file", Path: path}, dir)
	if !strings.Contains(c.Text, "text inside the pdf") {
		t.Fatalf("the PDF should arrive as its text: %q (%q)", c.Text, c.Note)
	}
}

func TestReadReportsAnUnreadablePdf(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, "scan.pdf", []byte("%PDF-1.4\n1 0 obj\n<< /Length 6 >>\nstream\n012345\nendstream\nendobj\n"))
	c := Read(core.Attachment{Type: "file", Path: path}, dir)
	if !strings.Contains(c.Note, "could not be extracted") || !strings.Contains(c.Note, "scan") {
		t.Fatalf("a PDF with no text should be told, not answered with silence: %q", c.Note)
	}
	if c.Raw != nil {
		t.Fatal("a PDF that contributed nothing also has no text to hand on")
	}
}

// The extracted text is an answer for the model, not the file: a copy handed to the
// tools has to be the bytes that were uploaded, or a PDF arrives as a text file that
// no other tool can do anything with.
func TestRawCarriesTheFileBeforeItWasConverted(t *testing.T) {
	dir := t.TempDir()
	body := "BT\n/F1 12 Tf\n72 700 Td\n(text inside the pdf) Tj\nET"
	pdf := "%PDF-1.4\n1 0 obj\n<< /Length 60 >>\nstream\n" + body + "\nendstream\nendobj\n"
	path := put(t, dir, "report.pdf", []byte(pdf))
	c := Read(core.Attachment{Type: "file", Path: path}, dir)
	if string(c.Raw) != pdf {
		t.Fatalf("the PDF was converted before it was kept: %q", c.Raw)
	}
	if !strings.HasPrefix(string(c.Raw), "%PDF-") || strings.HasPrefix(c.Text, "%PDF-") {
		t.Fatalf("Raw is the file and Text is what was made of it: %q / %q", c.Raw, c.Text)
	}

	nb := put(t, dir, "analysis.ipynb", []byte(`{"cells":[{"cell_type":"code","source":"df.head()"}]}`))
	c = Read(core.Attachment{Type: "file", Path: nb}, dir)
	if !strings.Contains(c.Text, "cell 1") || !strings.Contains(string(c.Raw), `"cells"`) {
		t.Fatalf("the notebook arrived converted in both copies: %q / %q", c.Text, c.Raw)
	}

	c = Read(core.Attachment{Type: "file", Name: "note.txt",
		Data: base64.StdEncoding.EncodeToString([]byte("plain body"))}, dir)
	if string(c.Raw) != "plain body" || c.Text != "plain body" {
		t.Fatalf("a text file should be its own original: %q / %q", c.Text, c.Raw)
	}

	// A picture keeps its bytes in Picture, which is the only place they are needed.
	c = Read(core.Attachment{Type: "image", Name: "pasted.png",
		Data: base64.StdEncoding.EncodeToString(pngBytes)}, dir)
	if c.Raw != nil || c.Picture == nil {
		t.Fatalf("a picture contributes one set of bytes, not two: %+v", c)
	}
}

func TestNotebookBecomesOneLinearDocument(t *testing.T) {
	nb := `{"cells":[
		{"cell_type":"markdown","source":["# Title\n","second line"]},
		{"cell_type":"code","source":"print(1)","outputs":[
			{"output_type":"stream","text":["1\n"]},
			{"output_type":"execute_result","data":{"application/json":{"a":1}}}]},
		{"cell_type":"code","source":"x"}]}`
	out, err := Notebook([]byte(nb))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- cell 1 (markdown) ---", "# Title", "second line",
		"--- cell 2 (code) ---", "print(1)", "output:", "1", `"application json"`[:0] + "{\"a\":1}"} {
		if want != "" && !strings.Contains(out, want) {
			t.Fatalf("the notebook rendering lost %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "--- cell 4") {
		t.Fatal("it invented a cell")
	}
	if _, err := Notebook([]byte("{not json")); err == nil {
		t.Fatal("a broken notebook should be refused")
	}
	if _, err := Notebook([]byte(`{"cells":[]}`)); err == nil {
		t.Fatal("an empty notebook is not something to hand to a model")
	}
}

func TestReadTurnsANotebookPathIntoText(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, "analysis.ipynb", []byte(`{"cells":[{"cell_type":"code","source":"df.head()"}]}`))
	c := Read(core.Attachment{Type: "file", Path: path}, dir)
	if !strings.Contains(c.Text, "df.head()") {
		t.Fatalf("a notebook should read as its cells: %q", c.Text)
	}
}

func TestClipCutsAtARuneBoundaryAndSaysSo(t *testing.T) {
	text := strings.Repeat("é", 200) // two bytes each
	got := Clip(text, "doc.txt", 201)
	if len(got) > 201+40 || !strings.Contains(got, "truncated after 201 bytes") {
		t.Fatalf("the note is missing or the cut is not at the budget: %d", len(got))
	}
	head := got[:strings.Index(got, "\n\n[")]
	if !utf8.ValidString(head) {
		t.Fatalf("the cut split a character: %q", head)
	}
	if Clip("short", "doc.txt", 1000) != "short" {
		t.Fatal("text inside the budget is untouched")
	}
}

func TestMaxTextBytesCapAppliesToADocument(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, "big.txt", []byte(strings.Repeat("a", MaxTextBytes+100)))
	c := Read(core.Attachment{Type: "file", Path: path}, dir)
	if !strings.Contains(c.Text, "truncated after") {
		t.Fatalf("an oversized document should arrive capped: %d bytes", len(c.Text))
	}
}
