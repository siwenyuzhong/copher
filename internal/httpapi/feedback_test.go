package httpapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/httpapi"
)

func newFeedbackAPI(t *testing.T, cfg *config.Config) *api {
	t.Helper()
	srv := httpapi.New(httpapi.Deps{
		Cfg: cfg,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &api{t: t, base: ts.URL, token: cfg.Server.Token, http: ts.Client()}
}

func writeFeedbackReport(t *testing.T, workdir string) {
	t.Helper()
	dir := filepath.Join(workdir, ".copher", "feedback", "2026-12-01-bug")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# Copher feedback\n\n- Type: bug\n- Title: test defect\n- Date: 2026-12-01\n\n## Actual behavior\nsomething broke\n"
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListFeedbackIsAlwaysAvailable(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Token = "testtoken"
	cfg.Workdir = t.TempDir()
	writeFeedbackReport(t, cfg.Workdir)
	a := newFeedbackAPI(t, cfg)
	res, data := a.do(http.MethodGet, "/api/feedback", a.token, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET -> %d: %s", res.StatusCode, data)
	}
	if !strings.Contains(string(data), "test defect") {
		t.Fatalf("report missing from listing: %s", data)
	}
	if !strings.Contains(string(data), `"canSend":false`) {
		t.Fatalf("closed gates not reflected: %s", data)
	}
}

func TestSendFeedbackRefusedWithoutConsent(t *testing.T) {
	cfg := config.Default()
	cfg.Server.Token = "testtoken"
	cfg.Workdir = t.TempDir()
	cfg.Feedback = config.Feedback{Enabled: true, Endpoint: "http://127.0.0.1:1", Consent: false, Redact: true}
	writeFeedbackReport(t, cfg.Workdir)
	a := newFeedbackAPI(t, cfg)
	res, data := a.do(http.MethodPost, "/api/feedback/send", a.token, nil)
	if res.StatusCode == http.StatusOK {
		t.Fatalf("send should be blocked without consent: %s", data)
	}
}

func TestSetFeedbackConsentUpdatesConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	cfg := config.Default()
	cfg.Server.Token = "[redacted assigned secret]"
	cfg.Workdir = t.TempDir()
	a := newFeedbackAPI(t, cfg)
	res, data := a.do(http.MethodPatch, "/api/feedback/consent", a.token, map[string]any{"consent": true})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("PATCH -> %d: %s", res.StatusCode, data)
	}
	if !cfg.Feedback.Consent {
		t.Fatal("in-memory consent was not updated")
	}
	if !strings.Contains(string(data), `"consent":true`) {
		t.Fatalf("response missing consent: %s", data)
	}
}
