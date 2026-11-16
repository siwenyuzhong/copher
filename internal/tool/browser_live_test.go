package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
)

// The unit tests say what the tool would ask for. This one says the browser answers,
// on the machine that has a browser: launch, navigate, click, read, screenshot. It is
// skipped wherever no Chromium was found, and it is the only evidence that the DevTools
// code is not a well-shaped guess.

func liveEnv(t *testing.T) *Env {
	t.Helper()
	if _, err := resolveChrome(config.Browser{}); err != nil {
		t.Skipf("no browser here: %v", err)
	}
	cfg := &config.Config{Browser: config.Browser{Headless: true}}
	env := &Env{SessionID: "live-" + t.Name(), Config: cfg}
	t.Cleanup(func() { CloseAllBrowsers() })
	return env
}

func callLive(t *testing.T, env *Env, in map[string]any) Result {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := Browser{}.Execute(ctx, env, raw)
	if err != nil {
		t.Fatalf("%v: %v", in, err)
	}
	return res
}

// A page the browser makes itself: no network, so the test says something about the
// tool rather than about the route from this machine to a web server. The spaces are
// written as %20 because a data: URL is still a URL.
const sample = `data:text/html,<h1%20id=t>hello%20browser</h1>` +
	`<button%20id=b%20onclick="document.getElementById('t').textContent='clicked'">press</button>`

func TestLiveBrowserReadsAndClicksAPage(t *testing.T) {
	env := liveEnv(t)
	nav := callLive(t, env, map[string]any{"action": "navigate", "url": sample})
	if !strings.Contains(nav.Output, "hello browser") {
		t.Fatalf("navigate did not report the heading:\n%s", nav.Output)
	}

	callLive(t, env, map[string]any{"action": "click", "selector": "#b"})
	after := callLive(t, env, map[string]any{"action": "read"})
	// The click had to reach the page: this is the difference between a browser that
	// renders and one that merely loads.
	if !strings.Contains(after.Output, "clicked") {
		t.Fatalf("the click did not change the document:\n%s", after.Output)
	}

	val := callLive(t, env, map[string]any{"action": "eval", "expression": "1 + 1"})
	if !strings.Contains(val.Output, "2") {
		t.Fatalf("eval: %s", val.Output)
	}

	if _, err := (Browser{}).Execute(context.Background(), env,
		json.RawMessage(`{"action":"click","selector":"#nothing-here"}`)); err == nil {
		t.Fatal("a selector matching nothing was reported as a click")
	}
}

func TestLiveBrowserTakesAPictureTheModelCanSee(t *testing.T) {
	env := liveEnv(t)
	callLive(t, env, map[string]any{"action": "navigate", "url": sample})
	res := callLive(t, env, map[string]any{"action": "screenshot"})

	paths := ImagesOf(res.Data)
	if len(paths) != 1 {
		t.Fatalf("no picture came back: data=%+v", res.Data)
	}
	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatalf("the named file is not there: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the screenshot is not a png: %v", err)
	}
	if b := img.Bounds(); b.Dx() < 100 || b.Dy() < 100 {
		t.Fatalf("the screenshot is %dx%d, which is not a rendered page", b.Dx(), b.Dy())
	}
	// A blank capture would be the failure mode nobody notices: the model is shown
	// pixels and cannot tell a rendered page from an empty viewport.
	var coloured bool
	b := img.Bounds()
	for x := b.Min.X; x < b.Max.X && !coloured; x += 7 {
		for y := b.Min.Y; y < b.Max.Y; y += 7 {
			r, g, bl, _ := img.At(x, y).RGBA()
			if r < 0xF000 || g < 0xF000 || bl < 0xF000 {
				coloured = true
				break
			}
		}
	}
	if !coloured {
		t.Fatal("the screenshot is uniformly white: nothing was rendered")
	}

	callLive(t, env, map[string]any{"action": "close"})
	if _, err := os.Stat(paths[0]); err != nil && os.IsNotExist(err) {
		// The picture outlives the browser: it is the evidence the turn produced.
		t.Logf("the screenshot was cleaned up with the browser at %s", paths[0])
	}
}
