package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2026.11.10", "2026.11.10", 0},
		{"2026.11.9", "2026.11.10", -1},
		{"2026.11.10", "2026.11.9", 1},
		{"2026.11.9", "2026.11.10", -1}, // numeric, not string: "9" > "10" lexically
		{"1.2", "1.2.0", 0},
		{"1.2.1", "1.2", 1},
		{"0.9.0", "1.0.0", -1},
		{"2026.12.1", "2026.11.30", 1},
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func manifestJSON(version string, platforms map[string]Platform) string {
	b, _ := json.Marshal(Manifest{Version: version, Notes: "测试版本", Platforms: platforms})
	return string(b)
}

func TestCheckManifest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, manifestJSON("2026.11.12", map[string]Platform{
			PlatformKey(): {URL: "https://example.com/copher", SHA256: "abc"},
		}))
	}))
	defer srv.Close()

	c, err := CheckManifest(context.Background(), "2026.11.10", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Newer || c.Latest != "2026.11.12" || c.Current != "2026.11.10" {
		t.Fatalf("unexpected check: %+v", c)
	}
	if c.Platform == nil || c.Platform.URL == "" {
		t.Fatalf("platform artifact missing: %+v", c)
	}

	// Same version: not newer.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, manifestJSON("2026.11.10", nil))
	}))
	defer srv2.Close()
	c2, err := CheckManifest(context.Background(), "2026.11.10", srv2.URL)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Newer {
		t.Fatalf("same version reported newer: %+v", c2)
	}
	if c2.Platform != nil {
		t.Fatalf("no platform entry should mean nil artifact: %+v", c2)
	}
}

func TestFetchRejectsBrokenManifests(t *testing.T) {
	cases := []struct {
		name, body string
		status     int
	}{
		{"not json", "<html>hi</html>", 200},
		{"no version", `{"platforms":{}}`, 200},
		{"http error", "", 404},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}))
			defer srv.Close()
			if _, err := Fetch(context.Background(), srv.URL); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestApplyReplacesTheBinary(t *testing.T) {
	payload := []byte("#!/bin/sh\necho new-version\n")
	sum := sha256.Sum256(payload)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			fmt.Fprint(w, manifestJSON("2026.11.12", map[string]Platform{
				PlatformKey(): {URL: srv.URL + "/copher", SHA256: hex.EncodeToString(sum[:])},
			}))
		case "/copher":
			w.Write(payload)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	target := filepath.Join(dir, "copher")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}

	c, err := CheckManifest(context.Background(), "2026.11.10", srv.URL+"/latest.json")
	if err != nil {
		t.Fatal(err)
	}
	var progress []string
	if err := Apply(context.Background(), c, target, func(s string) { progress = append(progress, s) }); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("binary not replaced: %q", got)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("replaced file is not executable: %v", info.Mode())
	}
	if len(progress) == 0 {
		t.Fatal("no progress reported")
	}
	// No temp file left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".copher-update-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestApplyRejectsBadChecksum(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			fmt.Fprint(w, manifestJSON("2026.11.12", map[string]Platform{
				PlatformKey(): {URL: srv.URL + "/copher", SHA256: strings.Repeat("00", 32)},
			}))
		case "/copher":
			w.Write([]byte("tampered"))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	target := filepath.Join(dir, "copher")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, err := CheckManifest(context.Background(), "2026.11.10", srv.URL+"/latest.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), c, target, nil); err == nil {
		t.Fatal("expected checksum failure")
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old" {
		t.Fatalf("target touched despite bad checksum: %q", got)
	}
}

func TestApplyWithoutPlatformFails(t *testing.T) {
	c := &Check{Latest: "2026.11.12"}
	if err := Apply(context.Background(), c, filepath.Join(t.TempDir(), "copher"), nil); err == nil {
		t.Fatal("expected missing-platform error")
	}
}

func TestManifestURLOverride(t *testing.T) {
	t.Setenv("COPHER_UPDATE_URL", "https://staging.example.com/update/latest.json")
	if got := ManifestURL(); got != "https://staging.example.com/update/latest.json" {
		t.Fatalf("override ignored: %s", got)
	}
	t.Setenv("COPHER_UPDATE_URL", "")
	if got := ManifestURL(); got != DefaultManifestURL {
		t.Fatalf("default wrong: %s", got)
	}
	if !strings.Contains(DefaultManifestURL, "copher.me/update/") {
		t.Fatalf("default manifest should live under /update: %s", DefaultManifestURL)
	}
}
