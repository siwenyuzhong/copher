package agent_test

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/blob"
	"copher/internal/core"
	"copher/internal/session"
)

// run submits one prompt and waits for the turn to answer it.
func run(t *testing.T, h *harness, p core.Prompt) []string {
	t.Helper()
	return runIn(t, h, "", p)
}

// runIn is run with the session standing in a working directory of its own rather
// than the one the harness was loaded with.
func runIn(t *testing.T, h *harness, location string, p core.Prompt) []string {
	t.Helper()
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "attach", Location: location})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, p); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range a.Messages() {
		var b strings.Builder
		for _, p := range m.Parts {
			if p.Type == core.PartText {
				b.WriteString(p.Text)
			}
		}
		texts = append(texts, b.String())
	}
	return texts
}

// An image attachment is stored as a file part and read back from wherever it
// landed; the offline provider answers with the prompt it was given, so this also
// proves the placeholder no longer pretends to be the picture.
func TestImageAttachmentBecomesAReadableFilePart(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	img := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 'x', 'y', 'z'}
	path := filepath.Join(dir, "diagram.png")
	if err := os.WriteFile(path, img, 0o600); err != nil {
		t.Fatal(err)
	}

	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Title: "attach"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Prompt(ctx, core.Prompt{Text: "what does this show?",
		Attachments: []core.Attachment{{Type: "image", Path: path, Name: path}}}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}

	msgs := a.Messages()
	if len(msgs) < 1 {
		t.Fatalf("no messages: %d", len(msgs))
	}
	var filePart *core.Part
	var text string
	for _, p := range msgs[0].Parts {
		switch p.Type {
		case core.PartFile:
			filePart = p
		case core.PartText:
			text = p.Text
		}
	}
	if filePart == nil {
		t.Fatalf("the picture should have become a file part: %#v", msgs[0].Parts)
	}
	if filePart.Mime != "image/png" || filePart.URL != path {
		t.Fatalf("the part should point at the file where it lies: %+v", filePart)
	}
	got, err := os.ReadFile(filePart.URL)
	if err != nil || string(got) != string(img) {
		t.Fatalf("the bytes behind the part are not the picture: %v", err)
	}
	if !strings.Contains(text, "<image") {
		t.Fatalf("the prompt should still mark where the picture was: %q", text)
	}
	if strings.Contains(text, "self.e2e") || strings.Contains(text, string(img)) {
		t.Fatal("raw bytes must never be inlined into the prompt text")
	}
}

// An inline paste has no path, so its bytes have to be written down somewhere the
// rest of the session can still read them.
func TestPastedImageIsStoredAndPointedAt(t *testing.T) {
	h := newHarness(t)
	// The real runtime wires a blob store; a pasted picture needs one, because its
	// bytes exist nowhere else.
	dir := t.TempDir()
	h.eng.SetBlob(blob.New(filepath.Join(dir, "blobs")))
	img := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 'p', 'a', 's', 't', 'e'}
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Title: "paste"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Prompt(ctx, core.Prompt{Text: "and this one?", Attachments: []core.Attachment{
		{Type: "image", Name: "clipboard.png", Data: base64.StdEncoding.EncodeToString(img)}}}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	var part *core.Part
	for _, p := range a.Messages()[0].Parts {
		if p.Type == core.PartFile {
			part = p
		}
	}
	if part == nil {
		t.Fatal("a pasted picture produced no part at all")
	}
	got, err := os.ReadFile(part.URL)
	if err != nil || string(got) != string(img) {
		t.Fatalf("the blob behind the part is not what was pasted: %v %q", err, got)
	}
	if !strings.Contains(part.URL, "blobs") {
		t.Fatalf("inline bytes belong in the blob store, got %q", part.URL)
	}
}

func TestPDFAndNotebookArriveAsText(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	pdf := filepath.Join(dir, "spec.pdf")
	body := "BT\n/F1 12 Tf\n72 700 Td\n(the requirement is in this pdf) Tj\nET"
	if err := os.WriteFile(pdf, []byte("%PDF-1.4\n1 0 obj\n<< /Length 70 >>\nstream\n"+body+"\nendstream\nendobj\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nb := filepath.Join(dir, "nb.ipynb")
	if err := os.WriteFile(nb, []byte(`{"cells":[{"cell_type":"code","source":"plot(the_line)"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	texts := run(t, h, core.Prompt{Text: "summarise these", Attachments: []core.Attachment{
		{Type: "file", Path: pdf, Name: pdf}, {Type: "file", Path: nb, Name: nb}}})
	// The offline provider echoes the prompt it was handed, so the echo is the
	// evidence that the extracted text reached the model.
	if len(texts) < 2 {
		t.Fatalf("the turn did not answer: %d message(s)", len(texts))
	}
	if !strings.Contains(texts[1], "the requirement is in this pdf") {
		t.Fatalf("the PDF text never reached the model: %q", texts[1])
	}
	if !strings.Contains(texts[1], "plot(the_line)") {
		t.Fatalf("the notebook cells never reached the model: %q", texts[1])
	}
}

func TestAnUnreadableAttachmentIsSaidNotHidden(t *testing.T) {
	h := newHarness(t)
	texts := run(t, h, core.Prompt{Text: "look", Attachments: []core.Attachment{
		{Type: "file", Path: "/no/such/file.txt", Name: "/no/such/file.txt"}}})
	if len(texts) < 2 {
		t.Fatalf("the turn did not answer: %d", len(texts))
	}
	if !strings.Contains(texts[1], "could not be read") {
		t.Fatalf("a failed attachment should be visible to the model: %q", texts[1])
	}
	if strings.Contains(texts[0], "path=") {
		t.Fatalf("nothing was read, so nothing has a path to name: %q", texts[0])
	}
}

// An upload from the desktop app or the web page carries a name and bytes but no
// path. Telling the model `path=""` is how it ends up calling read on a file that
// was never there, so the copy has to exist before the prompt is written.
func TestAnUploadWithoutAPathIsCopiedIntoTheWorkspace(t *testing.T) {
	h := newHarness(t)
	// 这条会话明说要落在 harness 的工作区里：不带 location 的会话会被放到系统临时目录
	// 下的 scratch 工作区，副本也就跟着去那儿，与这条测试断言的位置不是同一处。
	texts := runIn(t, h, h.cfg.Workdir, core.Prompt{Text: "analyse this", Attachments: []core.Attachment{
		{Type: "file", Name: "notes.md", Data: base64.StdEncoding.EncodeToString([]byte("the answer is in here"))}}})
	if len(texts) < 2 {
		t.Fatalf("the turn did not answer: %d", len(texts))
	}
	if !strings.Contains(texts[0], `path=".copher/uploads/notes.md"`) {
		t.Fatalf("the prompt should name where the copy lies: %q", texts[0])
	}
	// The body is still sent inline: the copy is there for the tools, not instead of
	// what the model was already given.
	if !strings.Contains(texts[1], "the answer is in here") {
		t.Fatalf("the body never reached the model: %q", texts[1])
	}
	got, err := os.ReadFile(filepath.Join(h.cfg.Workdir, ".copher", "uploads", "notes.md"))
	if err != nil {
		t.Fatalf("the upload was not written into the workspace: %v", err)
	}
	if string(got) != "the answer is in here" {
		t.Fatalf("the copy holds %q", got)
	}

	// A second upload called notes.md joins the first rather than replacing it.
	again := runIn(t, h, h.cfg.Workdir, core.Prompt{Text: "and this", Attachments: []core.Attachment{
		{Type: "file", Name: "notes.md", Data: base64.StdEncoding.EncodeToString([]byte("a different file"))}}})
	if !strings.Contains(again[0], `path=".copher/uploads/notes-1.md"`) {
		t.Fatalf("the second copy took the first one's name: %q", again[0])
	}
	if got, err := os.ReadFile(filepath.Join(h.cfg.Workdir, ".copher", "uploads", "notes.md")); err != nil ||
		string(got) != "the answer is in here" {
		t.Fatalf("the first copy was overwritten: %q (%v)", got, err)
	}
}

// A path is a promise the tools will try to keep, so an attachment that cannot be
// written down says so and the prompt carries its text alone.
func TestAnUploadThatCannotBeCopiedStillSaysWhatItIs(t *testing.T) {
	h := newHarness(t)
	// The refusal belongs to the session's own directory, not the harness's: the
	// store the turn writes through lives there, and it is not the thing under test.
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if f, err := os.OpenFile(filepath.Join(dir, "probe"), os.O_WRONLY, 0o600); err == nil {
		f.Close()
		t.Skip("this user writes to a read-only directory, so nothing can refuse the copy")
	}
	texts := runIn(t, h, dir, core.Prompt{Text: "analyse this", Attachments: []core.Attachment{
		{Type: "file", Name: "notes.md", Data: base64.StdEncoding.EncodeToString([]byte("still readable"))}}})
	if len(texts) < 2 {
		t.Fatalf("the turn did not answer: %d", len(texts))
	}
	if strings.Contains(texts[0], "path=") {
		t.Fatalf("a copy that failed must not promise a path: %q", texts[0])
	}
	if !strings.Contains(texts[0], "could not be written into the workspace") {
		t.Fatalf("the failure should be stated to the model: %q", texts[0])
	}
	if !strings.Contains(texts[1], "still readable") {
		t.Fatalf("the body was lost along with the copy: %q", texts[1])
	}
}

// A picture with nowhere to point still gets named, because the model is supposed to
// know that the words "look at this" came with something to look at.
func TestAnImageWithoutAPathDoesNotInventOne(t *testing.T) {
	h := newHarness(t)
	img := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 'p', 'i', 'c'}
	h.eng.SetBlob(blob.New(filepath.Join(t.TempDir(), "blobs")))
	texts := run(t, h, core.Prompt{Text: "what is this", Attachments: []core.Attachment{
		{Type: "image", Name: "shot.png", Data: base64.StdEncoding.EncodeToString(img)}}})
	if len(texts) < 2 {
		t.Fatalf("the turn did not answer: %d", len(texts))
	}
	if strings.Contains(texts[0], `path=""`) {
		t.Fatalf("an empty path is the bug this replaces: %q", texts[0])
	}
	if !strings.Contains(texts[0], `<image name="shot.png" />`) {
		t.Fatalf("the picture went unmentioned: %q", texts[0])
	}
}
