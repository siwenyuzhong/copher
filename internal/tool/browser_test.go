package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

// What these tests pin down is the door, not the browser: which address the tool will
// open, what the permission layer is told about a call, and where a screenshot is put.
// Opening a real browser is a separate, machine-dependent test.

func browserJSON(t *testing.T, in map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBrowserReachesAndIsNotTimed(t *testing.T) {
	b := Browser{}
	if b.Mutating() {
		t.Fatal("a browser writes nothing the session owns")
	}
	// The assertion that matters: Mutating is false and CanExecute is still true,
	// which is the case the second answer exists for.
	if !CanExecute(b) {
		t.Fatal("the browser starts a program and must be gated as an executer")
	}
	if !IsUntimed(b) {
		t.Fatal("a slow page is a wait, not a failure")
	}
	if b.Name() != "browser" {
		t.Fatalf("name = %q", b.Name())
	}
	// The schema's actions and the ones the code accepts are one list, or the model
	// is offered an action that answers "unknown".
	var schema struct {
		Properties struct {
			Action struct {
				Enum []string `json:"enum"`
			} `json:"action"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(b.Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	if strings.Join(schema.Properties.Action.Enum, ",") != strings.Join(browserActions, ",") {
		t.Fatalf("schema actions %v, code actions %v", schema.Properties.Action.Enum, browserActions)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Fatalf("required = %v", schema.Required)
	}
}

func TestBrowserAuthorizeNamesWhatIsAboutToHappen(t *testing.T) {
	b := Browser{}
	cases := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"action": "navigate", "url": "https://example.com/x"}, "https://example.com/x"},
		{map[string]any{"action": "eval", "expression": "1"}, "browser:eval"},
		{map[string]any{"action": "screenshot"}, "browser:screenshot"},
		{map[string]any{"action": "read"}, "browser:read"},
	}
	for _, c := range cases {
		action, resources, err := b.Authorize(browserJSON(t, c.in))
		if err != nil {
			t.Fatalf("%v: %v", c.in, err)
		}
		if action != "browser" {
			t.Fatalf("action = %q, want the permission action browser", action)
		}
		if len(resources) != 1 || resources[0] != c.want {
			t.Fatalf("resources = %v, want %q", resources, c.want)
		}
	}
	// A missing url is refused before a person is asked to approve a blank.
	if _, _, err := b.Authorize(browserJSON(t, map[string]any{"action": "navigate"})); err == nil {
		t.Fatal("navigate without a url was accepted")
	}
	if _, _, err := b.Authorize(browserJSON(t, map[string]any{"action": "launch"})); err == nil {
		t.Fatal("an action that does not exist was accepted")
	}
}

func TestBrowserPrivateAddressPolicy(t *testing.T) {
	b := Browser{}
	// Loopback is the dev-server case visual verification exists for: open with the
	// switch off, so a local preview never needs configuration to be checked.
	loopback := []string{
		"http://127.0.0.1:8080/",
		"http://localhost:3000/",
		"http://[::1]/",
		"http://127.0.0.53/",
	}
	for _, u := range loopback {
		if _, err := b.checkURL(u, false); err != nil {
			t.Fatalf("%s refused with allowPrivate off: %v", u, err)
		}
		if _, err := b.checkURL(u, true); err != nil {
			t.Fatalf("%s refused with allowPrivate on: %v", u, err)
		}
	}
	private := []string{
		"http://192.168.0.1/",
		"http://10.0.0.5/",
		"http://169.254.1.1/",
	}
	for _, u := range private {
		if _, err := b.checkURL(u, false); err == nil {
			t.Fatalf("%s was opened with allowPrivate off", u)
		}
		if _, err := b.checkURL(u, true); err != nil {
			t.Fatalf("%s refused with allowPrivate on: %v", u, err)
		}
	}
	public, err := b.checkURL("https://example.com/", false)
	if err != nil {
		t.Fatal(err)
	}
	if public != "https://example.com/" {
		t.Fatalf("normalised to %q", public)
	}
	// The two non-network schemes kept narrow on purpose: the blank page a tab starts
	// on, and a document built in the call, which is how the browser is exercised with
	// no route to the internet at all.
	for _, u := range []string{"about:blank", `data:text/html,<h1>hi</h1>`} {
		if _, err := b.checkURL(u, false); err != nil {
			t.Fatalf("%s was refused: %v", u, err)
		}
	}
	for _, u := range []string{"", "javascript:alert(1)", "file:///etc/passwd", "ftp://example.com/", "chrome://settings"} {
		if _, err := b.checkURL(u, false); err == nil {
			t.Fatalf("%q should never be opened", u)
		}
	}
}

func TestResolveChromeHonoursTheConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "chrome")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveChrome(config.Browser{ChromePath: bin})
	if err != nil {
		t.Fatal(err)
	}
	if got != bin {
		t.Fatalf("got %q, want %q", got, bin)
	}
	// A directory is not a browser, and saying so beats launching it.
	if _, err := resolveChrome(config.Browser{ChromePath: dir}); err == nil {
		t.Fatal("a directory was accepted as the browser path")
	}
	if _, err := resolveChrome(config.Browser{ChromePath: filepath.Join(dir, "nope")}); err == nil {
		t.Fatal("a missing path was accepted")
	}
	// The home prefix is what a configuration file in dotfiles needs to stay
	// portable; without it the same config breaks on the next machine.
	t.Setenv("HOME", dir)
	if got, err := resolveChrome(config.Browser{ChromePath: "~/chrome"}); err != nil || got != bin {
		t.Fatalf("home expansion: %q, %v", got, err)
	}
}

func TestChromeDiscoveryReportsWhereItLooked(t *testing.T) {
	// Discovery depends on the machine, so the assertion is about the answer's shape:
	// either a real executable, or a message that names the knob to set.
	path, err := resolveChrome(config.Browser{})
	if err != nil {
		if !strings.Contains(err.Error(), "browser.chromePath") {
			t.Fatalf("the failure does not tell anybody what to do: %v", err)
		}
		return
	}
	if fi, statErr := os.Stat(path); statErr != nil || fi.IsDir() {
		t.Fatalf("discovery answered %q, which is not a file", path)
	}
	if !BrowserAvailable(nil) {
		t.Fatal("BrowserAvailable disagreed with discovery")
	}
}

func TestChromeCandidatesCoverThePlacesBrowsersLive(t *testing.T) {
	cands := chromeCandidates()
	if len(cands) == 0 {
		t.Fatal("no candidate locations at all")
	}
	var joined string
	for _, c := range cands {
		joined += c + "\n"
	}
	// The Playwright cache is only a candidate when a browser is actually downloaded
	// there; the list is built from globs, so a machine with an empty (or
	// webkit-only) cache legitimately has no such entry.
	for _, want := range []string{"Google Chrome.app"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("nothing looked in a %s location:\n%s", want, joined)
		}
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, "Library", "Caches", "ms-playwright", "chromium")); err != nil {
		t.Skipf("no playwright chromium in the cache: %v", err)
	}
	if !strings.Contains(joined, "ms-playwright") {
		t.Fatalf("a playwright chromium is installed but nothing looked there:\n%s", joined)
	}
}

func TestJsSelectorIsOneQuotedLiteral(t *testing.T) {
	// A selector is the model's string reaching a page. Embedded raw, it would be
	// code; the only acceptable form is the quoted one.
	nasty := `a");alert(1);//`
	expr := jsWithElement(nasty, `return {ok:"x"};`)
	if strings.Contains(expr, `querySelector(a"`) {
		t.Fatalf("the selector was inserted raw into the expression: %s", expr)
	}
	if !strings.Contains(expr, "querySelector("+jsQuote(nasty)+")") {
		t.Fatalf("the selector is not passed as the JSON literal: %s", expr)
	}
	if n := strings.Count(expr, jsQuote(nasty)); n != 2 {
		t.Fatalf("selector appears %d times, want the lookup and the miss message", n)
	}
	// A newline or a quote in the string cannot end up as raw script.
	lit := jsQuote("he said \"hi\"\nnext")
	if strings.ContainsAny(lit, "\n") {
		t.Fatalf("a newline survived into the literal: %q", lit)
	}
	if !strings.HasPrefix(lit, `"`) || !strings.HasSuffix(lit, `"`) {
		t.Fatalf("the literal is not quoted: %q", lit)
	}
	if !strings.Contains(lit, `\n`) {
		t.Fatalf("a newline was not escaped: %q", lit)
	}
}

func TestElementResultReadsThePageAnswer(t *testing.T) {
	ok, err := elementResult(map[string]any{"ok": "clicked button#go"}, "button")
	if err != nil || ok != "clicked button#go" {
		t.Fatalf("ok = %q, err = %v", ok, err)
	}
	if _, err := elementResult(map[string]any{"error": "no element matches #x"}, "#x"); err == nil {
		t.Fatal("a miss was reported as a click")
	}
	if _, err := elementResult(map[string]any{}, "#x"); err == nil {
		t.Fatal("an answer with neither ok nor error was accepted")
	}
}

func TestDevToolsAddressLine(t *testing.T) {
	line := "DevTools listening on ws://127.0.0.1:51234/devtools/browser/6b1c-2d3"
	if got := devToolsAddress(line); got != "ws://127.0.0.1:51234/devtools/browser/6b1c-2d3" {
		t.Fatalf("got %q", got)
	}
	for _, no := range []string{"", "WARNING: something", "ws://127.0.0.1:1/devtools/browser/x"} {
		if got := devToolsAddress(no); got != "" {
			t.Fatalf("%q parsed as %q", no, got)
		}
	}
}

func TestStoppingABrowserThatIsNotRunningIsQuiet(t *testing.T) {
	if err := stopBrowser("no-such-session"); err != nil {
		t.Fatalf("closing an unstarted browser: %v", err)
	}
	CloseAllBrowsers()
	CloseAllBrowsers()
}

func TestImagesOfAcceptsBothShapes(t *testing.T) {
	if got := ImagesOf(map[string]any{ImageArtifact: "/tmp/a.png"}); len(got) != 1 || got[0] != "/tmp/a.png" {
		t.Fatalf("one path: %v", got)
	}
	got := ImagesOf(map[string]any{ImageArtifact: []any{"/tmp/a.png", "", 5}})
	if len(got) != 1 || got[0] != "/tmp/a.png" {
		t.Fatalf("list: %v", got)
	}
	for _, d := range []map[string]any{nil, {}, {"other": "x"}, {ImageArtifact: ""}, {ImageArtifact: 5}} {
		if len(ImagesOf(d)) != 0 {
			t.Fatalf("%v produced images", d)
		}
	}
}

func TestBrowserExecuteWithoutAnActionDoesNotTouchTheMachine(t *testing.T) {
	// Every input error has to be answered before the browser is looked for: a typo
	// that starts a process is a process the user did not approve.
	env := &Env{Config: &config.Config{}}
	for _, in := range []map[string]any{{"action": "launch"}, {"action": "navigate"}, {"action": "click"}, {"action": "type"}} {
		if _, err := (Browser{}).Execute(context.Background(), env, browserJSON(t, in)); err == nil {
			t.Fatalf("%v was accepted", in)
		}
	}
}

func TestBrowserLocatedAnswerDistinguishesStaleFromMiss(t *testing.T) {
	loc, err := readLocated(map[string]any{"x": 12.5, "y": 40.0, "desc": "button#go"})
	if err != nil || loc.X != 12.5 || loc.Y != 40.0 || loc.Desc != "button#go" {
		t.Fatalf("located = %+v, %v", loc, err)
	}
	if _, err := readLocated(map[string]any{"stale": "ref #2 is gone"}); err == nil || !strings.Contains(err.Error(), "stale") && !strings.Contains(err.Error(), "ref #2") {
		t.Fatalf("stale error = %v", err)
	}
	if _, err := readLocated(map[string]any{"error": "no element"}); err == nil {
		t.Fatal("an error answer was accepted")
	}
	if _, err := readLocated(map[string]any{}); err == nil {
		t.Fatal("an empty answer was accepted")
	}
}

func TestBrowserRefReachesTheLookupAsANumber(t *testing.T) {
	// A ref is a portal into a JS array: anything that is not "#N" must stay quoted
	// data, never turn into an index or an expression in the page.
	expr := jsWithTarget("", `#2;alert(1)`, `return {x:1,y:2,desc:"d"};`)
	if !strings.Contains(expr, `const ref = "#2;alert(1)";`) || strings.Contains(expr, `const ref = #2`) {
		t.Fatalf("ref was not kept as a quoted literal:\n%s", expr)
	}
	if !strings.Contains(expr, `/^[#@]?(\d+)$/`) {
		t.Fatalf("ref parser missing from the lookup:\n%s", expr)
	}
}
