package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"

	"copher/internal/config"
)

// Webfetch retrieves a URL as text.
type Webfetch struct{}

func (Webfetch) Name() string { return "webfetch" }
func (Webfetch) Description() string {
	return "Fetch an HTTP(S) URL and return it as markdown (default), text or html. Markdown/text keep the body and strip page chrome (nav, headers, footers, forms, scripts); use format=html when the markup itself is what you need."
}
func (Webfetch) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"url":{"type":"string"},"format":{"type":"string","enum":["markdown","text","html"]},"timeout":{"type":"integer","description":"Seconds, max 120"}},"required":["url"]}`)
}
func (Webfetch) Mutating() bool { return false }

// Steerable is the cancel mode: a page that is still being fetched has no
// partial result worth waiting for once the user has said what they meant —
// the fetch is re-asked differently, or not at all.
func (Webfetch) Steerable() string { return SteerCancel }

// Origin: the body is a stranger's HTML, rendered.
func (Webfetch) Origin() string { return "web" }
func (Webfetch) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		URL string `json:"url"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "webfetch", []string{a.URL}, nil
}
func (Webfetch) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		URL     string `json:"url"`
		Format  string `json:"format"`
		Timeout int    `json:"timeout"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if a.Timeout <= 0 || a.Timeout > 120 {
		a.Timeout = 30
	}
	allowPrivate := env.Config.Fetch.AllowPrivate
	u, err := parsePublicURL(a.URL, allowPrivate)
	if err != nil {
		return Result{}, err
	}
	maxBytes := env.Config.Fetch.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 5 << 20
	}
	client := &http.Client{
		Timeout: time.Duration(a.Timeout) * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			_, err := parsePublicURL(req.URL.String(), allowPrivate)
			return err
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("User-Agent", "copher/0.1 (+https://github.com/)")
	req.Header.Set("Accept", "text/html,application/json,text/plain;q=0.9,*/*;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("fetch returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return Result{}, err
	}
	truncated := false
	if int64(len(body)) > maxBytes {
		body = body[:maxBytes]
		truncated = true
	}
	ct := resp.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "application/octet-stream") {
		return Result{}, fmt.Errorf("unsupported content type %q", ct)
	}
	// The reader judges a page by where it came from, so the header names the
	// address that actually served the body while keeping the one that was asked
	// for: a redirect is how a benign link turns into a different site.
	final := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	source := final
	if final != u.String() {
		source = fmt.Sprintf("%s (redirected from %s)", final, u.String())
	}
	content := string(body)
	switch strings.ToLower(a.Format) {
	case "html":
		// raw
	case "text":
		content = htmlToText(content)
	default:
		content = htmlToMarkdown(content)
	}
	out := fmt.Sprintf("URL: %s\nContent-Type: %s\n\n%s", source, ct, content)
	if truncated {
		out += fmt.Sprintf("\n\n... truncated at %d bytes", maxBytes)
	}
	return Result{Output: clamp(env, out, env.Config.Limits.ToolOutputBytes*8)}, nil
}

func parsePublicURL(raw string, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("only http and https are supported")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host")
	}
	if allowPrivate {
		return u, nil
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("refusing to fetch private address %s", ip)
		}
		return u, nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(context.Background(), host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	for _, ip := range ips {
		if !isPublicIP(ip.IP) {
			return nil, fmt.Errorf("refusing to fetch %s (resolves to private address %s)", host, ip.IP)
		}
	}
	return u, nil
}

func isPublicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())
}

var (
	reScript = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>|<style[^>]*>.*?</style>|<noscript[^>]*>.*?</noscript>`)
	reBreak  = regexp.MustCompile(`(?i)<(br|/p|/div|/li|/tr|/h[1-6]|/pre)[^>]*>`)
	reLI     = regexp.MustCompile(`(?i)<li[^>]*>`)
	reTag    = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpace  = regexp.MustCompile(`[ \t]+`)
	reBlank  = regexp.MustCompile(`\n{3,}`)
	// Page chrome is navigation, not content: a repository page or a doc site
	// wraps its article in headers, footers, navs and asides whose text ("Sign
	// in", "Terms", "Privacy") otherwise outnumbers the body and is replayed into
	// every later request. RE2 has no backreferences, so each wrapper is its own
	// pattern; a nested same-name wrapper stops at the first close, which is the
	// acceptable edge of a heuristic.
	reChrome = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<nav[^>]*>.*?</nav>`),
		regexp.MustCompile(`(?is)<header[^>]*>.*?</header>`),
		regexp.MustCompile(`(?is)<footer[^>]*>.*?</footer>`),
		regexp.MustCompile(`(?is)<aside[^>]*>.*?</aside>`),
		regexp.MustCompile(`(?is)<form[^>]*>.*?</form>`),
		regexp.MustCompile(`(?is)<template[^>]*>.*?</template>`),
		regexp.MustCompile(`(?is)<svg[^>]*>.*?</svg>`),
		regexp.MustCompile(`(?is)<button[^>]*>.*?</button>`),
		regexp.MustCompile(`(?is)<select[^>]*>.*?</select>`),
	}
)

func htmlToText(s string) string {
	s = reScript.ReplaceAllString(s, "")
	for _, re := range reChrome {
		s = re.ReplaceAllString(s, "")
	}
	s = reBreak.ReplaceAllString(s, "\n")
	s = reLI.ReplaceAllString(s, "\n- ")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reSpace.ReplaceAllString(s, " ")
	// An empty list item renders as a lone bullet; a page full of icon-only
	// entries leaves hundreds of them. Drop the bullet-only lines, keep the blank
	// ones so paragraph breaks survive.
	lines := strings.Split(s, "\n")
	kept := lines[:0]
	for _, ln := range lines {
		if t := strings.TrimSpace(ln); t != "" && strings.Trim(t, "-•|—–·") == "" {
			continue
		}
		kept = append(kept, ln)
	}
	s = strings.Join(kept, "\n")
	s = reBlank.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func htmlToMarkdown(s string) string { return htmlToText(s) }

// Websearch searches the web through a configured provider.
type Websearch struct{}

func (Websearch) Name() string { return "websearch" }
func (Websearch) Description() string {
	return "Search the web and return titles, URLs and snippets. Requires websearch configuration."
}
func (Websearch) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"query":{"type":"string"},"count":{"type":"integer"}},"required":["query"]}`)
}
func (Websearch) Mutating() bool { return false }

// Steerable is the cancel mode, for Webfetch's reason: results already
// downloaded are in the context; the ones still in flight are the ones the
// steer will make the model want differently.
func (Websearch) Steerable() string { return SteerCancel }

// Origin: titles and snippets are an index somebody else can edit.
func (Websearch) Origin() string { return "web" }
func (Websearch) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Query string `json:"query"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "websearch", []string{a.Query}, nil
}
func (Websearch) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	var a struct {
		Query string `json:"query"`
		Count int    `json:"count"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(a.Query) == "" {
		return Result{}, fmt.Errorf("query is required")
	}
	if a.Count <= 0 || a.Count > 20 {
		a.Count = 8
	}
	cfg := env.Config.WebSearch
	switch strings.ToLower(cfg.Provider) {
	case "", "none":
		return Result{}, fmt.Errorf("websearch is not configured; set websearch.provider to bing, brave or tavily")
	case "bing":
		return bingSearch(ctx, cfg, a.Query, a.Count)
	case "brave":
		return braveSearch(ctx, cfg, a.Query, a.Count)
	case "tavily":
		return tavilySearch(ctx, cfg, a.Query, a.Count)
	default:
		return Result{}, fmt.Errorf("unknown websearch provider %q", cfg.Provider)
	}
}

// bingSearch scrapes Bing's HTML results page. It needs no API key, which
// makes it the zero-config provider; the trade-off is that Bing may throttle
// heavy use, so brave or tavily remain available for production traffic.
func bingSearch(ctx context.Context, cfg config.WebSearch, query string, count int) (Result, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://www.bing.com/search"
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return Result{}, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", fmt.Sprint(count))
	u.RawQuery = q.Encode()
	// A cookie jar matters: a cold Bing session often gets a results page
	// with no organic hits at all until it has served the handshake cookies,
	// so a second attempt over the same jar is usually the difference.
	jar, err := cookiejar.New(nil)
	if err != nil {
		return Result{}, err
	}
	client := &http.Client{Timeout: 30 * time.Second, Jar: jar}
	var hits []bingHit
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return Result{}, err
		}
		// A browser UA keeps the reply on the plain results page instead of the
		// consent/bot-check page.
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36")
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
		resp, err := client.Do(req)
		if err != nil {
			return Result{}, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if err != nil {
			return Result{}, err
		}
		if resp.StatusCode != http.StatusOK {
			snippet := htmlToText(string(body))
			if len(snippet) > 200 {
				snippet = snippet[:200]
			}
			return Result{}, fmt.Errorf("bing search returned %d: %s", resp.StatusCode, snippet)
		}
		hits = parseBingResults(string(body), count)
		if len(hits) > 0 {
			break
		}
	}
	var b strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n\n", i+1, h.title, h.url, h.snippet)
	}
	if b.Len() == 0 {
		return Result{Output: "No results."}, nil
	}
	return Result{Output: strings.TrimSpace(b.String())}, nil
}

type bingHit struct {
	title   string
	url     string
	snippet string
}

var (
	reBingLink = regexp.MustCompile(`(?is)<h2[^>]*>\s*<a[^>]+href="([^"]+)"[^>]*>(.*?)</a>`)
	reBingSnip = regexp.MustCompile(`(?is)<p[^>]*>(.*?)</p>`)
)

// parseBingResults extracts the organic hits. Each result starts with the
// literal "<li class=\"b_algo\""; a block runs to the next marker (nested
// lists would break a plain non-greedy match, so we slice on markers).
func parseBingResults(body string, count int) []bingHit {
	const marker = `<li class="b_algo"`
	var starts []int
	for i := 0; i < len(body); {
		j := strings.Index(body[i:], marker)
		if j < 0 {
			break
		}
		starts = append(starts, i+j)
		i += j + len(marker)
	}
	var hits []bingHit
	for k, s := range starts {
		end := len(body)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		block := body[s:end]
		m := reBingLink.FindStringSubmatch(block)
		if m == nil {
			continue
		}
		link := html.UnescapeString(m[1])
		if !strings.HasPrefix(link, "http://") && !strings.HasPrefix(link, "https://") {
			continue
		}
		h := bingHit{title: htmlToText(m[2]), url: link}
		if sm := reBingSnip.FindStringSubmatch(block); sm != nil {
			h.snippet = htmlToText(sm[1])
		}
		hits = append(hits, h)
		if len(hits) >= count {
			break
		}
	}
	return hits
}

func braveSearch(ctx context.Context, cfg config.WebSearch, query string, count int) (Result, error) {
	if cfg.APIKey == "" {
		return Result{}, fmt.Errorf("brave search requires websearch.apiKey")
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://api.search.brave.com/res/v1/web/search"
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return Result{}, err
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", fmt.Sprint(count))
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", cfg.APIKey)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Result{}, fmt.Errorf("brave search returned %d: %s", resp.StatusCode, string(body))
	}
	var out struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Result{}, err
	}
	var b strings.Builder
	for i, r := range out.Web.Results {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n\n", i+1, r.Title, r.URL, htmlToText(r.Description))
	}
	if b.Len() == 0 {
		return Result{Output: "No results."}, nil
	}
	return Result{Output: strings.TrimSpace(b.String())}, nil
}

func tavilySearch(ctx context.Context, cfg config.WebSearch, query string, count int) (Result, error) {
	if cfg.APIKey == "" {
		return Result{}, fmt.Errorf("tavily search requires websearch.apiKey")
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://api.tavily.com/search"
	}
	body, _ := json.Marshal(map[string]any{
		"api_key": cfg.APIKey, "query": query, "max_results": count, "include_answer": false,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Result{}, fmt.Errorf("tavily search returned %d: %s", resp.StatusCode, string(b))
	}
	var out struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Result{}, err
	}
	var b strings.Builder
	for i, r := range out.Results {
		fmt.Fprintf(&b, "%d. %s\n   %s\n   %s\n\n", i+1, r.Title, r.URL, strings.TrimSpace(r.Content))
	}
	if b.Len() == 0 {
		return Result{Output: "No results."}, nil
	}
	return Result{Output: strings.TrimSpace(b.String())}, nil
}
