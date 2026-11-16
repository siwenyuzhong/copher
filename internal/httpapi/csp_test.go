package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"copher/internal/config"
	"copher/internal/httpapi"
)

// lines is a log sink the test may read while a request goroutine is still writing to
// it, which is the whole reason it exists: a bare buffer is one unsynchronised read
// away from a race the detector is entitled to find.
type lines struct {
	mu    sync.Mutex
	items []string
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			l.items = append(l.items, line)
		}
	}
	return len(p), nil
}

func (l *lines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.items...)
}

// cspShell is a server with nothing but the routes and a page to serve: the policy and
// its intake do not read a session, so they do not need the rest of the application.
type cspShell struct {
	client *http.Client
	base   string
	log    *lines
}

func newCSPShell(t *testing.T, dir string) *cspShell {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "csp.db"))
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	log := &lines{}
	ts := httptest.NewServer(httpapi.New(httpapi.Deps{
		Cfg: cfg,
		Log: slog.New(slog.NewTextHandler(log, nil)),
	}).Handler())
	t.Cleanup(ts.Close)
	return &cspShell{client: ts.Client(), base: ts.URL, log: log}
}

func (c *cspShell) get(t *testing.T, path string) (int, http.Header) {
	t.Helper()
	res, err := c.client.Get(c.base + path)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res.StatusCode, res.Header
}

// postReport is how a browser sends one: no credential, the JSON as the body, and a
// content type no handler here bothers to check.
func (c *cspShell) postReport(t *testing.T, body any) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, c.base+"/api/csp-report", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/csp-report")
	res, err := c.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res.StatusCode
}

// TestThePolicyIsOnDocumentsOnly pins the shape of the delivery: every HTML this
// binary serves is labelled, and the bytes that are not a document are left alone. The
// paths are the ones the embed always answers — the entry page at both of its names,
// the /ui/ alias, a dot-less in-page route that falls back to the entry page, and the
// export's own error page.
func TestThePolicyIsOnDocumentsOnly(t *testing.T) {
	c := newCSPShell(t, t.TempDir())
	for _, path := range []string{"/", "/index.html", "/ui/", "/ui/sessions/abc", "/404.html"} {
		status, head := c.get(t, path)
		if status != http.StatusOK {
			t.Fatalf("%s = %d, want the page", path, status)
		}
		policy := head.Get("Content-Security-Policy-Report-Only")
		if policy == "" {
			t.Fatalf("%s carried no policy", path)
		}
		for _, want := range []string{
			"default-src 'self'",
			"frame-ancestors 'none'",
			"base-uri 'none'",
			"object-src 'none'",
			"form-action 'self'",
			"report-uri /api/csp-report",
		} {
			if !strings.Contains(policy, want) {
				t.Errorf("%s policy is missing %q: %s", path, want, policy)
			}
		}
		// Enforcing already would be the risk this file exists to avoid.
		if got := head.Get("Content-Security-Policy"); got != "" {
			t.Errorf("%s got an enforcing policy: %s", path, got)
		}
	}
}

func TestNoPolicyOnNonDocuments(t *testing.T) {
	c := newCSPShell(t, t.TempDir())
	for _, path := range []string{"/icon.svg", "/index.txt"} {
		status, head := c.get(t, path)
		if status != http.StatusOK {
			t.Fatalf("%s = %d", path, status)
		}
		if got := head.Get("Content-Security-Policy-Report-Only"); got != "" {
			t.Errorf("%s carried a policy: %s", path, got)
		}
	}
}

func TestCSPReportsReachTheLogOnce(t *testing.T) {
	c := newCSPShell(t, t.TempDir())

	report := map[string]any{"csp-report": map[string]any{
		"document-url":       "http://127.0.0.1:42090/ui/sessions",
		"violated-directive": "script-src 'self' http://elsewhere.example/x.js",
		"blocked-url":        "http://elsewhere.example/x.js",
		"script-url":         "http://127.0.0.1:42090/_next/static/chunks/app/page.js",
	}}
	for i := 0; i < 3; i++ {
		if got := c.postReport(t, report); got != http.StatusNoContent {
			t.Fatalf("report %d = %d, want 204", i, got)
		}
	}
	got := c.log.all()
	if len(got) != 1 {
		t.Fatalf("three identical reports wrote %d lines, want 1: %v", len(got), got)
	}
	for _, want := range []string{"content security policy violation", "elsewhere.example", "/ui/sessions", "script-src"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the report line is missing %q: %s", want, got[0])
		}
	}

	// The report-to shape carries no envelope: the same fields sit at the top level, and
	// an intake that understood only one of the two would quietly stop reporting.
	if got := c.postReport(t, map[string]any{
		"document-url":        "http://127.0.0.1:42090/",
		"effective-directive": "img-src",
		"blocked-url":         "https://avatars.example/a.png",
	}); got != http.StatusNoContent {
		t.Fatalf("bare report = %d", got)
	}
	if len(c.log.all()) != 2 {
		t.Fatalf("the bare report was not logged: %v", c.log.all())
	}

	// A body with no violation in it says nothing at all.
	for _, junk := range []any{"a string", []any{1, 2}, map[string]any{"x": 1}} {
		if got := c.postReport(t, junk); got != http.StatusNoContent {
			t.Fatalf("junk report = %d", got)
		}
	}
	if got := c.log.all(); len(got) != 2 {
		t.Fatalf("a body with no violation in it was logged: %v", got)
	}
}

// TestCSPReportsStopBeingLogged keeps the intake honest about being unauthenticated:
// whatever can make the page break a rule can make it post forever, so the answer is a
// fixed number of lines rather than an unbounded one. The number is cspLogged.
func TestCSPReportsStopBeingLogged(t *testing.T) {
	c := newCSPShell(t, t.TempDir())
	for i := 0; i < 150; i++ {
		c.postReport(t, map[string]any{"csp-report": map[string]any{
			"document-url":       "http://127.0.0.1:42090/",
			"violated-directive": "script-src",
			"blocked-url":        "http://elsewhere.example/" + strconv.Itoa(i),
		}})
	}
	if got := len(c.log.all()); got != 100 {
		t.Fatalf("logged %d distinct violations, want the budget of 100", got)
	}
}
