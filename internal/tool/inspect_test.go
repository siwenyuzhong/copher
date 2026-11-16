package tool

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
)

// inspectConfig builds a two-provider world the branches can be aimed at: `blind`
// cannot see pictures and `vis` can, and neither is reachable through the machine's
// own keys because both are given a placeholder here. The provider table is replaced
// rather than extended so visionModel has exactly the candidates this test names.
func inspectConfig() *config.Config {
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{
		"blind": {Type: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k",
			Models: []config.ModelConfig{{ID: "talker"}}},
		"vis": {Type: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k",
			Models: []config.ModelConfig{{ID: "seer", Vision: true}}},
	}
	cfg.Model = "blind/talker"
	return cfg
}

// pngBytes is one small real PNG. The magic is what attach.Sniff reads and the
// header is what dimensions reads, so a stub of bytes would fail one of the two.
func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 6))
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// textPDF carries its words in an uncompressed content stream, which is what a
// generator that is not trying to save space emits.
func textPDF(words string) []byte {
	return []byte("%PDF-1.4\n1 0 obj\n<< /Length 40 >>\nstream\nBT /F1 12 Tf (" + words + ") Tj ET\nendstream\nxref\ntrailer\n%%EOF\n")
}

// scanPDF is a page of pixels with a stream no text operator appears in, which is
// what a scanner writes.
func scanPDF() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n1 0 obj\n<< /Length 200 >>\nstream\n")
	for i := 0; i < 200; i++ {
		b.WriteByte(byte(i%7) * 9)
	}
	b.WriteString("\nendstream\nxref\ntrailer\n%%EOF\n")
	return b.Bytes()
}

func writeInspect(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func inspectCall(t *testing.T, env *Env, v map[string]any) (Result, error) {
	t.Helper()
	return (InspectFile{}).Execute(context.Background(), env, multiInput(t, v))
}

func TestInspectFileIsRegisteredAndReadOnly(t *testing.T) {
	found := false
	for _, name := range Catalog(nil).Names() {
		if name == "inspect_file" {
			found = true
		}
	}
	if !found {
		t.Fatal("inspect_file is not in the catalog, so no model can be told it exists")
	}
	if (InspectFile{}).Mutating() {
		t.Fatal("looking at a picture changes nothing")
	}
	action, paths, err := (InspectFile{}).Authorize(multiInput(t, map[string]any{"path": "a.png"}))
	if err != nil {
		t.Fatal(err)
	}
	if action != "read" || len(paths) != 1 || paths[0] != "a.png" {
		t.Fatalf("authorize = %q %v", action, paths)
	}
}

// A text PDF is answered out of the file's own bytes. Nothing is sent anywhere: no
// subagent, no picture, and no model call at all.
func TestInspectTextPDFStaysLocal(t *testing.T) {
	dir := t.TempDir()
	writeInspect(t, dir, "report.pdf", textPDF("Revenue rose 18 percent."))
	spawns := 0
	env := &Env{Workdir: dir, Root: dir, Config: inspectConfig(), Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		return core.SpawnResult{}, nil
	}}
	res, err := inspectCall(t, env, map[string]any{"path": "report.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "Revenue rose 18 percent.") {
		t.Fatalf("the text is not in the answer: %q", res.Output)
	}
	if !strings.Contains(res.Output, "without any model seeing it") {
		t.Fatalf("the answer must say it came from the file: %q", res.Output)
	}
	if spawns != 0 {
		t.Fatalf("a local reading delegated %d times", spawns)
	}
	if len(res.Data) != 0 {
		t.Fatalf("nothing to look at, so nothing to attach: %v", res.Data)
	}
}

// A scan needs the pages rendered before anything can read them, and this machine
// has no renderer. The failure has to name the missing program.
func TestInspectScanNamesTheMissingRenderer(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeInspect(t, dir, "scan.pdf", scanPDF())
	env := &Env{Workdir: dir, Root: dir, Config: inspectConfig()}
	_, err := inspectCall(t, env, map[string]any{"path": "scan.pdf"})
	if err == nil {
		t.Fatal("a scan with no renderer cannot be read")
	}
	msg := err.Error()
	if !strings.Contains(msg, "poppler") || !strings.Contains(msg, "pdftoppm") {
		t.Fatalf("the error must name what to install: %v", err)
	}
}

// The rendered pages outlive the call: the picture is read a second time when the
// next request is built, from whatever path the tool handed back.
func TestInspectScanPagesOutliveTheCall(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	// A stand-in for poppler: it takes the output stem as its last argument and
	// leaves one PNG there, which is all renderPages asks of it.
	fake := filepath.Join(bin, "pdftoppm")
	script := "#!/bin/sh\nfor last in \"$@\"; do :; done\nprintf 'PNG\\n' > \"$last-1.png\"\nexit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skipf("this machine will not run a shell script from PATH: %v", err)
	}
	writeInspect(t, dir, "scan.pdf", scanPDF())
	// The model here can see, so the rendered page lands on the result as a
	// picture rather than being sent off to a second model.
	cfg := inspectConfig()
	cfg.Model = "vis/seer"
	env := &Env{Workdir: dir, Root: dir, Config: cfg}
	res, err := inspectCall(t, env, map[string]any{"path": "scan.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "rendered with poppler") {
		t.Fatalf("the answer must say how the pages were made: %q", res.Output)
	}
	paths := ImagesOf(res.Data)
	if len(paths) != 1 {
		t.Fatalf("one page rendered, %d attached: %v", len(paths), paths)
	}
	st, serr := os.Stat(paths[0])
	if serr != nil {
		t.Fatalf("the page is gone by the time the call returned: %v", serr)
	}
	if st.Size() == 0 {
		t.Fatal("the page arrived empty")
	}
	if !strings.Contains(paths[0], filepath.Join(".copher", "uploads")) {
		t.Fatalf("with no spill store the page belongs in the workspace uploads: %s", paths[0])
	}
}

// With a model that can see, the pixels go to it directly — no second model, no
// delegation, just the picture hung on the result for the engine to attach.
func TestInspectPictureGoesToAVisionModel(t *testing.T) {
	dir := t.TempDir()
	writeInspect(t, dir, "shot.png", pngBytes(t))
	calls := 0
	env := &Env{Workdir: dir, Root: dir, Spawn: func(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		calls++
		return core.SpawnResult{}, nil
	}}
	cfg := inspectConfig()
	env.Config = cfg
	env.Model = "vis/seer"
	res, err := inspectCall(t, env, map[string]any{"path": "shot.png", "question": "What does the chart say?"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("a model that can see needs no second one")
	}
	paths := ImagesOf(res.Data)
	if len(paths) != 1 || filepath.Base(paths[0]) != "shot.png" {
		t.Fatalf("the picture is not on the result: %v", res.Data)
	}
	if !strings.Contains(res.Output, "What does the chart say?") {
		t.Fatalf("the question must travel with the picture: %q", res.Output)
	}
	if !strings.Contains(res.Output, "8×6 px") {
		t.Fatalf("the size the file reports itself as should be in the answer: %q", res.Output)
	}
}

// The model in use cannot see, so the tool has to find one that can and say that
// the answer is a reading rather than the file's own text.
func TestInspectPictureIsDelegatedWhenThisModelIsBlind(t *testing.T) {
	dir := t.TempDir()
	writeInspect(t, dir, "shot.png", pngBytes(t))
	var gotAgent, gotPrompt string
	var gotOpts core.SpawnOptions
	env := &Env{Workdir: dir, Root: dir, Config: inspectConfig(), Model: "blind/talker",
		Spawn: func(_ context.Context, agent, prompt string, opts core.SpawnOptions) (core.SpawnResult, error) {
			gotAgent, gotPrompt, gotOpts = agent, prompt, opts
			return core.SpawnResult{Text: "A bar chart of quarterly revenue."}, nil
		}}
	res, err := inspectCall(t, env, map[string]any{"path": "shot.png"})
	if err != nil {
		t.Fatal(err)
	}
	if gotOpts.Model != "vis/seer" {
		t.Fatalf("the child was not put on the model that can see: %+v", gotOpts)
	}
	if len(gotOpts.Attach) != 1 || gotOpts.Attach[0].Path != filepath.Join(dir, "shot.png") {
		t.Fatalf("the picture did not travel: %+v", gotOpts.Attach)
	}
	if gotAgent != "general" || !strings.Contains(gotPrompt, "attached to your first prompt") {
		t.Fatalf("agent %q prompt %q", gotAgent, gotPrompt)
	}
	if !strings.Contains(res.Output, "A bar chart of quarterly revenue.") {
		t.Fatalf("the reading is missing: %q", res.Output)
	}
	if !strings.Contains(res.Output, "cannot see pictures") || !strings.Contains(res.Output, "vis/seer") {
		t.Fatalf("the answer must name the reader and say this one could not look: %q", res.Output)
	}
	if len(ImagesOf(res.Data)) != 0 {
		t.Fatal("a delegated reading must not also attach the picture to a model that cannot use it")
	}
}

// Nothing in the configuration can see. This is the one case where guessing from
// the filename used to be silent, so the refusal has to be loud.
func TestInspectWithNoVisionModelAnywhereSaysSo(t *testing.T) {
	dir := t.TempDir()
	writeInspect(t, dir, "shot.png", pngBytes(t))
	cfg := inspectConfig()
	delete(cfg.Providers, "vis")
	env := &Env{Workdir: dir, Root: dir, Config: cfg, Model: "blind/talker"}
	_, err := inspectCall(t, env, map[string]any{"path": "shot.png"})
	if err == nil {
		t.Fatal("a blind configuration must not answer for a picture")
	}
	if !strings.Contains(err.Error(), "vision") {
		t.Fatalf("the error must say which switch to set: %v", err)
	}
}

func TestInspectRefusesWhatIsNeitherPictureNorPDF(t *testing.T) {
	dir := t.TempDir()
	writeInspect(t, dir, "notes.txt", []byte("just prose\n"))
	env := &Env{Workdir: dir, Root: dir, Config: inspectConfig()}
	_, err := inspectCall(t, env, map[string]any{"path": "notes.txt"})
	if err == nil || !strings.Contains(err.Error(), "`read` takes the text ones") {
		t.Fatalf("prose should be sent to the tool that reads prose: %v", err)
	}
}
