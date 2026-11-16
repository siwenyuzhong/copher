package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/policy"
	"copher/internal/session"
	"copher/internal/tool"
)

// A screenshot is only worth taking if the model ends up looking at it. Tool output is
// a string, so the picture has to leave the call and become a file part on a message
// before any provider will accept it — these tests follow those bytes.

// shotTool stands in for the browser: it writes a PNG and names it in the result the
// way a real screenshot call does, so the pipeline is tested without a browser.
type shotTool struct {
	dir    string
	broken bool
}

func (shotTool) Name() string        { return "shot" }
func (shotTool) Description() string { return "test stand-in that produces a picture" }
func (shotTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"nothing":{"type":"string"}}}`)
}
func (shotTool) Mutating() bool { return false }
func (s shotTool) Authorize(json.RawMessage) (string, []string, error) {
	return "browser", []string{"browser:screenshot"}, nil
}
func (s shotTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	if s.broken {
		// The path a spill could not produce: a missing file is reported, not sent.
		return tool.Result{Output: "nothing to look at",
			Data: map[string]any{tool.ImageArtifact: filepath.Join(s.dir, "absent.png")}}, nil
	}
	path := filepath.Join(s.dir, "shot.png")
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, image.Black)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return tool.Result{}, err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return tool.Result{}, err
	}
	return tool.Result{Output: "Captured 8x8 png",
		Data: map[string]any{tool.ImageArtifact: path}}, nil
}

func runShotTurn(t *testing.T, broken bool) (*harness, string, []*core.Message, []core.Event) {
	t.Helper()
	h := newHarness(t)
	dir := t.TempDir()
	off := false
	ag := h.cfg.Agents["build"]
	ag.Verification = &off
	ag.Review = &off
	h.cfg.Agents["build"] = ag
	h.eng.Tools().Add(shotTool{dir: dir, broken: broken})

	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "shot", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := startCollect(a)
	if c == nil {
		t.Fatal("subscribe")
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] shot {}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return h, dir, a.Messages(), append([]core.Event(nil), c.evs...)
}

func pictureParts(msgs []*core.Message) ([]*core.Message, []*core.Part) {
	var out []*core.Message
	var parts []*core.Part
	for _, m := range msgs {
		if m.Role != core.RoleSynthetic {
			continue
		}
		var found []*core.Part
		for _, p := range m.Parts {
			if p.Type == core.PartFile && strings.HasPrefix(p.Mime, "image/") {
				found = append(found, p)
			}
		}
		if len(found) > 0 {
			out = append(out, m)
			parts = append(parts, found...)
		}
	}
	return out, parts
}

// The picture has to arrive as an image the provider can read, not as a path in a
// string the model can only repeat.
func TestAToolPictureReachesTheModelAsAnImage(t *testing.T) {
	_, dir, msgs, _ := runShotTurn(t, false)
	owners, parts := pictureParts(msgs)
	if len(parts) != 1 {
		t.Fatalf("the screenshot produced %d image parts, want one; messages=%d", len(parts), len(msgs))
	}
	part := parts[0]
	if part.Mime != "image/png" {
		t.Fatalf("mime = %q", part.Mime)
	}
	if part.URL != filepath.Join(dir, "shot.png") {
		t.Fatalf("the part points at %q, want the file the tool wrote", part.URL)
	}
	// The bytes are still there and still a picture: a part whose file has gone would
	// fail at request build time, far from here.
	raw, err := os.ReadFile(part.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
		t.Fatalf("attached bytes are not a png: %v", err)
	}
	// And it came as its own message, after the call that asked for it, so the
	// transcript reads question → tool → picture.
	msg := owners[0]
	if msg.Role != core.RoleSynthetic {
		t.Fatalf("a picture rode on a %s message", msg.Role)
	}
	var sawCall bool
	for _, m := range msgs {
		if m.ID == msg.ID {
			break
		}
		for _, p := range m.Parts {
			if p.Tool != nil && p.Tool.Name == "shot" && p.Tool.State == core.StateDone {
				sawCall = true
			}
		}
	}
	if !sawCall {
		t.Fatal("the picture arrived before the call that produced it")
	}
	// The words that come with it tell the model what it is looking at.
	var text string
	for _, p := range msg.Parts {
		if p.Type == core.PartText {
			text += p.Text
		}
	}
	if !strings.Contains(text, "[系统]") {
		t.Fatalf("an injected picture was not marked as one: %q", text)
	}
}

// A picture that could not be attached says so: silence would leave the model
// reasoning about a screenshot it never received.
func TestAMissingPictureIsSaidRatherThanSent(t *testing.T) {
	_, _, msgs, evs := runShotTurn(t, true)
	if _, parts := pictureParts(msgs); len(parts) != 0 {
		t.Fatalf("a file that does not exist was attached anyway: %v", parts[0].URL)
	}
	var warned bool
	for _, e := range evs {
		if e.Type != core.EvNotice {
			continue
		}
		if m, ok := e.Data.(map[string]any); ok && m["level"] == "warn" {
			warned = true
		}
	}
	if !warned {
		t.Fatal("the drop was silent")
	}
}

// The browser is offered only where a browser exists, and the permission floor asks
// before it opens anything: the wildcard in the default policy would otherwise let a
// tool that starts a process and reaches the network through unseen.
func TestTheBrowserIsOfferedOnlyWhenOneExistsAndAlwaysAsks(t *testing.T) {
	h := newHarness(t)
	_, found := h.eng.Tools().Get("browser")
	if found != tool.BrowserAvailable(h.cfg) {
		t.Fatalf("browser registered=%v, available=%v", found, tool.BrowserAvailable(h.cfg))
	}
	var floored bool
	for _, r := range policy.Defaults() {
		if r.Action == "browser" && r.Resource == "*" && r.Effect == policy.Ask {
			floored = true
		}
	}
	if !floored {
		t.Fatal("the browser has no permission floor; the default wildcard would let it run unasked")
	}
}
