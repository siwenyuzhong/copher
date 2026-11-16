package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"copher/internal/config"
)

func limitedRegistry(t *testing.T, rps float64, burst int) *Registry {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":" +
			"[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n"))
		w.Write([]byte("data: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	cfg := &config.Config{Providers: map[string]config.Provider{
		"lim": {
			Type: "openai-compatible", BaseURL: srv.URL, APIKey: "k",
			Models:    []config.ModelConfig{{ID: "m"}},
			RateLimit: rps,
			RateBurst: burst,
		},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func streamOnce(t *testing.T, r *Registry) {
	t.Helper()
	st, err := r.Stream(context.Background(), "lim/m", Request{})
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

// The budget is spent before the concurrency slot, so waiting for the rate never
// blocks other requests from streaming.
func TestRateLimitSpacesRequests(t *testing.T) {
	r := limitedRegistry(t, 20, 1)
	start := time.Now()
	for i := 0; i < 5; i++ {
		streamOnce(t, r)
	}
	elapsed := time.Since(start)
	// One token in the bucket at 20 rps: four of the five requests must wait.
	if elapsed < 150*time.Millisecond {
		t.Fatalf("no rate limiting observed: %s for 5 requests", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("rate limit is far too strict: %s", elapsed)
	}
}

func TestFakeIsNotLimited(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.Provider{
		"fake": {Type: "fake", Models: []config.ModelConfig{{ID: "echo"}}},
	}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if lim := r.limiter("fake"); lim != nil {
		t.Fatal("the offline provider must not be rate limited")
	}
}

// A context that is already finished must not spin waiting for a token.
func TestRateLimitHonoursContext(t *testing.T) {
	r := limitedRegistry(t, 0.1, 1)
	streamOnce(t, r) // drains the single token
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := r.Stream(ctx, "lim/m", Request{}); err == nil {
		t.Fatal("expected the cancelled request to fail")
	}
}
