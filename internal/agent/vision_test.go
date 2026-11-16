package agent

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/attach"
	"copher/internal/blob"
	"copher/internal/core"
)

// png is the smallest honest picture: a header the sniffer recognises and bytes
// that can be checked after a round trip.
var png = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 's', 'o', 'm', 'e', ' ', 'b', 'y', 't', 'e', 's'}

func writeFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPicturePartKeepsAFileWhereItLies(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "shot.png", png)
	blobs := blob.New(filepath.Join(dir, "blobs"))
	e := &Engine{blob: blobs}

	part, err := e.picturePart(core.Attachment{Path: path, Name: path}, dir, attach.Picture{Mime: "image/png", Bytes: png})
	if err != nil {
		t.Fatal(err)
	}
	if part.Type != core.PartFile || part.Mime != "image/png" || part.URL != path {
		t.Fatalf("a file the user pointed at should be referenced, not copied: %+v", part)
	}
	if _, err := os.Stat(blobs.Dir()); err == nil {
		t.Fatal("a file that was referenced should not have been copied into the blob store")
	}
}

func TestPicturePartStoresBytesThatArrivedInline(t *testing.T) {
	dir := t.TempDir()
	blobs := blob.New(filepath.Join(dir, "blobs"))
	e := &Engine{blob: blobs}
	a := core.Attachment{Data: base64.StdEncoding.EncodeToString(png), Name: "pasted.png"}

	part, err := e.picturePart(a, dir, attach.Picture{Mime: "image/png", Bytes: png})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(part.URL, filepath.Join(dir, "blobs")) {
		t.Fatalf("an inline picture belongs in the blob store, got %q", part.URL)
	}
	got, err := os.ReadFile(part.URL)
	if err != nil || string(got) != string(png) {
		t.Fatalf("the bytes did not survive the write: %v %q", err, got)
	}
	if part.Text != "pasted.png" {
		t.Fatalf("a part the transcript shows should be named: %q", part.Text)
	}
}

func TestPicturePartWithoutAnywhereToPutBytes(t *testing.T) {
	e := &Engine{}
	part, err := e.picturePart(core.Attachment{Data: base64.StdEncoding.EncodeToString(png)}, t.TempDir(),
		attach.Picture{Mime: "image/png", Bytes: png})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(part.URL, "data:image/png;base64,") {
		t.Fatalf("with no store, the bytes have to ride in the part: %q", part.URL)
	}
	// A named file that has since been deleted must not be referenced as if it were
	// still there; the inline bytes are the only copy left.
	e2 := &Engine{blob: blob.New(filepath.Join(t.TempDir(), "blobs"))}
	p2, err := e2.picturePart(core.Attachment{Path: "/nope/gone.png"}, "/nope",
		attach.Picture{Mime: "image/png", Bytes: png})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p2.URL, "blobs") {
		t.Fatalf("a path that was never readable should fall back to storing what it has: %q", p2.URL)
	}
}

func TestPicturePartRefusesAnOversizedPicture(t *testing.T) {
	e := &Engine{}
	big := make([]byte, attach.MaxImageBytes+1)
	_, err := e.picturePart(core.Attachment{Data: "x"}, t.TempDir(), attach.Picture{Mime: "image/png", Bytes: big})
	if err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("an oversized picture has to be said, not sent: %v", err)
	}
}

func TestMessageImagesReadsBackWhatThePartPointsAt(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "a.png", png)
	msg := &core.Message{Role: core.RoleUser, Parts: []*core.Part{
		{Type: core.PartText, Text: "look at this"},
		{Type: core.PartFile, Mime: "image/png", URL: path, Text: "a.png"},
	}}
	images, missing := messageImages(msg)
	if len(missing) != 0 {
		t.Fatalf("nothing should be missing: %v", missing)
	}
	if len(images) != 1 || images[0].Mime != "image/png" {
		t.Fatalf("one picture should come back: %+v", images)
	}
	raw, err := base64.StdEncoding.DecodeString(images[0].Base64)
	if err != nil || string(raw) != string(png) {
		t.Fatalf("the bytes are not the ones on disk: %v %q", err, raw)
	}

	out := convertMessages([]*core.Message{msg})
	if len(out) != 1 || len(out[0].Images) != 1 || out[0].Text != "look at this" {
		t.Fatalf("the request lost the picture: %+v", out)
	}
}

func TestAPictureWithNoWordsIsStillATurn(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "b.png", png)
	msg := &core.Message{Role: core.RoleUser, Parts: []*core.Part{
		{Type: core.PartText, Text: "   "},
		{Type: core.PartFile, Mime: "image/png", URL: path, Text: "b.png"},
	}}
	out := convertMessages([]*core.Message{msg})
	if len(out) != 1 || len(out[0].Images) != 1 {
		t.Fatalf("an empty prompt with a picture is a question about the picture: %+v", out)
	}
}

func TestAMissingPictureIsReportedInsteadOfVanishing(t *testing.T) {
	msg := &core.Message{Role: core.RoleUser, Parts: []*core.Part{
		{Type: core.PartText, Text: "what about this?"},
		{Type: core.PartFile, Mime: "image/png", URL: "/tmp/definitely-gone.png", Text: "gone.png"},
	}}
	out := convertMessages([]*core.Message{msg})
	if len(out) != 1 || len(out[0].Images) != 0 {
		t.Fatalf("a missing file cannot be sent: %+v", out[0].Images)
	}
	if !strings.Contains(out[0].Text, "gone.png could not be read") {
		t.Fatalf("the model should be told the picture did not arrive: %q", out[0].Text)
	}
}

func TestReadPictureDecodesADataURLAndRejectsGarbage(t *testing.T) {
	data, err := readPicture("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
	if err != nil || string(data) != string(png) {
		t.Fatalf("a data URL should read back: %v %q", err, data)
	}
	if _, err := readPicture("data:nocomma"); err == nil {
		t.Fatal("a malformed data URL should say so")
	}
	if _, err := readPicture("/tmp/not-there-at-all.png"); err == nil {
		t.Fatal("a missing file should say so")
	}
}

func TestTextOnlyPartsProduceNoImages(t *testing.T) {
	msg := &core.Message{Role: core.RoleUser, Parts: []*core.Part{
		{Type: core.PartText, Text: "no pictures here"},
		{Type: core.PartFile, Mime: "text/plain", URL: "/tmp/a.txt"},
		{Type: core.PartFile, URL: "/tmp/no-mime"},
	}}
	images, missing := messageImages(msg)
	if len(images) != 0 || len(missing) != 0 {
		t.Fatalf("only an image MIME is a picture: %+v %+v", images, missing)
	}
}
