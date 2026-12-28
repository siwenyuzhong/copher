package provider

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"copher/internal/config"
)

// sseHandler answers a chat-completions request with one token and [DONE].
func sseHandler(hits *int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			atomic.AddInt32(hits, 1)
		}
		w.Header().Set("content-type", "text/event-stream")
		w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":" +
			"[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n"))
		w.Write([]byte("data: [DONE]\n\n"))
	}
}

func drainRef(t *testing.T, r *Registry, ref string) {
	t.Helper()
	st, err := r.Stream(context.Background(), ref, Request{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := st.Recv(); err != nil {
			break
		}
	}
	st.Close()
}

// A provider that names its own proxy must reach the upstream through it. The base
// URL names a host that does not resolve, so the request can only succeed when the
// proxy is the one that answers.
func TestProviderProxyIsUsedForItsOwnRequests(t *testing.T) {
	var proxied int32
	proxy := httptest.NewServer(sseHandler(&proxied))
	defer proxy.Close()

	cfg := &config.Config{Providers: map[string]config.Provider{
		"far": {
			Type: "openai-compatible", BaseURL: "http://upstream.invalid/v1", APIKey: "k",
			Proxy: proxy.URL, Models: []config.ModelConfig{{ID: "m"}},
		},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	drainRef(t, r, "far/m")
	if atomic.LoadInt32(&proxied) != 1 {
		t.Fatalf("the proxy saw %d requests, want 1", proxied)
	}
}

// The proxy is per provider: one entry naming a proxy must not route another
// provider's traffic through it.
func TestProxyDoesNotLeakToAnotherProvider(t *testing.T) {
	var proxied, direct int32
	proxy := httptest.NewServer(sseHandler(&proxied))
	defer proxy.Close()
	srv := httptest.NewServer(sseHandler(&direct))
	defer srv.Close()

	cfg := &config.Config{Providers: map[string]config.Provider{
		"far": {
			Type: "openai-compatible", BaseURL: "http://upstream.invalid/v1", APIKey: "k",
			Proxy: proxy.URL, Models: []config.ModelConfig{{ID: "m"}},
		},
		"near": {
			Type: "openai-compatible", BaseURL: srv.URL, APIKey: "k",
			Models: []config.ModelConfig{{ID: "m"}},
		},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	drainRef(t, r, "near/m")
	if atomic.LoadInt32(&proxied) != 0 {
		t.Fatalf("the proxy saw %d requests from a provider that never named it", proxied)
	}
	if atomic.LoadInt32(&direct) != 1 {
		t.Fatalf("the direct server saw %d requests, want 1", direct)
	}
}

// A proxy that is not a URL is a configuration mistake and must be said as one at
// load, not as a dial error on every turn.
func TestBadProxyIsRejectedAtLoad(t *testing.T) {
	for _, bad := range []string{"127.0.0.1:7897", "://nope", "ftp://127.0.0.1:21"} {
		cfg := &config.Config{Providers: map[string]config.Provider{
			"p": {
				Type: "openai-compatible", BaseURL: "http://upstream.invalid/v1", APIKey: "k",
				Proxy: bad, Models: []config.ModelConfig{{ID: "m"}},
			},
		}}
		_, err := NewRegistry(cfg)
		if err == nil {
			t.Fatalf("proxy %q was accepted", bad)
		}
		if !strings.Contains(err.Error(), "proxy") {
			t.Fatalf("proxy %q: the error does not name the proxy: %v", bad, err)
		}
	}
}

// A proxy that is not running must not make the model unusable: the request
// falls through to a direct connection and the turn succeeds.
func TestProxyDownFallsBackToDirect(t *testing.T) {
	var direct int32
	srv := httptest.NewServer(sseHandler(&direct))
	defer srv.Close()

	// A port nobody listens on: bind, read the address, close.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr := dead.Addr().String()
	dead.Close()

	cfg := &config.Config{Providers: map[string]config.Provider{
		"p": {
			Type: "openai-compatible", BaseURL: srv.URL, APIKey: "k",
			Proxy: "http://" + proxyAddr, Models: []config.ModelConfig{{ID: "m"}},
		},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	drainRef(t, r, "p/m")
	if atomic.LoadInt32(&direct) != 1 {
		t.Fatalf("the direct server saw %d requests, want 1", direct)
	}
}

// The fallback must not hide the proxy when it is alive: once the proxy comes
// back after the cooldown, traffic goes through it again.
func TestProxyFallbackRetriesProxyAfterCooldown(t *testing.T) {
	var proxied int32
	proxy := httptest.NewServer(sseHandler(&proxied))
	defer proxy.Close()

	cfg := &config.Config{Providers: map[string]config.Provider{
		"p": {
			Type: "openai-compatible", BaseURL: "http://upstream.invalid/v1", APIKey: "k",
			Proxy: proxy.URL, Models: []config.ModelConfig{{ID: "m"}},
		},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := r.Resolve("p/m")
	if err != nil {
		t.Fatal(err)
	}
	rt := proxyTransportOf(t, p)
	if rt == nil {
		t.Fatal("provider is not using the proxy transport")
	}
	now := time.Unix(1_700_000_000, 0)
	rt.now = func() time.Time { return now }

	// First request through the live proxy succeeds and never marks it down.
	drainRef(t, r, "p/m")
	if atomic.LoadInt32(&proxied) != 1 {
		t.Fatalf("the proxy saw %d requests, want 1", proxied)
	}

	// A proxy that failed within the cooldown is skipped, then tried again once
	// the cooldown has passed.
	rt.mu.Lock()
	rt.downTil = now.Add(5 * time.Second)
	rt.mu.Unlock()
	if !rt.down() {
		t.Fatal("a proxy marked down must be skipped during the cooldown")
	}
	now = now.Add(10 * time.Second)
	if rt.down() {
		t.Fatal("the proxy must be tried again after the cooldown")
	}
	drainRef(t, r, "p/m")
	if atomic.LoadInt32(&proxied) != 2 {
		t.Fatalf("after cooldown the proxy saw %d requests, want 2", proxied)
	}
}

// An upstream error returned through a healthy proxy is not a proxy problem and
// must reach the caller instead of silently switching to a direct connection.
func TestProxyUpstreamErrorIsNotSwallowed(t *testing.T) {
	var proxied, direct int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&proxied, 1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"boom"}`))
	}))
	defer proxy.Close()
	upstream := httptest.NewServer(sseHandler(&direct))
	defer upstream.Close()

	cfg := &config.Config{Providers: map[string]config.Provider{
		"p": {
			Type: "openai-compatible", BaseURL: "http://upstream.invalid/v1", APIKey: "k",
			Proxy: proxy.URL, Models: []config.ModelConfig{{ID: "m"}},
		},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Stream(context.Background(), "p/m", Request{})
	if err == nil {
		t.Fatal("a 500 from the upstream through the proxy must fail the request")
	}
	if atomic.LoadInt32(&direct) != 0 {
		t.Fatalf("the direct server saw %d requests on an upstream error", direct)
	}
}

func proxyTransportOf(t *testing.T, p Provider) *proxyFallback {
	t.Helper()
	if o, ok := p.(*OpenAI); ok {
		rt, _ := o.client.Transport.(*proxyFallback)
		return rt
	}
	return nil
}
