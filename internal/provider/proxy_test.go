package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
