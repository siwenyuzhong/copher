package mcp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"copher/internal/config"
	"copher/internal/secret"
)

// The flow under test ends in a real browser, so the tests are the browser: the
// peer prints the link it wants opened, the fake provider approves it and sends
// the user agent back to the loopback callback. Two things make PKCE worth
// anything and the token endpoint checks both: an exchange whose verifier does
// not hash to the challenge it was shown is refused, and the refresh token
// rotates, because a client that fails to store the rotation breaks its own next
// refresh.

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestMain keeps the keychain out of every test in the package: sealing a token on a
// macOS machine would otherwise leave a real item in the login keychain of whoever
// ran them. The key file is the same crypto with a different place to keep the key.
func TestMain(m *testing.M) {
	os.Setenv("COPHER_KEYCHAIN", "off")
	os.Exit(m.Run())
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func pkce(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// idp is an authorization server with just enough of a real one to be worth
// testing against: an authorize endpoint that answers the human's approval with a
// redirect back to the caller, and a token endpoint that checks PKCE and rotates.
type idp struct {
	srv *httptest.Server
	mu  sync.Mutex
	// ask is what the authorization endpoint was requested with.
	ask  url.Values
	exch int
	liar bool
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	p := &idp{}
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.mu.Lock()
		p.ask = q
		liar := p.liar
		p.mu.Unlock()
		to, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || to.Host == "" {
			http.Error(w, "no usable redirect_uri", http.StatusBadRequest)
			return
		}
		state := q.Get("state")
		if liar {
			// Somebody else's callback: exactly what the state parameter is for.
			state = "not-the-state"
		}
		rq := to.Query()
		rq.Set("code", "the-code")
		rq.Set("state", state)
		to.RawQuery = rq.Encode()
		http.Redirect(w, r, to.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.FormValue("grant_type") {
		case "authorization_code":
			p.mu.Lock()
			challenge := ""
			if p.ask != nil {
				challenge = p.ask.Get("code_challenge")
			}
			p.exch++
			p.mu.Unlock()
			if r.FormValue("code_verifier") == "" || pkce(r.FormValue("code_verifier")) != challenge {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			io.WriteString(w, `{"access_token":"tok-1","refresh_token":"ref-1","expires_in":3600,"token_type":"Bearer"}`)
		case "refresh_token":
			if r.FormValue("refresh_token") != "ref-1" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			io.WriteString(w, `{"access_token":"tok-2","refresh_token":"ref-2","expires_in":3600,"token_type":"Bearer"}`)
		default:
			http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
		}
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *idp) asked() url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ask
}

func (p *idp) exchanges() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exch
}

// setLiar makes the provider send the browser back with a state that was never
// issued, the way a request that did not belong to this flow would.
func (p *idp) setLiar(v bool) {
	p.mu.Lock()
	p.liar = v
	p.mu.Unlock()
}

// peerFor builds the machinery under test: a remote server entry with an oauth
// block, its own state directory, and a loopback port nobody else holds.
func peerFor(t *testing.T, p *idp) *peer {
	t.Helper()
	sc := remoteWithAuth(p, freePort(t))
	peer, err := newPeer("demo", sc, t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	if peer == nil {
		t.Fatal("an oauth block has to produce a peer")
	}
	return peer
}

func remoteWithAuth(p *idp, port int) config.MCPServer {
	return config.MCPServer{Type: "remote", OAuth: &config.MCPAuth{
		ClientID:     "copher",
		AuthURL:      p.srv.URL + "/authorize",
		TokenURL:     p.srv.URL + "/token",
		Scopes:       []string{"read"},
		RedirectPort: port,
		// Headless is the only honest way to drive this from a test: the peer hands
		// the link to whoever can open it, and this test can.
		NoBrowser: true,
	}}
}

// startFlow begins the interactive flow and returns the link the peer wants
// opened. A peer that cannot surface its own URL has no way to be authorized at
// all, so waiting on the link is also the test's clock. The link travels through
// the peer's logger — stderr is the alt screen in the full-screen interface and
// must never carry it — so the test swaps the logger, not os.Stderr.
func startFlow(t *testing.T, peer *peer) (link string, done chan error) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// The swap happens before the flow starts: the peer logs the link as its
	// first act, and a logger swapped a moment late would miss it.
	prev := peer.log
	peer.log = slog.New(slog.NewTextHandler(pw, &slog.HandlerOptions{Level: slog.LevelWarn}))
	done = make(chan error, 1)
	go func() { done <- peer.Authorize(context.Background()) }()
	// It goes back as soon as the link is in hand rather than at test cleanup,
	// because a peer that logs after the flow would otherwise write into a pipe
	// that has been closed.
	restore := func() {
		peer.log = prev
		pw.Close()
		pr.Close()
	}
	linkCh := make(chan string, 1)
	go func() {
		scan := bufio.NewScanner(pr)
		scan.Buffer(make([]byte, 0, 4096), 1<<20)
		for scan.Scan() {
			line := scan.Text()
			i := strings.Index(line, "url=")
			if i < 0 {
				continue
			}
			v := strings.TrimSpace(line[i+4:])
			if unq, err := strconv.Unquote(v); err == nil {
				v = unq
			}
			if strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://") {
				linkCh <- v
				return
			}
		}
		linkCh <- ""
	}()
	select {
	case link = <-linkCh:
	case err := <-done:
		restore()
		if err == nil {
			err = errors.New("it finished without asking for a browser")
		}
		t.Fatalf("the flow gave up: %v", err)
	case <-time.After(15 * time.Second):
		restore()
		t.Fatal("the flow never printed the link to open")
	}
	restore()
	if link == "" {
		t.Fatal("the peer closed its output without a link; a flow nobody can open cannot be authorized")
	}
	return link, done
}

// browse is the human clicking the link: follow the provider's redirect, which
// lands on the callback the peer is serving.
func browse(t *testing.T, link string) (int, string) {
	t.Helper()
	resp, err := http.Get(link)
	if err != nil {
		t.Fatalf("the authorize request went nowhere: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, string(body)
}

func waitFor(t *testing.T, done chan error, wantOK bool) error {
	t.Helper()
	var err error
	select {
	case err = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the flow never finished after the callback")
	}
	if wantOK && err != nil {
		t.Fatalf("authorize: %v", err)
	}
	return err
}

func TestAuthorizationCodeFlowIssuesPersistsAndRefreshes(t *testing.T) {
	p := newIDP(t)
	peer := peerFor(t, p)

	link, done := startFlow(t, peer)
	code, body := browse(t, link)
	if code != 200 {
		t.Fatalf("the callback page answered %d: %s", code, body)
	}
	if !strings.Contains(body, "Copher") {
		t.Fatalf("the callback page said nothing about what just happened: %q", body)
	}
	waitFor(t, done, true)
	// The token endpoint refuses a verifier that does not hash to the challenge it
	// was shown, so one exchange with a live token on disk is the proof PKCE
	// actually was offered and checked.
	if n := p.exchanges(); n != 1 {
		t.Fatalf("the code was exchanged %d times, want once", n)
	}

	q := p.asked()
	if q.Get("code_challenge_method") != "S256" {
		t.Fatalf("challenge method %q: PKCE is offered as S256 or not at all", q.Get("code_challenge_method"))
	}
	if q.Get("response_type") != "code" || q.Get("client_id") != "copher" || q.Get("scope") != "read" {
		t.Fatalf("authorize query: %v", q)
	}
	if q.Get("code_challenge") == "" || q.Get("state") == "" {
		t.Fatalf("authorize query without PKCE or state: %v", q)
	}
	// The callback has to be loopback: a code sent to a routable address can be
	// intercepted, and the port is configured rather than discovered.
	to, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || to.Hostname() != "127.0.0.1" || to.Path != "/callback" {
		t.Fatalf("redirect_uri %q is not the loopback callback", q.Get("redirect_uri"))
	}

	tok, err := peer.token()
	if err != nil || tok != "tok-1" {
		t.Fatalf("token = %q, %v", tok, err)
	}
	head, err := peer.header()
	if err != nil || head != "Bearer tok-1" {
		t.Fatalf("header = %q, %v", head, err)
	}
	info, err := os.Stat(peer.path)
	if err != nil {
		t.Fatalf("the token was never stored: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("a live credential is stored 0%o", info.Mode().Perm())
	}

	// A provider that revokes a token before its stated expiry: the only honest
	// move is another one, and the rotated refresh token has to survive the trip.
	peer.expire()
	if tok, err := peer.token(); err != nil || tok != "tok-2" {
		t.Fatalf("after expiry token = %q, %v", tok, err)
	}
	data, err := os.ReadFile(peer.path)
	if err != nil {
		t.Fatal(err)
	}
	var stored oauthState
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	// The credentials are sealed on the way to the file, so a bystander who reads it
	// — a backup, a screenshot of an editor — holds nothing they can paste. The
	// expiry and token type stay readable, which is what tells a human which servers
	// are authorized without unlocking any of them.
	if strings.Contains(string(data), "tok-2") || strings.Contains(string(data), "ref-2") {
		t.Fatalf("the stored token is in the clear:\n%s", data)
	}
	if !secret.Sealed(stored.AccessToken) || !secret.Sealed(stored.RefreshToken) {
		t.Fatalf("the credentials are not marked as sealed: %+v", stored)
	}
	secrets := secret.New(filepath.Dir(filepath.Dir(peer.path)), discardLog())
	access, err := secrets.Open(stored.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := secrets.Open(stored.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if access != "tok-2" || refresh != "ref-2" {
		t.Fatalf("the rotation was not persisted: %q / %q", access, refresh)
	}
}

func TestCallbackWithSomeoneElsesStateIsRefused(t *testing.T) {
	p := newIDP(t)
	p.setLiar(true)
	peer := peerFor(t, p)

	link, done := startFlow(t, peer)
	if code, _ := browse(t, link); code != http.StatusBadRequest {
		t.Fatalf("a foreign callback was served %d, want a refusal", code)
	}
	err := waitFor(t, done, false)
	if err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("a callback from somebody else's flow was accepted: %v", err)
	}
	if _, err := os.Stat(peer.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused flow still wrote a credential: %v", err)
	}
}

func TestUnauthorizedServerIsNotTreatedAsNetworkFailure(t *testing.T) {
	peer := &peer{
		cfg:  &oauth2.Config{ClientID: "x", Endpoint: oauth2.Endpoint{AuthURL: "a", TokenURL: "b"}},
		name: "demo",
		path: filepath.Join(t.TempDir(), "none.json"),
		log:  discardLog(),
	}
	_, err := peer.token()
	if err == nil || !strings.Contains(err.Error(), "run copher mcp auth") {
		t.Fatalf("a peer nobody has authorized said %v", err)
	}
	sc := config.MCPServer{Type: "remote", URL: "http://127.0.0.1:1", Timeout: 2 * time.Second,
		OAuth: &config.MCPAuth{ClientID: "c", AuthURL: "a", TokenURL: "b"}}
	authPeer, err := newPeer("demo", sc, t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	client := newHTTPClient(sc, authPeer)
	err = client.Call(context.Background(), "tools/list", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "run copher mcp auth") {
		t.Fatalf("an unauthorized call went out to the network instead of saying so: %v", err)
	}
}

func TestNewPeerRefusesNamesThatAreNotFileNames(t *testing.T) {
	auth := &config.MCPAuth{ClientID: "copher", AuthURL: "https://x/authorize", TokenURL: "https://x/token"}
	dir := t.TempDir()
	if _, err := newPeer("../elsewhere", config.MCPServer{OAuth: auth}, dir, discardLog()); err == nil {
		t.Fatal("a server name with a separator was accepted for a credential file")
	}
	if _, err := newPeer("ok", config.MCPServer{OAuth: &config.MCPAuth{AuthURL: "a", TokenURL: "b"}}, dir, discardLog()); err == nil {
		t.Fatal("an oauth block without a client id was accepted")
	}
	peer, err := newPeer("ok", config.MCPServer{}, dir, discardLog())
	if err != nil || peer != nil {
		t.Fatalf("a server without an oauth block should have no peer: %v %v", peer, err)
	}
}

func TestCLIAuthorizeNeedsAConfiguredServer(t *testing.T) {
	cfg := &config.Config{}
	cfg.MCP.Servers = map[string]config.MCPServer{}
	if err := Authorize(context.Background(), cfg, "ghost", t.TempDir(), discardLog()); err == nil {
		t.Fatal("authorizing a server that is not configured should say so")
	}
	cfg.MCP.Servers["plain"] = config.MCPServer{Type: "remote", URL: "http://127.0.0.1:1"}
	if err := Authorize(context.Background(), cfg, "plain", t.TempDir(), discardLog()); err == nil {
		t.Fatal("authorizing a server with no oauth block should say so")
	}
}

// TestHTTPClientRefetchesTheTokenAfterA401 is the reason the retry exists: the
// provider revoked the token early, so the copy on disk still looks fresh.
func TestHTTPClientRefetchesTheTokenAfterA401(t *testing.T) {
	p := newIDP(t)
	var (
		mu       sync.Mutex
		seen     []string
		answered int
	)
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		n := len(seen)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req rpcRequest
		data, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(data, &req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		answered = n
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rpcResponse{JSONRPC: "2.0", ID: req.ID,
			Result: json.RawMessage(`{"tools":["ok"]}`)})
	}))
	defer mcp.Close()

	sc := remoteWithAuth(p, freePort(t))
	sc.URL = mcp.URL
	peer, err := newPeer("demo", sc, t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	// Straight to a stored token: the flow itself is covered above, and what is
	// under test here is what a 401 does to a client that already has one.
	peer.save(oauthState{AccessToken: "tok-1", RefreshToken: "ref-1", TokenType: "Bearer",
		Expiry: time.Now().Add(time.Hour)})

	client := newHTTPClient(sc, peer)
	var out map[string]any
	if err := client.Call(context.Background(), "tools/list", nil, &out); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("the server saw %d requests, want the first plus one retry: %v", len(seen), seen)
	}
	if seen[0] != "Bearer tok-1" || seen[1] != "Bearer tok-2" {
		t.Fatalf("a revoked token was never replaced: %v", seen)
	}
	if answered != 2 {
		t.Fatalf("the retry did not reach the server")
	}
}
