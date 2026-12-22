package agent

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/ocr"
	"copher/internal/provider"
	"copher/internal/tool"
)

// visionHost records what the fallback appended and said, on top of the smallest
// host the engine already tests against.
type visionHost struct {
	*fakeHost
	appended []*core.Message
	notices  []string
	steers   []core.Prompt
}

func (h *visionHost) AppendMessage(m *core.Message) {
	h.appended = append(h.appended, m)
	h.msgs = append(h.msgs, m)
}

func (h *visionHost) Emit(typ string, data any) {
	if typ != core.EvNotice {
		return
	}
	if d, ok := data.(map[string]any); ok {
		msg, _ := d["message"].(string)
		h.notices = append(h.notices, msg)
	}
}

func (h *visionHost) TakeSteers() []core.Prompt { return h.steers }

// fallbackConfig is the two-provider world the inspect tests use: the session
// talks to a model that cannot see, and one configured model can.
func fallbackConfig(vision bool) *config.Config {
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{
		"blind": {Type: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k",
			Models: []config.ModelConfig{{ID: "talker"}}},
	}
	if vision {
		cfg.Providers["vis"] = config.Provider{Type: "openai-compatible", BaseURL: "http://127.0.0.1:1", APIKey: "k",
			Models: []config.ModelConfig{{ID: "seer", Vision: true}}}
	}
	cfg.Model = "blind/talker"
	return cfg
}

func fallbackEngine(t *testing.T, cfg *config.Config, spawn func(context.Context, core.Session, string, string, core.SpawnOptions) (core.SpawnResult, error)) *Engine {
	t.Helper()
	reg, err := provider.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, reg, tool.NewRegistry(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.SetSpawner(spawn)
	return e
}

func imagePart(t *testing.T, dir string) *core.Part {
	t.Helper()
	path := writeFile(t, dir, "shot.png", png)
	return &core.Part{ID: newPartID(), Type: core.PartFile, Mime: "image/png", URL: path, Text: "shot.png", State: core.StateDone}
}

// A text-only session model gets the picture read by the configured vision model,
// and the reading arrives as a synthetic message while the picture stays on the
// user message for the transcript.
func TestAttachedPictureIsReadForATextOnlyModel(t *testing.T) {
	dir := t.TempDir()
	cfg := fallbackConfig(true)
	var gotOpts core.SpawnOptions
	spawns := 0
	e := fallbackEngine(t, cfg, func(_ context.Context, _ core.Session, agent, _ string, opts core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		gotOpts = opts
		return core.SpawnResult{Text: "a red dialog that says BOOM"}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}
	part := imagePart(t, dir)

	e.describeAttachedImages(context.Background(), h, "blind/talker", []*core.Part{part})

	if spawns != 1 {
		t.Fatalf("spawns = %d, want 1", spawns)
	}
	if gotOpts.Model != "vis/seer" {
		t.Fatalf("the child should run on the vision model, got %q", gotOpts.Model)
	}
	if len(gotOpts.Attach) != 1 || gotOpts.Attach[0].Path != part.URL {
		t.Fatalf("the picture should ride into the child: %+v", gotOpts.Attach)
	}
	if len(h.appended) != 1 || h.appended[0].Role != core.RoleSynthetic {
		t.Fatalf("one synthetic reading should be appended: %+v", h.appended)
	}
	text := h.appended[0].Parts[0].Text
	if !strings.Contains(text, "a red dialog that says BOOM") || !strings.Contains(text, "vis/seer") {
		t.Fatalf("the reading and its reader should both be named: %q", text)
	}
	// The picture itself is untouched: a later switch to a visual model still has
	// the original to send.
	if part.Type != core.PartFile || part.URL == "" {
		t.Fatalf("the picture part was altered: %+v", part)
	}
}

// A model that can see gets the pictures in its own request; no second model is
// paid for a reading it does not need.
func TestAVisionModelNeedsNoFallback(t *testing.T) {
	dir := t.TempDir()
	cfg := fallbackConfig(true)
	spawns := 0
	e := fallbackEngine(t, cfg, func(context.Context, core.Session, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		return core.SpawnResult{}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}

	e.describeAttachedImages(context.Background(), h, "vis/seer", []*core.Part{imagePart(t, dir)})

	if spawns != 0 || len(h.appended) != 0 {
		t.Fatalf("a visual model should be left alone: spawns=%d appended=%d", spawns, len(h.appended))
	}
}

// With no vision model configured the turn is not blocked: the user is told why
// and the request goes out as it always did, pictures stripped.
func TestNoVisionModelDegradesToANotice(t *testing.T) {
	dir := t.TempDir()
	cfg := fallbackConfig(false)
	spawns := 0
	e := fallbackEngine(t, cfg, func(context.Context, core.Session, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		return core.SpawnResult{}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}

	e.describeAttachedImages(context.Background(), h, "blind/talker", []*core.Part{imagePart(t, dir)})

	if spawns != 0 || len(h.appended) != 0 {
		t.Fatalf("nothing can read the picture, so nothing should run: spawns=%d appended=%d", spawns, len(h.appended))
	}
	said := strings.Join(h.notices, "\n")
	if !strings.Contains(said, "vision: true") {
		t.Fatalf("the user should be told no visual model is configured: %q", said)
	}
}

// A pasted picture with no blob store rides in the part as a data URL; the child
// still has to open real bytes, and the temporary copy is gone afterwards.
func TestADataURLPictureIsReadFromATemporaryCopy(t *testing.T) {
	dir := t.TempDir()
	cfg := fallbackConfig(true)
	var copied string
	e := fallbackEngine(t, cfg, func(_ context.Context, _ core.Session, _, _ string, opts core.SpawnOptions) (core.SpawnResult, error) {
		if len(opts.Attach) != 1 {
			t.Fatalf("one picture should reach the child: %+v", opts.Attach)
		}
		copied = opts.Attach[0].Path
		data, err := os.ReadFile(copied)
		if err != nil || string(data) != string(png) {
			t.Fatalf("the copy is not the picture: %v %q", err, data)
		}
		return core.SpawnResult{Text: "read it"}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}
	part := &core.Part{ID: newPartID(), Type: core.PartFile, Mime: "image/png",
		URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), Text: "pasted.png", State: core.StateDone}

	e.describeAttachedImages(context.Background(), h, "blind/talker", []*core.Part{part})

	if copied == "" {
		t.Fatal("the child never received a path to read")
	}
	if _, err := os.Stat(copied); !os.IsNotExist(err) {
		t.Fatalf("the temporary copy should be gone after the reading: %v", err)
	}
	if len(h.appended) != 1 || !strings.Contains(h.appended[0].Parts[0].Text, "read it") {
		t.Fatalf("the reading should arrive as a synthetic message: %+v", h.appended)
	}
}

// A steer handed to a running turn gets the same fallback as a fresh prompt.
func TestASteerWithAPictureGetsTheFallback(t *testing.T) {
	dir := t.TempDir()
	cfg := fallbackConfig(true)
	path := writeFile(t, dir, "steer.png", png)
	spawns := 0
	e := fallbackEngine(t, cfg, func(_ context.Context, _ core.Session, _, _ string, opts core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		if len(opts.Attach) != 1 || opts.Attach[0].Path != path {
			t.Fatalf("the steer's picture should reach the child: %+v", opts.Attach)
		}
		return core.SpawnResult{Text: "a chart going up"}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir},
		steers: []core.Prompt{{Text: "and this?", Attachments: []core.Attachment{{Type: "image", Path: path, Name: path}}}}}

	if n := e.injectSteers(context.Background(), h, "build", "blind/talker"); n != 1 {
		t.Fatalf("steers injected = %d", n)
	}
	if spawns != 1 {
		t.Fatalf("spawns = %d, want 1", spawns)
	}
	var reading bool
	for _, m := range h.appended {
		if m.Role == core.RoleSynthetic && strings.Contains(m.Parts[0].Text, "a chart going up") {
			reading = true
		}
	}
	if !reading {
		t.Fatalf("the steer's reading never arrived: %+v", h.appended)
	}
}

// A picture whose file has since been deleted is skipped, not fatal: the request
// build already reports it missing.
func TestAMissingPictureIsSkippedNotFatal(t *testing.T) {
	dir := t.TempDir()
	cfg := fallbackConfig(true)
	spawns := 0
	e := fallbackEngine(t, cfg, func(context.Context, core.Session, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		return core.SpawnResult{}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}
	part := &core.Part{ID: newPartID(), Type: core.PartFile, Mime: "image/png",
		URL: filepath.Join(dir, "gone.png"), Text: "gone.png", State: core.StateDone}

	e.describeAttachedImages(context.Background(), h, "blind/talker", []*core.Part{part})

	if spawns != 0 || len(h.appended) != 0 {
		t.Fatalf("a missing picture has nothing to read: spawns=%d appended=%d", spawns, len(h.appended))
	}
}

// With no vision model configured at all, the machine's own OCR still reads the
// picture and the reading reaches the turn — the case that used to end in the
// model guessing from repository files.
func TestWithNoVisionModelLocalOCRReadsThePicture(t *testing.T) {
	p, err := filepath.Abs(filepath.Join("..", "ocr", "testdata", "text.png"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ocr.Recognize(context.Background(), p); err != nil {
		t.Skipf("no local OCR engine on this machine: %v", err)
	}
	dir := t.TempDir()
	cfg := fallbackConfig(false)
	spawns := 0
	e := fallbackEngine(t, cfg, func(context.Context, core.Session, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		spawns++
		return core.SpawnResult{}, nil
	})
	h := &visionHost{fakeHost: &fakeHost{id: "s1", workdir: dir}}
	part := &core.Part{ID: newPartID(), Type: core.PartFile, Mime: "image/png", URL: p, Text: "text.png", State: core.StateDone}

	e.describeAttachedImages(context.Background(), h, "blind/talker", []*core.Part{part})

	if spawns != 0 {
		t.Fatalf("no vision model exists, so nothing should be spawned: %d", spawns)
	}
	if len(h.appended) != 1 {
		t.Fatalf("the OCR reading should arrive as one synthetic message: %+v", h.appended)
	}
	text := h.appended[0].Parts[0].Text
	if !strings.Contains(text, "HELLO OCR 123") || !strings.Contains(text, "local OCR") {
		t.Fatalf("the reading should carry the recognised words and name OCR: %q", text)
	}
}
