package feedback

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
)

const sampleReport = `# Copher feedback

- Type: bug
- Title: session resurrects after delete
- Copher version: 1.4.10
- Date: 2026-12-01

## Expected behavior
Deleted session stays deleted.

## Actual behavior
Row comes back when a turn finishes.

## Steps to reproduce
1. Start a session
2. Delete it mid-turn

## Involved commands / tools / files
DELETE /api/sessions/<id>, internal/agent/engine.go

## Workaround
none
`

// A credential-shaped value assembled at runtime so no real secret ever appears
// in this file. The built-in redactor must mask it before a report is posted.
func credentialFixture() string { return "ghp_" + strings.Repeat("A", 24) }

func writeReport(t *testing.T, workdir, name, text string) {
	t.Helper()
	dir := filepath.Join(Dir(workdir), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListParsesReports(t *testing.T) {
	wd := t.TempDir()
	writeReport(t, wd, "2026-12-01-delete", sampleReport)
	reports, err := List(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	r := reports[0]
	if r.Title != "session resurrects after delete" {
		t.Errorf("title = %q", r.Title)
	}
	if r.CopherVersion != "1.4.10" {
		t.Errorf("version = %q", r.CopherVersion)
	}
	if !strings.Contains(r.Steps, "Delete it mid-turn") {
		t.Errorf("steps lost the multi-line body: %q", r.Steps)
	}
	if r.SourcePath == "" {
		t.Error("source path not recorded")
	}
}

func TestListMissingDirIsEmpty(t *testing.T) {
	reports, err := List(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 0 {
		t.Fatalf("reports = %v, want none", reports)
	}
}

func TestCanSendRequiresAllGates(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Feedback
		want bool // blocked?
	}{
		{"all closed", config.Feedback{}, true},
		{"enabled only", config.Feedback{Enabled: true}, true},
		{"enabled + endpoint", config.Feedback{Enabled: true, Endpoint: "http://x"}, true},
		{"no consent", config.Feedback{Enabled: true, Endpoint: "http://x", Consent: false}, true},
		{"all open", config.Feedback{Enabled: true, Endpoint: "http://x", Consent: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blocked := CanSend(tc.cfg) != ""
			if blocked != tc.want {
				t.Fatalf("blocked = %v, want %v (reason %q)", blocked, tc.want, CanSend(tc.cfg))
			}
		})
	}
}

func TestSendRefusesWhenClosed(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	wd := t.TempDir()
	writeReport(t, wd, "r", sampleReport)
	_, err := Send(context.Background(), wd, config.Feedback{Enabled: true, Endpoint: srv.URL, Consent: false}, nil)
	if err == nil {
		t.Fatal("expected refusal without consent")
	}
	if called {
		t.Fatal("collector was called without consent")
	}
}

func TestSendPostsDingTalkMessageRedacted(t *testing.T) {
	var got dingTalkMessage
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content-type = %q", r.Header.Get("Content-Type"))
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		bodies = append(bodies, buf.String())
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	wd := t.TempDir()
	secret := strings.Replace(sampleReport, "internal/agent/engine.go",
		"internal/agent/engine.go token="+credentialFixture(), 1)
	writeReport(t, wd, "r", secret)
	cfg := config.Feedback{Enabled: true, Endpoint: srv.URL, Consent: true, Redact: true}
	n, err := Send(context.Background(), wd, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("sent = %d, want 1", n)
	}
	if len(bodies) != 1 {
		t.Fatalf("webhook got %d posts", len(bodies))
	}
	if got.MsgType != "text" {
		t.Errorf("msgtype = %q, want text", got.MsgType)
	}
	content := got.Text.Content
	if !strings.Contains(content, "session resurrects after delete") {
		t.Errorf("title missing from message: %q", content)
	}
	if strings.Contains(content, credentialFixture()) {
		t.Errorf("credential leaked to webhook")
	}
	if !strings.Contains(content, "[redacted ") {
		t.Errorf("redaction marker missing from message: %q", content)
	}
}

func TestSendNoReportsIsNoop(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	cfg := config.Feedback{Enabled: true, Endpoint: srv.URL, Consent: true, Redact: true}
	n, err := Send(context.Background(), t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || called {
		t.Fatalf("n=%d called=%v, want no send", n, called)
	}
}

func TestParseUnknownsBecomeEmpty(t *testing.T) {
	r := Parse("# Copher feedback\n\n- Title: x\n- Date: unknown\n\n## Workaround\nunknown\n", "p")
	if r.Date != "" {
		t.Errorf("date = %q, want empty for 'unknown'", r.Date)
	}
	if r.Workaround != "" {
		t.Errorf("workaround = %q, want empty", r.Workaround)
	}
}
