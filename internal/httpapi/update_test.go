package httpapi_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"copher/internal/update"
	"copher/internal/version"
)

// releaseHost serves a manifest newer than anything this build claims to be.
func releaseHost(t *testing.T, withPlatform bool) *httptest.Server {
	t.Helper()
	platforms := map[string]update.Platform{}
	if withPlatform {
		platforms[update.PlatformKey()] = update.Platform{URL: "https://example.com/copher", SHA256: "aa"}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := json.Marshal(update.Manifest{Version: "9999.1.1", Notes: "测试", Platforms: platforms})
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestUpdateCheck(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", nil)
	host := releaseHost(t, true)
	t.Setenv("COPHER_UPDATE_URL", host.URL+"/latest.json")

	req, _ := http.NewRequest(http.MethodGet, base+"/api/update/check", nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("check without token answered %d, want 401", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, base+"/api/update/check", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("check = %d", res.StatusCode)
	}
	var c update.Check
	if err := json.NewDecoder(res.Body).Decode(&c); err != nil {
		t.Fatal(err)
	}
	if !c.Newer || c.Latest != "9999.1.1" || c.Current != version.Version {
		t.Fatalf("unexpected check: %+v", c)
	}
	if c.Platform == nil {
		t.Fatalf("platform missing: %+v", c)
	}
}

func TestUpdateApplyWhenCurrent(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", nil)
	// Same version as this build: apply must answer "nothing to do" and touch
	// no file — the test binary is the executable it would otherwise replace.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":%q}`, version.Version)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("COPHER_UPDATE_URL", srv.URL+"/latest.json")

	req, _ := http.NewRequest(http.MethodPost, base+"/api/update/apply", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("apply = %d", res.StatusCode)
	}
	var out struct {
		Updated bool   `json:"updated"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Updated || out.Version != version.Version {
		t.Fatalf("unexpected apply result: %+v", out)
	}
}

func TestUpdateApplyWithoutPlatformFails(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", nil)
	host := releaseHost(t, false)
	t.Setenv("COPHER_UPDATE_URL", host.URL+"/latest.json")

	// Streaming answers 200 from the first line; the failure is the error line
	// in the body, not the status.
	req, _ := http.NewRequest(http.MethodPost, base+"/api/update/apply", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("body not one JSON line: %q (%v)", body, err)
	}
	if out.Error == "" {
		t.Fatalf("apply without a platform artifact answered no error: %q", body)
	}
}

// The apply stream reports the download as it runs: artifact bytes come from a
// slow local host, and the lines read off the stream must include progress
// rows before the final "updated" one.
func TestUpdateApplyStreamsProgress(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", nil)

	// The artifact host: a couple of chunks, checksummed the way the manifest
	// says, so Apply reaches its rename against the test binary — which is
	// exactly the file the temp copy is compared to, never replaced.
	artifact := bytes.Repeat([]byte("copher-update-payload\n"), 4096) // ~86 KiB
	sum := sha256.Sum256(artifact)
	artSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(artifact)))
		for i := 0; i < len(artifact); i += 8192 {
			n := min(8192, len(artifact)-i)
			w.Write(artifact[i : i+n])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}))
	t.Cleanup(artSrv.Close)

	mSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":"9999.1.1","platforms":{%q:{"url":%q,"sha256":%q}}}`,
			update.PlatformKey(), artSrv.URL, hex.EncodeToString(sum[:]))
	}))
	t.Cleanup(mSrv.Close)
	t.Setenv("COPHER_UPDATE_URL", mSrv.URL+"/latest.json")

	// Apply renames over the running executable; point it at a scratch copy so
	// the test binary survives, via the same env the sidecar would set.
	exe := filepath.Join(dir, "copher-test-bin")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COPHER_TEST_TARGET", exe)

	req, _ := http.NewRequest(http.MethodPost, base+"/api/update/apply", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("apply = %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-ndjson") {
		t.Fatalf("content type %q, want ndjson", ct)
	}

	progressLines := 0
	final := ""
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		var line struct {
			Progress *struct {
				Done  int64 `json:"done"`
				Total int64 `json:"total"`
			} `json:"progress"`
			Updated bool   `json:"updated"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("bad ndjson line %q: %v", sc.Bytes(), err)
		}
		if line.Progress != nil {
			progressLines++
			if line.Progress.Total != int64(len(artifact)) {
				t.Fatalf("progress total %d, want %d", line.Progress.Total, len(artifact))
			}
		}
		if line.Updated {
			final = line.Version
		}
	}
	if progressLines == 0 {
		t.Fatal("no progress lines in the stream")
	}
	if final != "9999.1.1" {
		t.Fatalf("final line version %q, want 9999.1.1", final)
	}
}
