package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"copher/internal/attach"
	"copher/internal/core"
	"copher/internal/ocr"
	"copher/internal/pdfx"
)

// InspectFile answers "what is in this file" for the files whose bytes are not
// text: a screenshot, a photo, a table exported to PDF, a scan of a signed page.
// Before it, a model had two bad ways to find out. `read` refuses both of them
// outright, and an attached picture reaches a model that can see only if its
// catalog entry says so — otherwise the request goes out with the image replaced
// by a note that it was left out, and the answer is guessed from the filename.
//
// The tool takes the two jobs apart. Text a PDF carries in its own bytes is read
// here, locally, without spending a model call on it. Pixels that have to be
// looked at are handed to something that can look, and the answer always names
// which of the two happened — because "extracted from the file" and "a model's
// reading of a picture" are not the same kind of evidence.
type InspectFile struct{}

func (InspectFile) Name() string { return "inspect_file" }

func (InspectFile) Description() string {
	return "Read the content of a file whose bytes are not text: a photo, a screenshot, a chart, a table PDF, a scanned PDF. `read` refuses these. A PDF that carries its text does it that way is extracted here, in the file's own bytes, and the answer says so; a scan or a picture is handed to a model that can see it, and the answer says which model looked and that the reading is its own. Ask for a specific thing with `question` — what the figure shows, the text on the page, the numbers in the table — or leave it out for a description of the whole. Not for source code, plain text or a notebook: use read."
}

func (InspectFile) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{
		"path":{"type":"string","description":"The image or PDF to read"},
		"question":{"type":"string","description":"What to find out from the picture. Empty asks what it holds."},
		"firstPage":{"type":"integer","description":"Scanned PDFs only: first page to render, counting from 1"},
		"lastPage":{"type":"integer","description":"Scanned PDFs only: last page to render"}},"required":["path"]}`)
}

// Mutating is false: nothing is written but the rendered pages, which are the
// tool's own working files. It belongs in the parallel read-only wave.
func (InspectFile) Mutating() bool { return false }

// Executes is true, and it is not a hedge: a scan is rendered by pdftoppm, mutool
// or sips — programs this process does not own — and a picture handed to a model
// that can see it, when this one cannot, goes to a child session.
//
// The flag is how the three default-exposure gates read the same fact: an MCP
// client has nobody to answer a child session's approval request, a code-mode
// script may not open a second one, and a call that ran a program is not a
// reading that may be replayed from history. A text-only PDF is therefore not
// reachable through the socket until somebody names `inspect_file` in `-allow`,
// which is the cost of one flag rather than two tools that look alike.
func (InspectFile) Executes() bool { return true }

func (InspectFile) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	if a.Path == "" {
		return "read", nil, nil
	}
	return "read", []string{a.Path}, nil
}

type inspectArgs struct {
	Path      string `json:"path"`
	Question  string `json:"question"`
	FirstPage int    `json:"firstPage"`
	LastPage  int    `json:"lastPage"`
}

// inspectOut is what one answer may keep: the same budget `read` works to, so a
// document is not allowed to be longer in front of the model than a source file.
const inspectOut = 50 << 10

// inspectMaxBytes is the ceiling on the file itself. A PDF past it is not a
// document somebody read; it is a scan someone mailed, and rendering its pages
// would be the smaller of the two problems it causes.
const inspectMaxBytes = 64 << 20

func (InspectFile) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a inspectArgs
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(a.Path) == "" {
		return Result{}, fmt.Errorf("path is required")
	}
	p, err := resolve(env, a.Path)
	if err != nil {
		return Result{}, err
	}
	if err := checkExternal(ctx, env, p); err != nil {
		return Result{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return Result{}, fmt.Errorf("inspect %s: %w", relPath(env, p), err)
	}
	if st.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory; use list_dir to see what it holds", relPath(env, p))
	}
	if st.Size() > inspectMaxBytes {
		return Result{}, fmt.Errorf("%s is %d bytes, past the %d this tool reads; a scan of that size wants page ranges (firstPage, lastPage) on a copy of it",
			relPath(env, p), st.Size(), inspectMaxBytes)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return Result{}, fmt.Errorf("inspect %s: %w", relPath(env, p), err)
	}
	where := relPath(env, p)

	if mime, ok := attach.Sniff(data); ok {
		if len(data) > attach.MaxImageBytes {
			return Result{}, fmt.Errorf("%s is %d bytes, past the %d a model is sent; crop it or ask for one part of it",
				where, len(data), attach.MaxImageBytes)
		}
		// The file is already a picture, so the pixels are what there is to read.
		return env.LookAt(ctx, []string{p}, fmt.Sprintf("%s (%s%s)", where, mime, dimensions(data)), a.Question)
	}
	if !isPDF(data, p) {
		return Result{}, fmt.Errorf("%s is neither a picture nor a PDF (%d bytes, %s); `read` takes the text ones",
			where, st.Size(), st.Mode().String())
	}

	text, err := pdfx.Extract(data)
	if err == nil && strings.TrimSpace(text) != "" {
		// The document carried its own text: no model looked at it, and the answer
		// says so, because that is the difference between a quotation and a
		// description of a picture.
		return Result{Output: fmt.Sprintf("%s is a PDF whose own bytes carry %d bytes of text, read out of the file without any model seeing it:\n\n%s",
			where, len(text), clamp(env, text, inspectOut))}, nil
	}

	// No text, or text that came out as glyph indexes. A scanner wrote this file,
	// and the only way into it is through the page images.
	why := "no text could be read out of its bytes"
	if err != nil {
		why = err.Error()
	}
	pages, note, rerr := renderPages(ctx, env, p, a.FirstPage, a.LastPage)
	if rerr != nil {
		return Result{}, fmt.Errorf("%s is a PDF with %s, and rendering its pages needs a program this machine does not have: %v",
			where, why, rerr)
	}
	res, serr := env.LookAt(ctx, pages, fmt.Sprintf("%s, %s", where, note), a.Question)
	if serr != nil {
		return Result{}, serr
	}
	res.Output = fmt.Sprintf("%s is a scan: %s. Its pages were rendered so something could look at them (%s).\n\n%s",
		where, why, note, res.Output)
	return res, nil
}

// isPDF is the extension plus the magic, because a document renamed to .bin is
// still the same bytes and the model will ask for it anyway.
func isPDF(data []byte, p string) bool {
	return strings.EqualFold(filepath.Ext(p), ".pdf") || bytes.HasPrefix(data, []byte("%PDF-"))
}

// dimensions is the size a picture reports itself as, which is the one fact about
// an image that needs no model: it tells the reader whether the text in it could
// be legible at all.
func dimensions(data []byte) string {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return ""
	}
	return fmt.Sprintf(", %d×%d px", cfg.Width, cfg.Height)
}

// LookAt gets pixels in front of something that can see them, in the order of
// what they cost: the model already answering needs no second call, and only a
// model that cannot see has to be told to find one that can. The engine also
// calls it for the pictures a user attached to a prompt the session's model
// cannot see, so the fallback is the same reading inspect_file would give.
//
// Every branch says which of them happened. The one that would be easiest to get
// away with — sending the request with the pictures stripped out and answering
// from the file name — is the failure this tool exists to end.
func (env *Env) LookAt(ctx context.Context, paths []string, what, question string) (Result, error) {
	if question == "" {
		question = "Say what this holds: any text on it verbatim, the figures or tables in it, and how it is laid out."
	}
	if modelSeesHere(env) {
		out := fmt.Sprintf("%s is attached below so you can see it. Answer this from the picture: %s", what, question)
		return Result{Output: out, Data: map[string]any{ImageArtifact: paths}}, nil
	}
	ref, _ := env.visionModel()
	if ref != "" && env.Spawn != nil {
		atts := make([]core.Attachment, 0, len(paths))
		for _, p := range paths {
			atts = append(atts, core.Attachment{Type: "file", Name: filepath.Base(p), Path: p})
		}
		res, err := env.Spawn(ctx, "general", "Answer this from the picture attached to your first prompt, and say nothing else:\n\n"+question,
			core.SpawnOptions{RootCallID: env.CallID, Attach: atts, Model: ref})
		if err == nil {
			// The reader is named because its answer is a reading, not the document: a
			// later step has to be able to tell those apart.
			here := env.Model
			if here == "" {
				here = "this session's model"
			}
			return Result{Output: fmt.Sprintf("%s cannot see pictures, so %s — a model configured for them — read %s. Its reading, not the file's own text:\n\n%s",
				here, ref, what, clamp(env, res.Text, inspectOut))}, nil
		}
		if res, ok := env.localOCR(ctx, paths, what); ok {
			return res, nil
		}
		return Result{}, fmt.Errorf("asking %s to look at %s: %w", ref, what, err)
	}
	// No configured model can see (or this session cannot delegate): the machine's
	// own OCR is the last reader before the picture goes unread.
	if res, ok := env.localOCR(ctx, paths, what); ok {
		return res, nil
	}
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	return Result{}, fmt.Errorf("reading %s needs a model that can see or a local OCR engine, and this machine offers neither (no model carries vision: true; macOS Vision needs swiftc, elsewhere tesseract must be on PATH); the rendered pages are on disk at %s",
		what, strings.Join(names, ", "))
}

// localOCR reads the pictures with the machine's own text recogniser. It is a
// reading of a different kind than a model's: only the words survive, so the
// answer says so instead of letting a transcript mistake OCR lines for a
// description of the whole picture.
func (env *Env) localOCR(ctx context.Context, paths []string, what string) (Result, bool) {
	var b strings.Builder
	engine := ""
	for _, p := range paths {
		text, eng, err := ocr.Recognize(ctx, p)
		if err != nil || strings.TrimSpace(text) == "" {
			continue
		}
		engine = eng
		fmt.Fprintf(&b, "--- %s ---\n%s\n\n", filepath.Base(p), strings.TrimSpace(text))
	}
	if b.Len() == 0 {
		return Result{}, false
	}
	return Result{Output: fmt.Sprintf("%s was read by local OCR (%s) on this machine; no model saw the pixels. Below is the recognised text, line by line — layout, colours and figures are not captured, and glyphs may be misread:\n\n%s",
		what, engine, clamp(env, b.String(), inspectOut))}, true
}

// modelSeesHere is whether the model this conversation is talking to gets the
// pictures in its request. It is the same fact the provider gate reads — the
// catalog's vision flag — asked here so the tool can say so before the request
// goes out rather than the request quietly going out without the picture.
func modelSeesHere(env *Env) bool {
	if env == nil || env.Config == nil {
		return false
	}
	pid, mid := env.Config.ModelRef(env.Model)
	info, ok := env.Config.ModelInfo(pid, mid)
	return ok && info.Vision
}

// visionModel finds a configured model that can see, other than the one in use
// when that one cannot. Reachability is what the provider's own key or address
// says, not what a model's name promises.
func (env *Env) visionModel() (string, []string) {
	if env == nil || env.Config == nil {
		return "", nil
	}
	var found []string
	for pid, p := range env.Config.Providers {
		if p.APIKey == "" && p.BaseURL == "" && p.APIKeyEnv == "" {
			continue
		}
		for _, m := range p.Models {
			if m.Vision {
				found = append(found, pid+"/"+m.ID)
			}
		}
	}
	sort.Strings(found)
	here := env.Model
	if here == "" {
		here = env.Config.Model
	}
	for _, ref := range found {
		if ref != here {
			return ref, found
		}
	}
	if len(found) > 0 {
		return found[0], found
	}
	return "", nil
}

// renderPages turns the pages of a PDF into PNGs with whatever the machine
// already has. This repository reads no PDF library — the text reader is a
// scanner over the file's own streams — and no pure-Go rasteriser is in it
// either, so the honest options are the programs a person installs for this.
//
// The pages come back on a durable path. A temporary directory would be the
// natural place to put them and the wrong one: the picture is read a second
// time when the next request is built, after this call has returned and after
// whatever cleanup this frame could have done.
func renderPages(ctx context.Context, env *Env, pdfPath string, first, last int) ([]string, string, error) {
	if first <= 0 {
		first = 1
	}
	if last < first {
		last = first + 9 // ten pages is what a scan of a form or a slide deck runs to
	}
	if last-first > 20 {
		last = first + 20
	}
	tmp, err := os.MkdirTemp("", "copher-pdf-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmp)

	stem := filepath.Join(tmp, "page")
	var (
		pattern = stem + "*.png"
		note    string
	)
	switch {
	case have("pdftoppm"):
		// poppler: every page in the range, one PNG apiece.
		err = run(ctx, "pdftoppm", "-png", "-r", "150", "-f", fmt.Sprint(first), "-l", fmt.Sprint(last), pdfPath, stem)
		note = fmt.Sprintf("pages %d–%d rendered with poppler at 150 dpi", first, last)
	case have("mutool"):
		err = run(ctx, "mutool", "draw", "-r", "150", "-o", stem+"-%d.png", fmt.Sprintf("%d-%d", first, last), pdfPath)
		note = fmt.Sprintf("pages %d–%d rendered with mupdf at 150 dpi", first, last)
	case have("sips"):
		// macOS: one page, the first, and the answer has to say that is all it saw.
		err = run(ctx, "sips", "-s", "format", "png", pdfPath, "--out", stem+".png")
		pattern = stem + ".png"
		note = "only the first page, rendered by macOS sips — pass firstPage and lastPage a page at a time for the rest"
	case have("qlmanage"):
		err = run(ctx, "qlmanage", "-t", "-s", "1600", "-o", tmp, pdfPath)
		pattern = filepath.Join(tmp, "*.pdf.png")
		note = "only the first page, rendered by macOS Quick Look — install poppler (brew install poppler) for the rest"
	default:
		return nil, "", fmt.Errorf("no PDF renderer was found on PATH (pdftoppm from poppler, mutool from mupdf, or macOS sips). " +
			"Install one — brew install poppler on macOS, apt-get install poppler-utils on Debian and Ubuntu — or read the file's own text with a tool that does not need one")
	}
	if err != nil {
		return nil, "", fmt.Errorf("the renderer this machine has could not turn the pages: %w", err)
	}
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return nil, "", fmt.Errorf("the renderer ran but left no PNG to read")
	}
	sort.Strings(matches)
	if len(matches) > 21 {
		matches = matches[:21]
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		dest, err := keepPage(env, m)
		if err != nil {
			return nil, "", err
		}
		out = append(out, dest)
	}
	return out, note, nil
}

// keepPage puts one rendered page where the next request can still find it: the
// content-addressed store when the session has one, the workspace's own uploads
// directory otherwise — the same place an attached file with no path of its own
// is written, so the two kinds of picture a model is asked to look at live
// together.
func keepPage(env *Env, path string) (string, error) {
	if dest := spillFile(env, path); dest != "" {
		return dest, nil
	}
	dir := filepath.Join(env.Workdir, ".copher", "uploads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, filepath.Base(path))
	if _, err := os.Stat(dest); err == nil {
		ext := filepath.Ext(dest)
		dest = strings.TrimSuffix(dest, ext) + "-" + fmt.Sprint(time.Now().UnixNano()) + ext
	}
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.ReadFrom(src); err != nil {
		return "", err
	}
	return dest, nil
}

func have(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		if msg == "" {
			return fmt.Errorf("%s: %w", name, err)
		}
		return fmt.Errorf("%s: %w: %s", name, err, msg)
	}
	return nil
}
