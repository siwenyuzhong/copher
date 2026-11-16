package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"copher/internal/config"
	"copher/internal/secret"
)

// OAuth for remote MCP servers.
//
// Copher does not know the provider: the server entry in the configuration says
// where to authorize, where to exchange, which scopes to ask for and where the
// loopback callback listens. The provider is assumed to support the authorization
// code flow with PKCE, which is what MCP's OAuth story is built on: a public
// client has no secret to keep, so the verifier is the proof that the same
// process that started the flow is the one finishing it.

// oauthState is what is persisted: the tokens plus enough of the flow to refresh
// them without asking the human again.
type oauthState struct {
	AccessToken  string    `json:"accessToken"`
	TokenType    string    `json:"tokenType"`
	RefreshToken string    `json:"refreshToken"`
	Expiry       time.Time `json:"expiry"`
}

func (s oauthState) token() *oauth2.Token {
	if s.TokenType == "" {
		s.TokenType = "Bearer"
	}
	return (&oauth2.Token{
		AccessToken:  s.AccessToken,
		TokenType:    s.TokenType,
		RefreshToken: s.RefreshToken,
		Expiry:       s.Expiry,
	}).WithExtra(map[string]string{"expires_in": fmt.Sprintf("%d", time.Until(s.Expiry)/time.Second)})
}

// peer is one server's OAuth machinery.
type peer struct {
	cfg     *oauth2.Config
	sc      config.MCPAuth
	path    string
	log     *slog.Logger
	name    string
	secrets *secret.Store
	mu      sync.Mutex
	state   *oauthState
	// src is kept between requests: an uncached source would trade the refresh
	// token on every call, and providers rotate it, so the stored copy would
	// invalidate itself.
	src oauth2.TokenSource
}

// newPeer builds the machinery for one server entry. It returns nil when the
// entry asks for no OAuth, so callers can stay unconditional.
func newPeer(name string, sc config.MCPServer, stateDir string, log *slog.Logger) (*peer, error) {
	if sc.OAuth == nil {
		return nil, nil
	}
	auth := sc.OAuth
	if auth.AuthURL == "" || auth.TokenURL == "" {
		return nil, fmt.Errorf("mcp %q: oauth needs authURL and tokenURL", name)
	}
	if auth.ClientID == "" {
		return nil, fmt.Errorf("mcp %q: oauth needs clientID", name)
	}
	// The name becomes a file name. A server called "../x" would write its token
	// somewhere else, and nothing about an MCP entry needs that.
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return nil, fmt.Errorf("mcp %q: a server name with a path separator cannot hold credentials", name)
	}
	port := auth.RedirectPort
	if port == 0 {
		port = 8470
	}
	p := &peer{
		cfg: &oauth2.Config{
			ClientID:     auth.ClientID,
			ClientSecret: auth.ClientSecret,
			RedirectURL:  fmt.Sprintf("http://127.0.0.1:%d/callback", port),
			Scopes:       auth.Scopes,
			Endpoint: oauth2.Endpoint{
				AuthURL:   auth.AuthURL,
				TokenURL:  auth.TokenURL,
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		sc:   *auth,
		path: filepath.Join(stateDir, "oauth", name+".json"),
		log:  log,
		name: name,
		// The token file holds a live credential, so it is written through the
		// state directory's key rather than in the clear.
		secrets: secret.New(stateDir, log),
	}
	p.load()
	return p, nil
}

// token returns a usable access token, refreshing through the library so the
// expiry arithmetic lives in one place. It fails loudly when nobody has ever
// authorized: a silent 401 loop against the provider would look like a network
// problem rather than a missing login.
func (p *peer) token() (string, error) {
	if p.peek() == nil {
		return "", fmt.Errorf("mcp %q: nobody has authorized this server yet; run copher mcp auth %q", p.name, p.name)
	}
	cur := p.current()
	p.mu.Lock()
	if p.src == nil {
		// The background context is deliberate: the source outlives the request
		// that built it, and a refresh on a canceled context would fail forever.
		p.src = oauth2.ReuseTokenSource(cur, &persistSource{peer: p, inner: p.cfg.TokenSource(context.Background(), cur)})
	}
	src := p.src
	p.mu.Unlock()
	tok, err := src.Token()
	if err != nil {
		return "", err
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("mcp %q: no access token; run copher mcp auth %q", p.name, p.name)
	}
	return tok.AccessToken, nil
}

// expire drops the cached token so the next call refreshes it. A provider that
// revokes a token early answers 401 with a copy that still looks fresh, and the
// only honest reaction is to go get another one.
func (p *peer) expire() {
	p.mu.Lock()
	if p.state != nil {
		p.state.Expiry = time.Now().Add(-time.Minute)
	}
	p.src = nil
	p.mu.Unlock()
}

// current is the persisted token, or the zero token so the source refreshes.
func (p *peer) current() *oauth2.Token {
	if st := p.peek(); st != nil {
		return st.token()
	}
	return &oauth2.Token{}
}

// peek is the stored state, or nil when nobody has authorized yet.
func (p *peer) peek() *oauthState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// persistSource writes a refreshed token back to disk. Without this every restart
// would trade the refresh token again, and providers rotate them: an unsaved
// rotation invalidates the copy that was left behind.
type persistSource struct {
	peer  *peer
	inner oauth2.TokenSource
}

func (s *persistSource) Token() (*oauth2.Token, error) {
	tok, err := s.inner.Token()
	if err != nil || tok == nil {
		return tok, err
	}
	s.peer.save(oauthState{
		AccessToken:  tok.AccessToken,
		TokenType:    tok.TokenType,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry,
	})
	return tok, nil
}

func (p *peer) load() {
	data, err := os.ReadFile(p.path)
	if err != nil {
		return
	}
	var st oauthState
	if err := json.Unmarshal(data, &st); err != nil {
		return
	}
	// Both fields pass through Open whether they were sealed or not: a file written
	// before the key existed is plaintext and stays usable.
	access, err := p.secrets.Open(st.AccessToken)
	if err == nil {
		st.AccessToken = access
		st.RefreshToken, err = p.secrets.Open(st.RefreshToken)
	}
	if err != nil {
		// An unreadable token is not a token. Saying so once at startup beats a
		// 401 loop that looks like the provider is broken.
		p.log.Warn("mcp oauth: the stored token cannot be unlocked with this machine's key; authorize again",
			"server", p.name, "file", p.path)
		return
	}
	p.mu.Lock()
	p.state = &st
	p.mu.Unlock()
}

func (p *peer) save(st oauthState) {
	p.mu.Lock()
	if p.state != nil &&
		p.state.AccessToken == st.AccessToken &&
		p.state.RefreshToken == st.RefreshToken &&
		p.state.Expiry.Equal(st.Expiry) {
		p.mu.Unlock()
		return
	}
	p.state = &st
	p.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
		p.log.Warn("mcp oauth: token directory unavailable", "err", err)
		return
	}
	// What goes into the file is the state with its two credentials sealed; the
	// expiry and the token type stay readable, so a human can tell which server is
	// authorized without unlocking anything.
	sealed, err := p.sealed(st)
	if err != nil {
		// Losing the persistence beats writing a live credential in the clear: the
		// run still works from memory and the next start asks for the token again.
		p.log.Warn("mcp oauth: could not encrypt the token, keeping it in memory only",
			"server", p.name, "err", err)
		return
	}
	data, err := json.MarshalIndent(sealed, "", "  ")
	if err != nil {
		return
	}
	// 0600 because this file holds a live credential.
	if err := os.WriteFile(p.path, data, 0600); err != nil {
		p.log.Warn("mcp oauth: could not store the token", "err", err)
	}
}

// sealed is the state as it goes into the file.
func (p *peer) sealed(st oauthState) (oauthState, error) {
	out := st
	access, err := p.secrets.Seal(st.AccessToken)
	if err != nil {
		return out, err
	}
	refresh, err := p.secrets.Seal(st.RefreshToken)
	if err != nil {
		return out, err
	}
	out.AccessToken, out.RefreshToken = access, refresh
	return out, nil
}

// Authorize runs the interactive authorization-code flow with PKCE and blocks
// until the browser has come back or the deadline expires.
func (p *peer) Authorize(ctx context.Context) error {
	verifier, err := randomToken(32)
	if err != nil {
		return err
	}
	state, err := randomToken(16)
	if err != nil {
		return err
	}
	challenge := base64.RawURLEncoding.EncodeToString(sha256sum([]byte(verifier)))
	url := p.cfg.AuthCodeURL(state,
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)

	code, err := p.catchCallback(ctx, state, url)
	if err != nil {
		return err
	}
	tok, err := p.cfg.Exchange(ctx, code,
		oauth2.SetAuthURLParam("code_verifier", verifier),
	)
	if err != nil {
		return fmt.Errorf("token exchange: %w", err)
	}
	p.save(oauthState{
		AccessToken:  tok.AccessToken,
		TokenType:    tok.TokenType,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry,
	})
	p.log.Info("mcp oauth: authorized", "server", p.name)
	return nil
}

// catchCallback serves the loopback redirect, opens the browser and returns the
// authorization code. The state parameter is compared before the code is used:
// anything else on that port could otherwise hand this process somebody else's
// code, which is the whole reason the parameter exists.
func (p *peer) catchCallback(ctx context.Context, state, url string) (string, error) {
	port := p.sc.RedirectPort
	if port == 0 {
		port = 8470
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return "", fmt.Errorf("the callback port is busy: %w", err)
	}
	result := make(chan string, 1)
	fail := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			fail <- fmt.Errorf("provider refused: %s %s", e, q.Get("error_description"))
			http.Error(w, "authorization failed: "+e, http.StatusBadRequest)
			return
		}
		if q.Get("state") != state {
			fail <- errors.New("state mismatch: the callback did not belong to this flow")
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}
		if q.Get("code") == "" {
			fail <- errors.New("callback carried no code")
			http.Error(w, "no code", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<p style="font-family:ui-monospace,monospace;padding:2rem">`+
			`Copher 已拿到授权码，可以关闭这个页面了。 / You may close this tab.</p>`)
		result <- q.Get("code")
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fail <- err
		}
	}()
	defer srv.Shutdown(context.Background()) //nolint:errcheck

	if p.sc.NoBrowser {
		// The logger, not stderr: in the full-screen interface stderr is the alt
		// screen, and a line printed here scrolls the frame and ghosts the
		// composer. The CLI's logger still lands on stderr as before.
		p.log.Warn("mcp oauth: open this URL to authorize", "server", p.name, "url", url)
	} else if err := openBrowser(url); err != nil {
		p.log.Warn("mcp oauth: could not open a browser; open this URL to authorize",
			"server", p.name, "err", err, "url", url)
	}
	deadline := time.NewTimer(3 * time.Minute)
	defer deadline.Stop()
	select {
	case code := <-result:
		return code, nil
	case err := <-fail:
		return "", err
	case <-deadline.C:
		return "", errors.New("timed out waiting for the browser to come back")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// openBrowser asks the desktop to show the authorization page. Failure is normal
// over ssh and on a headless box, which is why the caller prints the URL too.
func openBrowser(url string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	return c.Start()
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func sha256sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// header is the Authorization value the client sends; it keeps the token type the
// provider issued rather than assuming "Bearer".
func (p *peer) header() (string, error) {
	tok, err := p.token()
	if err != nil {
		return "", err
	}
	kind := "Bearer"
	if st := p.peek(); st != nil && strings.TrimSpace(st.TokenType) != "" {
		kind = strings.TrimSpace(st.TokenType)
	}
	return kind + " " + tok, nil
}

// errUnauthorized marks a 401 so the caller can tell "the token is no good" from
// "the server is down"; the two look identical in a status code.
var errUnauthorized = errors.New("mcp: the server refused the access token")

// Authorize runs the interactive authorization flow for one configured server. It
// is the CLI's entry point, because a token nobody can obtain from a terminal is a
// feature that only works on a desktop.
func Authorize(ctx context.Context, cfg *config.Config, name, stateDir string, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	sc, ok := cfg.MCP.Servers[name]
	if !ok {
		return fmt.Errorf("no mcp server named %q is configured", name)
	}
	p, err := newPeer(name, sc, stateDir, log)
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("mcp %q has no oauth block, so there is nothing to authorize", name)
	}
	return p.Authorize(ctx)
}
