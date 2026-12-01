package httpapi_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"copher/internal/ambient"
	copherapp "copher/internal/app"
	"copher/internal/config"
)

func TestDeleteAmbientTaskEndpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "ambient-delete.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{
			{"id": "amb_failed", "mode": "wake", "sessionID": "ses_failed", "input": "failed fixture", "status": "error", "createdAt": now, "updatedAt": now},
			{"id": "amb_done", "mode": "wake", "sessionID": "ses_done", "input": "done fixture", "status": "done", "createdAt": now, "updatedAt": now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "secret", http: ts.Client()}

	res, data := c.do(http.MethodDelete, "/api/ambient/tasks/amb_failed", "secret", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete failed task -> %d: %s", res.StatusCode, data)
	}
	var report ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog", nil, &report)
	if len(report.Failed) != 0 || len(report.Completed) != 1 || report.Completed[0].ID != "amb_done" {
		t.Fatalf("report after deletion = %+v", report)
	}
	res, data = c.do(http.MethodDelete, "/api/ambient/tasks/amb_failed", "secret", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("repeat deletion -> %d: %s", res.StatusCode, data)
	}
}

func TestWakeWatchdogBriefOmitsOnlyTheFullResult(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "watchdog.db"))
	t.Setenv("COPHER_MODEL", "")

	ambientDir := filepath.Join(copherapp.StateDir(), "ambient")
	if err := os.MkdirAll(ambientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := json.Marshal(map[string]any{
		"modes": map[string]any{"wake": map[string]any{"enabled": true}},
		"tasks": []map[string]any{{
			"id": "amb_done", "mode": "wake", "sessionID": "ses_done",
			"input": "fixture", "status": "done",
			"result": "# 完整结果\n正文", "resultBrief": "完整结果 正文",
			"createdAt": now, "updatedAt": now,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ambientDir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = "secret"
	cfg.Compaction.Auto = false
	application, err := copherapp.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	ts := httptest.NewServer(application.Handler())
	defer ts.Close()
	c := &api{t: t, base: ts.URL, token: "secret", http: ts.Client()}

	var full ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog", nil, &full)
	if len(full.Completed) != 1 || full.Completed[0].Result != "# 完整结果\n正文" {
		t.Fatalf("full report = %+v", full)
	}
	var brief ambient.WakeWatchdogReport
	c.json(http.MethodGet, "/api/ambient/wakewatchdog?brief=1", nil, &brief)
	if len(brief.Completed) != 1 {
		t.Fatalf("brief report = %+v", brief)
	}
	if brief.Completed[0].Result != "" {
		t.Fatalf("brief response retained full result: %q", brief.Completed[0].Result)
	}
	if brief.Completed[0].ResultBrief != "完整结果 正文" {
		t.Fatalf("brief response lost summary: %q", brief.Completed[0].ResultBrief)
	}
}
