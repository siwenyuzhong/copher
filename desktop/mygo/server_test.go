package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStartSidecar exercises the full loopback chain without a GUI: it starts
// a real `copher serve` as the sidecar, waits for /healthz, checks the URL the
// window would receive, and confirms the process can be stopped.
//
// Run with a built copher binary:
//
//	COPHER_SIDECAR=/path/to/copher go test ./...
//
// When COPHER_SIDECAR is unset the test is skipped so `go test ./...` stays
// hermetic in CI without a built backend.
func TestStartSidecar(t *testing.T) {
	bin := os.Getenv("COPHER_SIDECAR")
	if bin == "" {
		t.Skip("COPHER_SIDECAR not set; skipping live sidecar test")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("sidecar binary %q: %v", bin, err)
	}
	dir := t.TempDir()
	cfg := sidecarConfig{
		Binary:   bin,
		StateDir: dir,
		LogPath:  filepath.Join(dir, "copher-serve.log"),
		Version:  appVersion,
	}
	const testPort = 42115 // inside the shell's 42110–42129 range
	settings := Settings{Port: testPort, Token: "testtoken1234567890"}

	started, err := startSidecar(cfg, settings, dir)
	if err != nil {
		t.Fatalf("startSidecar: %v (log: %s)", err, readLog(cfg.LogPath))
	}
	t.Cleanup(started.Stop)

	// The port we asked for (free, in range) must be the one used.
	if started.Port != testPort {
		t.Fatalf("port = %d, want %d", started.Port, testPort)
	}
	// The main window's URL must NOT carry a token: the app signs in with its
	// own account, so the page must land on the login gate. The wake window
	// keeps the fragment token (see tokenURL).
	url := started.URL()
	if strings.Contains(url, "token=") {
		t.Fatalf("main URL should not carry a token: %s", url)
	}
	if !strings.Contains(url, "?v="+appVersion) {
		t.Fatalf("URL missing cache buster: %s", url)
	}
	if !strings.Contains(url, "shell=mygo") {
		t.Fatalf("URL missing shell marker: %s", url)
	}
	if !strings.Contains(started.tokenURL(), "#token="+settings.Token) {
		t.Fatalf("tokenURL missing fragment token: %s", started.tokenURL())
	}

	// /healthz must answer without the token (as the Tauri shell expects).
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", testPort))
	if err != nil {
		t.Fatalf("healthz: %v (log: %s)", err, readLog(cfg.LogPath))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("healthz status = %d", resp.StatusCode)
	}

	// /api/* must be protected by the token.
	resp2, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/sessions", testPort))
	if err != nil {
		t.Fatalf("api: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("api without token status = %d, want 401", resp2.StatusCode)
	}
}

func TestChoosePort(t *testing.T) {
	// Any free port in range should be accepted.
	p := choosePort(0)
	if p < portLo || p > portHi {
		t.Fatalf("choosePort(0) = %d, out of range", p)
	}
	// A preferred port outside the range must be ignored.
	if got := choosePort(9999); got < portLo || got > portHi {
		t.Fatalf("choosePort(9999) = %d, out of range", got)
	}
}

func TestNewToken(t *testing.T) {
	a, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 || a == b {
		t.Fatalf("bad tokens: %q %q", a, b)
	}
}

func TestSettingsStore(t *testing.T) {
	dir := t.TempDir()
	s := NewSettingsStore(dir)
	in := Settings{Workspace: "/tmp/work", Port: 42110, Token: "abc"}
	if err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	if got := s.Load(); got.Workspace != in.Workspace || got.Port != in.Port || got.Token != in.Token {
		t.Fatalf("Load = %+v, want %+v", got, in)
	}
}

func TestShellSyncPrefs(t *testing.T) {
	dir := t.TempDir()
	s := Shell{store: NewSettingsStore(dir)}

	s.SyncPrefs(map[string]string{"tagline": "所困皆有策", "theme": "pink"})
	prefs := s.StoredPrefs()
	if prefs["tagline"] != "所困皆有策" || prefs["theme"] != "pink" {
		t.Fatalf("StoredPrefs = %+v, want tagline/theme from SyncPrefs", prefs)
	}
	// A fresh store reading the same file must see the mirrored values.
	if got := NewSettingsStore(dir).Load().Tagline; got != "所困皆有策" {
		t.Fatalf("persisted tagline = %q", got)
	}

	// An unknown theme must not wipe the stored one (SyncTheme's old behaviour
	// is kept here too), and clearing the tagline is a real change.
	s.SyncPrefs(map[string]string{"theme": "bogus", "tagline": ""})
	prefs = s.StoredPrefs()
	if prefs["theme"] != "pink" || prefs["tagline"] != "" {
		t.Fatalf("StoredPrefs after clearing = %+v", prefs)
	}
}

func TestWaitHealthyTimeout(t *testing.T) {
	// Nothing is listening on a high port: it must fail promptly, not hang.
	start := time.Now()
	if err := waitHealthy(65530, 300*time.Millisecond); err == nil {
		t.Fatal("waitHealthy unexpectedly succeeded")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("waitHealthy took too long")
	}
}

func readLog(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}
