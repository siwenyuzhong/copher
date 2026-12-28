// Package provider normalizes streaming inference backends.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"copher/internal/config"
	"copher/internal/metrics"
)

// ModelInfo is a model exposed by the server.
type ModelInfo struct {
	Ref             string  `json:"ref"`
	Provider        string  `json:"provider"`
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Context         int     `json:"context"`
	Output          int     `json:"output"`
	Reasoning       bool    `json:"reasoning"`
	ReasoningEffort string  `json:"reasoningEffort,omitempty"`
	Vision          bool    `json:"vision"`
	Free            bool    `json:"free,omitempty"` // no charge: /models paints a green Free tag
	InputCost       float64 `json:"inputCost,omitempty"`
	OutputCost      float64 `json:"outputCost,omitempty"`
	// Hidden marks a model no client offers a person: the offline provider answers a
	// prompt by echoing it, which is what makes the whole pipeline runnable without
	// an API key. See VisibleModels.
	Hidden bool `json:"hidden,omitempty"`
}

// Request is a normalized inference request.
type Request struct {
	Model       string
	System      string
	Messages    []Message
	Tools       []ToolSpec
	MaxTokens   int
	Temperature *float64
	Reasoning   bool
	// ToolChoice, when set, pins the next message to a tool call: "required" is the
	// OpenAI-style "any tool", "auto" lets the model choose. The harness sets it on
	// the re-ask after a repetition loop, because a model that has just talked in
	// circles is not going to break the circle by being asked politely.
	ToolChoice string
	// ReasoningEffort tunes the thinking stage when the model supports it:
	// "" keeps the provider default, "off" disables thinking outright (the
	// single biggest lever on time-to-first-word), and low/medium/high ask
	// for a shorter or longer budget. Providers that only have a binary
	// switch honour off and ignore the graded values rather than fail.
	ReasoningEffort string
}

// Message is one provider-facing message.
type Message struct {
	Role       string // user | assistant | tool
	Text       string
	Reasoning  string
	ToolCalls  []ToolCall
	ToolCallID string
	ToolName   string
	// Images are the pictures this message carries, already base64 encoded. Only a
	// model advertised as visual receives them: the registry strips them otherwise,
	// because a gateway that has never seen an image part answers with a schema
	// error rather than with "I cannot see this".
	Images []Image
}

// Image is one picture in a message.
type Image struct {
	Mime   string // image/png, image/jpeg, image/gif, image/webp
	Base64 string
}

// WithoutImages replaces every picture with a note saying it was left out, so a
// text-only model still reads a coherent turn instead of finding a hole where the
// user said "look at this".
func (req Request) WithoutImages() Request {
	out := req
	out.Messages = append([]Message(nil), req.Messages...)
	for i, m := range out.Messages {
		if len(m.Images) == 0 {
			continue
		}
		note := fmt.Sprintf("[%d image(s) left out: this model cannot see images]", len(m.Images)) +
			" Do not guess their content from file names or repository files; if no reading of them appears elsewhere in the conversation, say plainly that you cannot see them."
		m.Images = nil
		if strings.TrimSpace(m.Text) == "" {
			m.Text = note
		} else {
			m.Text += "\n\n" + note
		}
		out.Messages[i] = m
	}
	return out
}

// userContent is the Chat Completions shape of a user message: a bare string while
// there is nothing to look at, and a part list as soon as a picture arrives.
func (m Message) userContent() any {
	if len(m.Images) == 0 {
		return m.Text
	}
	parts := make([]any, 0, len(m.Images)+1)
	if strings.TrimSpace(m.Text) != "" {
		parts = append(parts, map[string]any{"type": "text", "text": m.Text})
	}
	for _, im := range m.Images {
		parts = append(parts, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": "data:" + im.Mime + ";base64," + im.Base64,
			},
		})
	}
	return parts
}

// ToolCall is a model-requested tool invocation.
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolSpec describes a tool to the model.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// DeltaKind identifies a streamed fragment.
type DeltaKind int

const (
	DeltaText DeltaKind = iota
	DeltaReasoning
	DeltaToolStart
	DeltaToolArgs
	DeltaToolEnd
	DeltaUsage
	DeltaDone
)

// Delta is one streamed fragment.
type Delta struct {
	Kind      DeltaKind
	Text      string
	ToolIndex int
	ToolID    string
	ToolName  string
	Args      string
	Usage     *Usage
}

// Usage is provider-reported token accounting.
type Usage struct {
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	// CacheInInput says whether CacheRead is already counted inside Input. The
	// OpenAI-compatible and Gemini wire formats report prompt tokens including the
	// cached prefix, so adding the two fields double-counts the window; Anthropic
	// reports input_tokens excluding it, so adding them is correct. Anything that
	// measures how full the context is has to ask this first.
	CacheInInput bool
}

// Occupancy is how much of the model's context one request actually filled.
// Cached prompt tokens belong to the window either way; what differs between
// wire formats is whether they are also inside Input, which CacheInInput records.
// Adding the two fields unconditionally — as an Anthropic-shaped reading of an
// OpenAI-shaped one does — inflates the number until the runtime folds history it
// did not need to fold.
func (u Usage) Occupancy() int {
	n := u.Input
	if !u.CacheInInput {
		n += u.CacheRead + u.CacheWrite
	}
	return n
}

// Stream is an active inference stream.
type Stream interface {
	Recv() (Delta, error)
	Close() error
}

// Finisher is the optional second face of a Stream: once the stream has ended it
// reports why the provider stopped. "length"/"max_tokens" mean the answer was cut
// off by the output cap, so the caller can continue instead of treating the
// half-finished sentence as a reply.
type Finisher interface {
	Finish() string
}

// Truncated reports whether a finish reason means the reply hit the output limit.
func Truncated(finish string) bool {
	return finish == "length" || finish == "max_tokens"
}

// Provider is one inference backend.
type Provider interface {
	ID() string
	Stream(ctx context.Context, req Request) (Stream, error)
}

// HTTPError is a non-2xx provider response.
type HTTPError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("provider returned %d: %s", e.Status, truncate(e.Body, 400))
}

func (e *HTTPError) Retryable() bool {
	return e.Status == 429 || e.Status == 408 || e.Status >= 500
}

// Registry holds providers and enforces per-provider concurrency.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	cfg       *config.Config
	sems      map[string]chan struct{}
	limits    map[string]*rate.Limiter
	client    *http.Client
	models    []ModelInfo
	// met counts every attempt at an endpoint, retries included. It is set after
	// construction, and nil means nobody is watching.
	met *metrics.Metrics
}

// SetMetrics wires the provider request counter.
func (r *Registry) SetMetrics(m *metrics.Metrics) { r.met = m }

// NewRegistry builds providers from configuration.
func NewRegistry(cfg *config.Config) (*Registry, error) {
	r := &Registry{
		providers: map[string]Provider{},
		cfg:       cfg,
		sems:      map[string]chan struct{}{},
		limits:    map[string]*rate.Limiter{},
		client: &http.Client{
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        200,
				MaxIdleConnsPerHost: 64,
				IdleConnTimeout:     90 * time.Second,
				ForceAttemptHTTP2:   true,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("too many redirects")
				}
				return nil
			},
		},
	}
	for id, pc := range cfg.Providers {
		p, err := r.build(id, pc)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", id, err)
		}
		r.providers[id] = p
		r.sems[id] = make(chan struct{}, providerConcurrency(pc))
		r.limits[id] = newLimiter(pc)
	}
	r.rebuildModels()
	return r, nil
}

// providerConcurrency is how many inference streams may run against one provider
// at a time. Subagent fan-out and simultaneous sessions share this pool, so the
// default leaves headroom and per-provider config can raise it further.
func providerConcurrency(pc config.Provider) int {
	if pc.MaxConcurrent > 0 {
		return pc.MaxConcurrent
	}
	return 128
}

// newLimiter is the per-provider request budget. The offline provider is not
// rate limited; a remote one defaults to 20 requests per second with a burst of
// 40 and may be tuned per provider with "rateLimit" / "rateBurst".
func newLimiter(pc config.Provider) *rate.Limiter {
	if strings.EqualFold(pc.Type, "fake") {
		return nil
	}
	rps := pc.RateLimit
	if rps <= 0 {
		rps = 20
	}
	burst := pc.RateBurst
	if burst <= 0 {
		burst = 40
	}
	return rate.NewLimiter(rate.Limit(rps), burst)
}

func (r *Registry) build(id string, pc config.Provider) (Provider, error) {
	if strings.EqualFold(pc.Type, "fake") {
		return &Fake{id: id}, nil
	}
	client, err := r.clientFor(pc)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(pc.Type) {
	case "openai", "openai-compatible", "openrouter", "azure-openai":
		return NewOpenAI(id, pc, client), nil
	case "anthropic":
		return NewAnthropic(id, pc, client), nil
	case "gemini", "google", "gemini-native":
		return NewGemini(id, pc, client), nil
	case "":
		return nil, errors.New("missing type")
	default:
		return nil, fmt.Errorf("unknown provider type %q", pc.Type)
	}
}

// clientFor picks the HTTP client one provider's requests go through. An empty
// proxy means the shared client, whose transport reads HTTPS_PROXY/HTTP_PROXY — the
// one a terminal sets and a GUI app launched by launchd never inherits. A provider
// that names its own proxy gets a client of its own, because the transport is where
// a proxy lives and a shared one would send every other provider through it too.
func (r *Registry) clientFor(pc config.Provider) (*http.Client, error) {
	raw := strings.TrimSpace(pc.Proxy)
	if raw == "" {
		return r.client, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("proxy %q is not a URL like http://127.0.0.1:7897", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" {
		return nil, fmt.Errorf("proxy %q: unsupported scheme %q (use http, https or socks5)", raw, u.Scheme)
	}
	base, _ := r.client.Transport.(*http.Transport)
	tr := base
	if tr == nil {
		tr = &http.Transport{}
	} else {
		tr = tr.Clone()
	}
	tr.Proxy = http.ProxyURL(u)
	// A direct clone is the fallback when the proxy itself cannot be dialled: a
	// local proxy (Clash and the like) that is not running must not make every
	// model behind it fail when the upstream is reachable without it.
	direct := base
	if direct == nil {
		direct = &http.Transport{}
	} else {
		direct = direct.Clone()
	}
	direct.Proxy = nil
	return &http.Client{
		Transport:     newProxyFallback(tr, direct, u),
		CheckRedirect: r.client.CheckRedirect,
	}, nil
}

// proxyRetryCooldown is how long a proxy that failed to dial is skipped before
// it is tried again, so a proxy started after copher comes back into use on its own.
const proxyRetryCooldown = 30 * time.Second

// proxyFallback routes a provider's traffic through its configured proxy and
// falls back to a direct connection when the proxy itself cannot be dialled.
// Only a failure to reach the proxy triggers the fallback: an upstream error,
// a bad reply or a timeout after the connection succeeded is returned untouched.
type proxyFallback struct {
	proxied  http.RoundTripper
	direct   http.RoundTripper
	proxy    *url.URL
	cooldown time.Duration
	now      func() time.Time

	mu      sync.Mutex
	downTil time.Time
}

func newProxyFallback(proxied, direct http.RoundTripper, proxy *url.URL) *proxyFallback {
	return &proxyFallback{proxied: proxied, direct: direct, proxy: proxy}
}

func (t *proxyFallback) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.down() {
		return t.direct.RoundTrip(req)
	}
	resp, err := t.proxied.RoundTrip(req)
	if err == nil || !isProxyDialError(err, t.proxy) {
		return resp, err
	}
	// The failed dial left the request body consumed; every provider builds its
	// body from a bytes.Reader, so GetBody can hand the retry a fresh one.
	if req.Body != nil && req.GetBody == nil {
		return nil, err
	}
	directReq := req.Clone(req.Context())
	if req.GetBody != nil {
		body, berr := req.GetBody()
		if berr != nil {
			return nil, err
		}
		directReq.Body = body
	}
	resp, derr := t.direct.RoundTrip(directReq)
	if derr != nil {
		return nil, fmt.Errorf("proxy %s unreachable (%v) and direct request failed: %w", t.proxy.Redacted(), err, derr)
	}
	t.markDown()
	return resp, nil
}

func (t *proxyFallback) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *proxyFallback) cooldownDuration() time.Duration {
	if t.cooldown > 0 {
		return t.cooldown
	}
	return proxyRetryCooldown
}

func (t *proxyFallback) down() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.downTil.IsZero() && t.clock().Before(t.downTil)
}

func (t *proxyFallback) markDown() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.downTil = t.clock().Add(t.cooldownDuration())
}

// isProxyDialError reports whether err is the failure to reach the proxy
// itself. An http/https proxy wraps it in net.OpError{Op: "proxyconnect"}; a
// socks5 dial fails as a plain dial error naming the proxy's address.
func isProxyDialError(err error, proxy *url.URL) bool {
	var oe *net.OpError
	if !errors.As(err, &oe) {
		return false
	}
	if oe.Op == "proxyconnect" {
		return true
	}
	if oe.Op == "dial" && proxy != nil {
		return sameEndpoint(oe.Addr, proxy)
	}
	return false
}

func sameEndpoint(addr net.Addr, proxy *url.URL) bool {
	if addr == nil || proxy == nil {
		return false
	}
	port := proxy.Port()
	if port == "" {
		switch proxy.Scheme {
		case "https":
			port = "443"
		case "socks5":
			port = "1080"
		default:
			port = "80"
		}
	}
	return addr.String() == net.JoinHostPort(proxy.Hostname(), port)
}

func (r *Registry) rebuildModels() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buildModelsLocked()
}

// buildModelsLocked folds every configured model into the catalog. A context
// window or output cap written in config is the answer; a model that left one
// out gets the window its vendor publishes, and a model nobody recognizes gets
// the default. See config.ContextWindow for what is known and what is guessed.
// The vision flag is filled in the same way by modelEntry, from the table beside
// the windows.
func (r *Registry) buildModelsLocked() {
	r.models = r.models[:0]
	for pid, pc := range r.cfg.Providers {
		for _, m := range pc.Models {
			e := modelEntry(pid, m)
			e.Hidden = pid == config.OfflineProviderID
			r.models = append(r.models, e)
		}
	}
}

func modelEntry(pid string, m config.ModelConfig) ModelInfo {
	ctx := m.Context
	if ctx <= 0 {
		if published, ok := config.ContextWindow(m.ID); ok {
			ctx = published
		} else {
			ctx = config.DefaultContextWindow
		}
	}
	out := m.Output
	if out <= 0 {
		out = config.DefaultOutputWindow
	}
	return ModelInfo{
		Ref: pid + "/" + m.ID, Provider: pid, ID: m.ID,
		Name: firstNonEmpty(m.Name, m.ID), Context: ctx, Output: out,
		Reasoning: m.Reasoning, ReasoningEffort: m.ReasoningEffort,
		// A file that only lists an id says nothing about pictures, and a model the
		// vendor publishes as multimodal must not have them stripped for that silence.
		Vision: config.VisionFor(m.ID, m.Vision, m.VisionSet),
		Free:   m.Free, InputCost: m.InputCost, OutputCost: m.OutputCost,
	}
}

// Reload rebuilds providers and models from the provided config.
func (r *Registry) Reload(cfg *config.Config) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
	r.providers = map[string]Provider{}
	r.sems = map[string]chan struct{}{}
	r.limits = map[string]*rate.Limiter{}
	for id, pc := range cfg.Providers {
		p, err := r.build(id, pc)
		if err != nil {
			return fmt.Errorf("provider %s: %w", id, err)
		}
		r.providers[id] = p
		r.sems[id] = make(chan struct{}, providerConcurrency(pc))
		r.limits[id] = newLimiter(pc)
	}
	r.buildModelsLocked()
	return nil
}

// Register attaches one provider at runtime, replacing any with the same id, and
// folds its models into the catalog. Tests wire a scripted backend with it; a
// plugin could add one config alone cannot describe.
func (r *Registry) Register(p Provider, pc config.Provider) {
	r.mu.Lock()
	if r.cfg.Providers == nil {
		r.cfg.Providers = map[string]config.Provider{}
	}
	r.cfg.Providers[p.ID()] = pc
	r.providers[p.ID()] = p
	r.sems[p.ID()] = make(chan struct{}, providerConcurrency(pc))
	r.limits[p.ID()] = newLimiter(pc)
	r.mu.Unlock()
	r.rebuildModels()
}

// Models returns the configured model catalog.
func (r *Registry) Models() []ModelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ModelInfo, len(r.models))
	copy(out, r.models)
	return out
}

// VisibleModels is the catalog without the built-in offline provider — the list a
// person gets to pick from. Models() stays complete on purpose: a session that was
// started against it, and every test that runs a turn through it, must still resolve
// their model here.
func (r *Registry) VisibleModels() []ModelInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ModelInfo, 0, len(r.models))
	for _, m := range r.models {
		if m.Hidden {
			continue
		}
		out = append(out, m)
	}
	return out
}

// Model returns catalog info for a reference.
func (r *Registry) Model(ref string) (ModelInfo, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, m := range r.models {
		if m.Ref == ref {
			return m, true
		}
	}
	return ModelInfo{}, false
}

// Resolve splits a model reference.
func (r *Registry) Resolve(ref string) (Provider, string, error) {
	pid, mid := r.cfg.ModelRef(ref)
	r.mu.RLock()
	p, ok := r.providers[pid]
	r.mu.RUnlock()
	if !ok {
		return nil, "", fmt.Errorf("provider %q is not configured", pid)
	}
	return p, mid, nil
}

// Stream acquires a provider slot, retries retryable pre-stream failures, and
// returns the stream.
func (r *Registry) Stream(ctx context.Context, ref string, req Request) (Stream, error) {
	p, model, err := r.Resolve(ref)
	if err != nil {
		return nil, err
	}
	req.Model = model
	// The catalogue is the only place a vision capability is recorded, and a model
	// that is not in it is treated as text-only: an endpoint that rejects an unknown
	// content part fails the whole turn, while a stripped image costs one sentence.
	if info, ok := r.Model(ref); !ok || !info.Vision {
		req = req.WithoutImages()
	}
	// The budget is spent before a concurrency slot is taken, so a queued request
	// does not hold a slot while it waits for the provider's rate.
	if lim := r.limiter(p.ID()); lim != nil {
		if err := lim.Wait(ctx); err != nil {
			return nil, fmt.Errorf("provider %s rate limit: %w", p.ID(), err)
		}
	}
	sem := r.sem(p.ID())
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		st, err := p.Stream(ctx, req)
		// One observation per attempt, not per logical call: the retry is the part
		// an operator needs to see, and hiding it makes a rate-limited provider
		// look like a slow one.
		r.met.ProviderRequest(p.ID(), model, err)
		if err == nil {
			return &releaseStream{Stream: st, release: func() { <-sem }}, nil
		}
		lastErr = err
		var he *HTTPError
		if errors.As(err, &he) && he.Retryable() {
			delay := time.Duration(400*(attempt+1)) * time.Millisecond
			if he.RetryAfter > 0 {
				delay = he.RetryAfter
			}
			select {
			case <-time.After(delay):
				continue
			case <-ctx.Done():
				<-sem
				return nil, ctx.Err()
			}
		}
		break
	}
	<-sem
	return nil, lastErr
}

func (r *Registry) sem(id string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sems[id]
	if !ok {
		s = make(chan struct{}, providerConcurrency(r.cfg.Providers[id]))
		r.sems[id] = s
	}
	return s
}

// limiter returns the budget for a provider, or nil when it is not limited.
func (r *Registry) limiter(id string) *rate.Limiter {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.limits[id]
}

type releaseStream struct {
	Stream
	once    sync.Once
	release func()
}

func (s *releaseStream) Close() error {
	err := s.Stream.Close()
	s.once.Do(s.release)
	return err
}

// Finish forwards the wrapped stream's stop reason when it reports one, so
// wrapping never hides truncation from the engine.
func (s *releaseStream) Finish() string {
	if f, ok := s.Stream.(Finisher); ok {
		return f.Finish()
	}
	return ""
}

// EstimateTokens is a cheap heuristic shared by the runtime.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	// Roughly 4 bytes per token for mixed English/code; CJK is denser.
	n := len(text)/4 + 1
	cjk := 0
	for _, r := range text {
		if r >= 0x2E80 && r <= 0x9FFF {
			cjk++
		}
	}
	return n + cjk/2
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func parseRetryAfter(h string) time.Duration {
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(h); err == nil {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		return time.Until(t)
	}
	return 0
}

func readError(resp *http.Response) error {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return &HTTPError{Status: resp.StatusCode, Body: string(body), RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
}

// readSSE parses a server-sent-event stream.
func readSSE(r io.Reader, fn func(event, data string) error) error {
	br := newLineReader(r)
	var event string
	var data []string
	for {
		line, err := br.readLine()
		if err != nil {
			if err == io.EOF {
				if len(data) > 0 {
					_ = fn(event, strings.Join(data, "\n"))
				}
				return nil
			}
			return err
		}
		if line == "" {
			if len(data) > 0 {
				if err := fn(event, strings.Join(data, "\n")); err != nil {
					return err
				}
			}
			event = ""
			data = data[:0]
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			data = append(data, value)
		}
	}
}

type lineReader struct {
	buf []byte
	r   io.Reader
	pos int
	n   int
}

func newLineReader(r io.Reader) *lineReader {
	return &lineReader{r: r, buf: make([]byte, 64<<10)}
}

func (l *lineReader) readLine() (string, error) {
	var out []byte
	for {
		for l.pos < l.n {
			c := l.buf[l.pos]
			l.pos++
			if c == '\n' {
				if len(out) > 0 && out[len(out)-1] == '\r' {
					out = out[:len(out)-1]
				}
				return string(out), nil
			}
			out = append(out, c)
		}
		n, err := l.r.Read(l.buf)
		l.pos, l.n = 0, n
		if n > 0 {
			continue
		}
		if err != nil {
			if len(out) > 0 {
				if out[len(out)-1] == '\r' {
					out = out[:len(out)-1]
				}
				return string(out), nil
			}
			return "", err
		}
	}
}
