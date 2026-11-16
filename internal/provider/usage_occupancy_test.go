package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"copher/internal/config"
)

// Whether the cached prefix is already counted inside Input is a property of the
// wire format, not of the runtime: OpenAI-compatible gateways and Gemini report
// prompt tokens including it, Anthropic reports input tokens excluding it. The
// engine measures how full the context is from these numbers, and adding the two
// fields where one already contains the other inflates the reading until history
// gets folded that no request needed to fold.
func TestOpenAIUsageMarksTheCachedPrefixAsIncluded(t *testing.T) {
	body := `data: {"choices":[{"index":0,"delta":{"content":"ok"}}],"usage":` +
		`{"prompt_tokens":5000,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":4000}}}` + "\n\n" +
		"data: [DONE]\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	st, err := NewOpenAI("oa", config.Provider{BaseURL: srv.URL, APIKey: "k"}, &http.Client{}).
		Stream(context.Background(), Request{Model: "qwen-plus", Messages: []Message{{Role: "user", Text: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	var last *Usage
	for _, d := range drain(t, st) {
		if d.Kind == DeltaUsage {
			last = d.Usage
		}
	}
	if last == nil {
		t.Fatal("no usage arrived")
	}
	if !last.CacheInInput {
		t.Fatal("prompt_tokens carries the cached prefix in this format")
	}
	if got := last.Occupancy(); got != 5000 {
		t.Fatalf("occupancy = %d; the window holds 5000 prompt tokens, not 9000", got)
	}
}

// The same rule checked on the second format that reports it: cachedContentTokenCount
// is a slice of promptTokenCount.
func TestGeminiUsageMarksTheCachedPrefixAsIncluded(t *testing.T) {
	base, _ := geminiSrv(t, `data: {"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,`+
		`"cachedContentTokenCount":8}}`+"\n\n")
	var last *Usage
	for _, d := range geminiDeltas(t, base, textReq("hi")) {
		if d.Kind == DeltaUsage {
			last = d.Usage
		}
	}
	if last == nil {
		t.Fatal("no usage arrived")
	}
	if !last.CacheInInput || last.Occupancy() != 100 {
		t.Fatalf("gemini occupancy = %d with CacheInInput=%v, want 100 and true", last.Occupancy(), last.CacheInInput)
	}
}

// Anthropic is the shape that has to add the two: input_tokens counts only the
// tokens that were not read from the cache.
func TestAnthropicShapeAddsTheCache(t *testing.T) {
	anthropic := Usage{Input: 1000, CacheRead: 8000, CacheWrite: 500}
	if anthropic.CacheInInput {
		t.Fatal("an Anthropic reading must not claim the cache is inside input_tokens")
	}
	if got := anthropic.Occupancy(); got != 9500 {
		t.Fatalf("occupancy = %d, want the three pieces summed", got)
	}
	openai := Usage{Input: 1000, CacheRead: 800, CacheInInput: true}
	if got := openai.Occupancy(); got != 1000 {
		t.Fatalf("occupancy = %d, want the prompt reading alone", got)
	}
}
