package httpapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"copher/internal/config"
	"copher/internal/httpapi"
)

// guarded starts a server whose only job in life is to answer under a credential, so
// the host checks can be pointed at it.
func guarded(t *testing.T, dir, token string, setup func(*config.Config)) (*httptest.Server, *http.Client, string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("COPHER_DB", filepath.Join(dir, "host.db"))
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Token = token
	if setup != nil {
		setup(cfg)
	}
	srv := httptest.NewServer(httpapi.New(httpapi.Deps{
		Cfg: cfg,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler())
	t.Cleanup(srv.Close)
	return srv, srv.Client(), srv.URL
}

// The rebinding chain: a page on a domain the attacker owns is re-pointed at the
// local port, and the browser then sends requests whose Host is that domain.
func TestHostGuardRefusesAReboundName(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", nil)

	req, err := http.NewRequest(http.MethodGet, base+"/api/version", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil.example"
	req.Header.Set("Authorization", "Bearer secret")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("a rebound Host answered %d, want 403 even with the right token", res.StatusCode)
	}
}

// A name the operator does own has to be sayable, or the guard would make the product
// unusable behind a hostname or a reverse proxy's server_name.
func TestHostGuardAcceptsAListedName(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", func(cfg *config.Config) {
		cfg.Server.AllowedHosts = []string{"copher.internal", "*.box"}
	})
	cases := []struct {
		host string
		want int
	}{
		{"copher.internal", http.StatusOK},
		{"copher.internal:4096", http.StatusOK},
		{"my.box", http.StatusOK},
		// The apex of a wildcard is a different host and is not covered by "*.box".
		{"box", http.StatusForbidden},
		{"notbox", http.StatusForbidden},
	}
	for _, c := range cases {
		req, err := http.NewRequest(http.MethodGet, base+"/api/version", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = c.host
		req.Header.Set("Authorization", "Bearer secret")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != c.want {
			t.Errorf("%s answered %d, want %d", c.host, res.StatusCode, c.want)
		}
		res.Body.Close()
	}
}

// The second layer: a page elsewhere driving this server with the user's credentials
// is refused even when it addressed the right host.
func TestHostGuardRefusesAForeignOrigin(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "secret", nil)
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodGet, u.Scheme+"://"+u.Host+"/api/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Origin", "http://evil.example")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("a foreign origin answered %d, want 403", res.StatusCode)
	}

	// The desktop UI's own same-origin call must keep working. /api/version is the
	// route that answers with nothing but a Deps wired up, which is all this server has.
	req, _ = http.NewRequest(http.MethodGet, u.Scheme+"://"+u.Host+"/api/version", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("the page's own origin answered %d, want 200", res.StatusCode)
	}
}

// A server with no credential has nothing for a rebound page to steal, and the test
// suite's own requests arrive with a placeholder Host: refusing them would be the
// guard breaking the product rather than protecting it.
func TestHostGuardIsAbsentWithoutAToken(t *testing.T) {
	dir := t.TempDir()
	_, client, base := guarded(t, dir, "", nil)
	req, err := http.NewRequest(http.MethodGet, base+"/api/version", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil.example"
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		t.Error("a nameless host was refused on a server that has no token to steal")
	}
}
