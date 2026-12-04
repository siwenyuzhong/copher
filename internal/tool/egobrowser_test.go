package tool

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The ego-browser CLI is not installed on this machine, so the scripts the tool
// builds cannot be run end to end here. What can and must be tested is that the
// tool shapes each call correctly: the action decoding, the JavaScript it
// emits, and the way it quotes values into that JavaScript. A script that names
// the wrong helper or targets the wrong Space would fail at runtime, far from the
// code that built it, so the shape is tested here instead.

func TestEgoBrowserDecodeActions(t *testing.T) {
	valid := []string{"navigate", "snapshot", "click", "type", "eval", "screenshot", "status", "close"}
	for _, a := range valid {
		in, err := decodeEgoBrowser(json.RawMessage(`{"action":"` + a + `"}`))
		if err != nil {
			t.Errorf("action %q: decode failed: %v", a, err)
			continue
		}
		if in.Action != a {
			t.Errorf("action %q: got %q", a, in.Action)
		}
	}
	if _, err := decodeEgoBrowser(json.RawMessage(`{"action":"fly"}`)); err == nil {
		t.Error("unknown action should be rejected")
	}
}

func TestEgoBrowserScriptsQuoteSpace(t *testing.T) {
	// The Space name must land in the script as a JS string literal, so a session
	// id with a quote or backslash cannot break out of the string and rewrite the
	// script.
	space := `copher-ses"x`
	for name, script := range map[string]string{
		"navigate":   scriptNavigate(space, "https://example.com"),
		"snapshot":   scriptSnapshot(space),
		"click":      scriptClick(space, "@12"),
		"type":       scriptType(space, "#q", "hello"),
		"eval":       scriptEval(space, "1+1"),
		"screenshot": scriptScreenshot(space, "/tmp/x.png", false),
	} {
		if !strings.Contains(script, `taskSpace("copher-ses\"x")`) {
			t.Errorf("%s: script does not quote the space name correctly:\n%s", name, script)
		}
	}
}

func TestEgoBrowserScriptsUsePageHelpers(t *testing.T) {
	space := "copher-test"
	// Each action must reach the page through the helpers ego-browser injects,
	// reusing the existing page or creating one when the Space has none. A script
	// that called a non-existent method would only fail at runtime.
	checks := map[string]struct{ want, notWant string }{
		"navigate":   {want: "page.goto", notWant: "captureScreenshot"},
		"snapshot":   {want: "page.snapshot()", notWant: "page.screenshot"},
		"click":      {want: "page.click", notWant: "page.typeText"},
		"type":       {want: "page.fill", notWant: "page.typeText"},
		"eval":       {want: "page.evaluate", notWant: "page.click"},
		"screenshot": {want: "page.screenshot({path", notWant: "page.snapshot()"},
	}
	for name, sc := range map[string]string{
		"navigate":   scriptNavigate(space, "https://example.com"),
		"snapshot":   scriptSnapshot(space),
		"click":      scriptClick(space, "@12"),
		"type":       scriptType(space, "#q", "hi"),
		"eval":       scriptEval(space, "1+1"),
		"screenshot": scriptScreenshot(space, "/tmp/x.png", true),
	} {
		c := checks[name]
		if !strings.Contains(sc, c.want) {
			t.Errorf("%s: script is missing %q:\n%s", name, c.want, sc)
		}
		if strings.Contains(sc, c.notWant) {
			t.Errorf("%s: script should not contain %q:\n%s", name, c.notWant, sc)
		}
	}
}

func TestEgoBrowserScriptsReuseOrCreatePage(t *testing.T) {
	// task.page(label) never creates a page and always returns a truthy handle, so
	// every script must pick an existing page or create one; the || newPage() form
	// is the only one that cannot be fooled by a missing label.
	space := "copher-test"
	for name, script := range map[string]string{
		"navigate":   scriptNavigate(space, "https://e.com"),
		"snapshot":   scriptSnapshot(space),
		"click":      scriptClick(space, "@1"),
		"type":       scriptType(space, "#q", "hi"),
		"eval":       scriptEval(space, "1"),
		"screenshot": scriptScreenshot(space, "/tmp/x.png", false),
	} {
		if !strings.Contains(script, "task.pages())[0] ?? await task.newPage()") {
			t.Errorf("%s: script does not reuse-or-create a page:\n%s", name, script)
		}
	}
}

func TestEgoBrowserAuthorize(t *testing.T) {
	b := EgoBrowser{}
	action, res, err := b.Authorize(json.RawMessage(`{"action":"navigate","url":"https://example.com"}`))
	if err != nil {
		t.Fatalf("navigate authorize: %v", err)
	}
	if action != "ego-browser" || len(res) != 1 || res[0] != "https://example.com" {
		t.Errorf("navigate authorize: got action=%s res=%v", action, res)
	}
	// navigate without a url is refused before the call.
	if _, _, err := b.Authorize(json.RawMessage(`{"action":"navigate"}`)); err == nil {
		t.Error("navigate without url should be refused")
	}
	// eval names its reach separately, the way Browser does.
	action, res, err = b.Authorize(json.RawMessage(`{"action":"eval","expression":"1"}`))
	if err != nil || action != "ego-browser" || res[0] != "ego-browser:eval" {
		t.Errorf("eval authorize: action=%s res=%v err=%v", action, res, err)
	}
}

func TestEgoBrowserAvailableWithoutCLI(t *testing.T) {
	// With no configured path and no env var and no binary on PATH, the tool is
	// not offered — a model should not be handed a tool that only says "not found".
	t.Setenv("EGO_BROWSER_PATH", "")
	t.Setenv("EGO_BROWSER", "")
	if EgoBrowserAvailable(nil) {
		t.Error("EgoBrowserAvailable should be false when no CLI is configured")
	}
}

func TestEgoBrowserAvailableWithEnvPath(t *testing.T) {
	// A path that points at a file makes the tool offered, the same way Browser
	// uses ChromePath. The path need not be a real browser — availability is about
	// the tool being reachable, not about a run succeeding.
	f := t.TempDir() + "/ego-browser"
	if err := writeFile(f, "#!/bin/sh\n"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EGO_BROWSER_PATH", f)
	if !EgoBrowserAvailable(nil) {
		t.Error("EgoBrowserAvailable should be true when EGO_BROWSER_PATH names a file")
	}
}

// writeFile writes a small file for the availability test.
func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o755)
}
