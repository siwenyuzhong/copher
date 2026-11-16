package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"copher/internal/config"
)

// A trimmed slice of a real results page: two organic hits plus noise that
// must not be picked up.
const bingFixture = `<html><body><ol id="b_results">
<li class="b_top"><a href="/internal">promo</a></li>
<li class="b_algo"><h2><a href="https://go.dev/slices">The <b>slices</b> package &amp; more</a></h2>
<div class="b_caption"><p>Package <b>slices</b> operates on slices: <strong>Sort</strong>, BinarySearch.</p></div></li>
<li class="b_algo"><h2><a href="https://pkg.go.dev/slices&#38;x=1">pkg.go.dev/slices</a></h2>
<div class="b_caption"><p>Overview of the generic slices helper package.</p></div></li>
<li class="b_algo"><h2><a href="/local/relative">relative link</a></h2><p>skipped</p></li>
</ol></body></html>`

func TestParseBingResults(t *testing.T) {
	hits := parseBingResults(bingFixture, 10)
	if len(hits) != 2 {
		t.Fatalf("got %d hits, want 2 (promo and relative links must be dropped)", len(hits))
	}
	if hits[0].title != "The slices package & more" {
		t.Errorf("title = %q, want tags stripped and entities decoded", hits[0].title)
	}
	if hits[0].url != "https://go.dev/slices" {
		t.Errorf("url = %q", hits[0].url)
	}
	if hits[0].snippet != "Package slices operates on slices: Sort, BinarySearch." {
		t.Errorf("snippet = %q", hits[0].snippet)
	}
	if hits[1].url != "https://pkg.go.dev/slices&x=1" {
		t.Errorf("escaped href not decoded: %q", hits[1].url)
	}
	if got := parseBingResults(bingFixture, 1); len(got) != 1 {
		t.Errorf("count limit ignored: %d hits", len(got))
	}
	if got := parseBingResults("<html>no results here</html>", 5); got != nil {
		t.Errorf("expected no hits, got %v", got)
	}
}

// The providers are exercised against a local server rather than the real
// endpoint: a test that only passes when Bing feels like answering a request from a
// CI runner is not a test, and one that reaches the public internet from a sandboxed
// build is not reproducible. Everything up to the wire — query building, the cookie
// handshake retry, headers, status handling and decoding — is the code under test.
func TestBingSearchRetriesWithTheHandshakeCookie(t *testing.T) {
	var visits int32
	var gotUA, gotCookie string
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&visits, 1)
		gotUA = r.Header.Get("User-Agent")
		query = r.URL.Query().Get("q")
		if r.URL.Query().Get("count") != "5" {
			t.Errorf("count = %q, want 5", r.URL.Query().Get("count"))
		}
		if n == 1 {
			// A cold session gets a page with no organic hits and a cookie.
			http.SetCookie(w, &http.Cookie{Name: "MUID", Value: "abc"})
			io.WriteString(w, `<html><body><ol id="b_results"></ol></body></html>`)
			return
		}
		if c, err := r.Cookie("MUID"); err == nil {
			gotCookie = c.Value
		}
		io.WriteString(w, bingFixture)
	}))
	defer srv.Close()

	res, err := bingSearch(context.Background(), config.WebSearch{Provider: "bing", Endpoint: srv.URL}, "golang slices", 5)
	if err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(&visits); n != 2 {
		t.Errorf("%d requests: the empty first page must be retried once over the same cookie jar", n)
	}
	if gotCookie != "abc" {
		t.Errorf("retry sent MUID=%q: the jar is what makes the second attempt useful", gotCookie)
	}
	if !strings.HasPrefix(gotUA, "Mozilla/") {
		t.Errorf("User-Agent = %q, want a browser UA", gotUA)
	}
	if query != "golang slices" {
		t.Errorf("q = %q", query)
	}
	if !strings.Contains(res.Output, "1. The slices package & more") ||
		!strings.Contains(res.Output, "https://pkg.go.dev/slices&x=1") {
		t.Errorf("output:\n%s", res.Output)
	}
}

func TestBingSearchReportsARejectedRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, "<html><body>rate limited, slow down</body></html>")
	}))
	defer srv.Close()

	_, err := bingSearch(context.Background(), config.WebSearch{Provider: "bing", Endpoint: srv.URL}, "x", 5)
	if err == nil {
		t.Fatal("a 429 must not be reported as an empty search")
	}
	if !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), "rate limited") {
		t.Errorf("err = %q, want the status and a snippet of the body", err)
	}
}

func TestBingSearchSaysSoWhenThereIsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html><body>no results here</body></html>")
	}))
	defer srv.Close()

	res, err := bingSearch(context.Background(), config.WebSearch{Provider: "bing", Endpoint: srv.URL}, "x", 5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "No results." {
		t.Errorf("output = %q", res.Output)
	}
}

func TestBraveSearchSendsTheToken(t *testing.T) {
	var token, accept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token = r.Header.Get("X-Subscription-Token")
		accept = r.Header.Get("Accept")
		json.NewEncoder(w).Encode(map[string]any{
			"web": map[string]any{"results": []any{
				map[string]any{"title": "Brave one", "url": "https://example.com/a", "description": "<b>first</b> hit"},
			}},
		})
	}))
	defer srv.Close()

	cfg := config.WebSearch{Provider: "brave", APIKey: "k", Endpoint: srv.URL}
	res, err := braveSearch(context.Background(), cfg, "q", 3)
	if err != nil {
		t.Fatal(err)
	}
	if token != "k" {
		t.Errorf("X-Subscription-Token = %q", token)
	}
	if accept != "application/json" {
		t.Errorf("Accept = %q", accept)
	}
	if res.Output != "1. Brave one\n   https://example.com/a\n   first hit" {
		t.Errorf("output = %q, want tags stripped", res.Output)
	}

	if _, err := braveSearch(context.Background(), config.WebSearch{Provider: "brave", Endpoint: srv.URL}, "q", 3); err == nil {
		t.Error("a missing API key must be an error, not an unauthenticated request")
	}
}

func TestTavilySearchPostsTheKey(t *testing.T) {
	var body map[string]any
	var contentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		json.NewEncoder(w).Encode(map[string]any{
			"results": []any{map[string]any{"title": "T", "url": "https://example.com/t", "content": "  body  "}},
		})
	}))
	defer srv.Close()

	res, err := tavilySearch(context.Background(), config.WebSearch{Provider: "tavily", APIKey: "k", Endpoint: srv.URL}, "q", 4)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "application/json" {
		t.Errorf("Content-Type = %q", contentType)
	}
	if body["api_key"] != "k" || body["query"] != "q" || body["max_results"] != float64(4) {
		t.Errorf("request body = %v", body)
	}
	if res.Output != "1. T\n   https://example.com/t\n   body" {
		t.Errorf("output = %q", res.Output)
	}
}

// The dispatch is where a mistyped provider silently becomes a search that returns
// nothing, so it is worth a test of its own.
func TestWebsearchDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, bingFixture)
	}))
	defer srv.Close()

	env := func(cfg config.WebSearch) *Env {
		c := &config.Config{}
		c.WebSearch = cfg
		return &Env{Config: c}
	}
	in, _ := json.Marshal(map[string]any{"query": "slices"})
	var search Websearch

	res, err := search.Execute(context.Background(), env(config.WebSearch{Provider: "bing", Endpoint: srv.URL}), in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "go.dev/slices") {
		t.Errorf("output = %q", res.Output)
	}
	for _, cfg := range []config.WebSearch{{}, {Provider: "none"}, {Provider: "google"}} {
		if _, err := search.Execute(context.Background(), env(cfg), in); err == nil {
			t.Errorf("provider %q: unconfigured or unknown must be an error, not an empty result", cfg.Provider)
		}
	}
	if _, err := search.Execute(context.Background(), env(config.WebSearch{Provider: "bing", Endpoint: srv.URL}), []byte(`{}`)); err == nil {
		t.Error("an empty query must be rejected")
	}
}

func TestWebfetchRendersTheBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image" {
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte{0x89, 'P', 'N', 'G'})
			return
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/page", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<h1>Title</h1><script>evil()</script><p>Some <b>text</b>.</p><ul><li>one</li></ul>`)
	}))
	defer srv.Close()
	env := &Env{Config: &config.Config{Fetch: config.Fetch{AllowPrivate: true, MaxBytes: 1 << 20}}}

	var fetch Webfetch
	res, err := fetch.Execute(context.Background(), env, json.RawMessage(fmt.Sprintf(`{"url":%q,"format":"text"}`, srv.URL+"/page")))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "evil") || strings.Contains(res.Output, "<b>") {
		t.Errorf("script and markup must be stripped:\n%s", res.Output)
	}
	if !strings.Contains(res.Output, "Some text.") {
		t.Errorf("output:\n%s", res.Output)
	}
	if !strings.HasPrefix(res.Output, "URL: ") {
		t.Errorf("output must say where it came from:\n%s", res.Output)
	}

	// Following the redirect is only useful if the reader learns the final URL.
	res, err = fetch.Execute(context.Background(), env, json.RawMessage(fmt.Sprintf(`{"url":%q,"format":"html"}`, srv.URL+"/redirect")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, "/page") || !strings.Contains(res.Output, "<h1>Title</h1>") {
		t.Errorf("html format must keep the markup and report the resolved URL:\n%s", res.Output)
	}

	if _, err := fetch.Execute(context.Background(), env, json.RawMessage(fmt.Sprintf(`{"url":%q}`, srv.URL+"/image"))); err == nil {
		t.Error("an image body must be refused rather than dumped as bytes")
	}
}

// The guard is the reason webfetch can be allowed by default: a model that can name
// an internal address can otherwise read it. Loopback is the address a test can reach,
// and the same check rejects the metadata endpoint it is there to protect.
func TestWebfetchRefusesPrivateAddressesByDefault(t *testing.T) {
	var fetch Webfetch
	allowed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed {
			t.Error("a refused URL must never be requested")
		}
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, "ok")
	}))
	defer srv.Close()

	env := &Env{Config: &config.Config{}}
	for _, raw := range []string{srv.URL, "http://169.254.169.254/latest/meta-data/", "http://[::1]/", "http://10.0.0.1/"} {
		if _, err := fetch.Execute(context.Background(), env, json.RawMessage(fmt.Sprintf(`{"url":%q}`, raw))); err == nil {
			t.Errorf("%s fetched despite being private", raw)
		}
	}
	// Opting in makes the same loopback address fetchable, which is what the
	// self-hosted case needs.
	allowed = true
	env.Config.Fetch.AllowPrivate = true
	if _, err := fetch.Execute(context.Background(), env, json.RawMessage(fmt.Sprintf(`{"url":%q}`, srv.URL))); err != nil {
		t.Errorf("allowPrivate should permit the local server: %v", err)
	}
}

func TestWebfetchTruncatesToTheConfiguredBudget(t *testing.T) {
	body := strings.Repeat("x", 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, body)
	}))
	defer srv.Close()

	env := &Env{Config: &config.Config{Fetch: config.Fetch{AllowPrivate: true, MaxBytes: 64}}}
	var fetch Webfetch
	res, err := fetch.Execute(context.Background(), env, json.RawMessage(fmt.Sprintf(`{"url":%q,"format":"html"}`, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, strings.Repeat("x", 128)) {
		t.Error("MaxBytes ignored")
	}
	if !strings.Contains(res.Output, "truncated") {
		t.Errorf("a truncated body has to say so:\n%s", res.Output)
	}
}

// The framing of a fetched page is keyed on this label, so a web tool that forgets it
// would deliver a stranger's words as though they were the workspace's own.
func TestWebToolsDeclareTheirOrigin(t *testing.T) {
	for _, tc := range []struct {
		name string
		tool Tool
	}{
		{"webfetch", Webfetch{}},
		{"websearch", Websearch{}},
		{"read", Read{}},
	} {
		got := OriginOf(tc.tool)
		if tc.name == "read" {
			if got != "" {
				t.Errorf("read is the workspace talking, and it claimed origin %q", got)
			}
			continue
		}
		if got != "web" {
			t.Errorf("%s origin = %q, want web", tc.name, got)
		}
	}
}

// A repository page is mostly chrome: the nav, the sign-in header, the footer
// links and hundreds of icon-only list items. The body is what the model asked
// for, and the rest is replayed into every later request for nothing.
func TestHtmlToTextDropsPageChrome(t *testing.T) {
	page := `<html><head><title>Repo</title></head><body>
<header><nav><ul><li></li><li></li><li>Sign in</li></ul></nav>
<a href="/terms">Terms</a></header>
<main><article><h1>README</h1><p>The actual <b>content</b> lives here.</p>
<ul><li>real item</li><li></li></ul></article></main>
<aside>Sidebar noise</aside>
<footer><a href="/privacy">Privacy</a><p>© 2026</p></footer>
</body></html>`
	got := htmlToText(page)
	for _, unwanted := range []string{"Sign in", "Terms", "Privacy", "Sidebar noise", "© 2026"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("chrome %q survived:\n%s", unwanted, got)
		}
	}
	for _, want := range []string{"README", "The actual content lives here.", "- real item"} {
		if !strings.Contains(got, want) {
			t.Errorf("body %q lost:\n%s", want, got)
		}
	}
	for _, ln := range strings.Split(got, "\n") {
		if t2 := strings.TrimSpace(ln); t2 != "" && strings.Trim(t2, "-•|—–·") == "" {
			t.Errorf("bullet-only noise line survived: %q", ln)
		}
	}
}
