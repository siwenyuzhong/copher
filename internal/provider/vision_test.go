package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"copher/internal/config"
)

// capture is a provider that records the request instead of answering it, because
// the question under test is what a model is handed, not what it says back.
type capture struct {
	id   string
	reqs chan Request
}

func (c *capture) ID() string { return c.id }

func (c *capture) Stream(ctx context.Context, req Request) (Stream, error) {
	c.reqs <- req
	return &emptyStream{}, nil
}

type emptyStream struct{}

func (s *emptyStream) Recv() (Delta, error) { return Delta{Kind: DeltaDone}, io.EOF }
func (s *emptyStream) Close() error         { return nil }

func captureRegistry(t *testing.T, vision bool) (*Registry, *capture) {
	t.Helper()
	cfg := &config.Config{Providers: map[string]config.Provider{"cap": {Type: "fake", Models: []config.ModelConfig{
		{ID: "m", Vision: vision}}}}}
	r, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := &capture{id: "cap", reqs: make(chan Request, 4)}
	r.providers["cap"] = c
	return r, c
}

func imageRequest() Request {
	return Request{Messages: []Message{
		{Role: "user", Text: "what is in this picture?", Images: []Image{
			{Mime: "image/png", Base64: "aGVsbG8="}}},
	}}
}

func TestVisionModelIsHandedTheImage(t *testing.T) {
	r, c := captureRegistry(t, true)
	st, err := r.Stream(context.Background(), "cap/m", imageRequest())
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	got := <-c.reqs
	if len(got.Messages[0].Images) != 1 || got.Messages[0].Images[0].Mime != "image/png" {
		t.Fatalf("a vision model should receive the picture: %+v", got.Messages[0])
	}
	if strings.Contains(got.Messages[0].Text, "left out") {
		t.Fatalf("the note belongs to the stripped path: %q", got.Messages[0].Text)
	}
}

func TestTextOnlyModelIsToldTheImageWasDropped(t *testing.T) {
	r, c := captureRegistry(t, false)
	st, err := r.Stream(context.Background(), "cap/m", imageRequest())
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	got := <-c.reqs
	if len(got.Messages[0].Images) != 0 {
		t.Fatalf("a text-only model must not be sent an image part: %+v", got.Messages[0].Images)
	}
	if !strings.Contains(got.Messages[0].Text, "1 image(s) left out") {
		t.Fatalf("the model should learn something was dropped: %q", got.Messages[0].Text)
	}
	// A model id the catalogue does not list is treated as text-only too: guessing
	// vision is how a whole turn dies on an endpoint that rejects the part, while a
	// stripped image costs one sentence.
	r2, c2 := captureRegistry(t, true)
	st2, err := r2.Stream(context.Background(), "cap/unlisted", imageRequest())
	if err != nil {
		t.Fatal(err)
	}
	st2.Close()
	if len((<-c2.reqs).Messages[0].Images) != 0 {
		t.Fatal("an unlisted model should not be handed a picture")
	}
}

func TestWithoutImagesKeepsTextAndSaysWhatFell(t *testing.T) {
	req := Request{Messages: []Message{
		{Role: "user", Text: "", Images: []Image{{Mime: "image/png"}, {Mime: "image/jpeg"}}},
		{Role: "assistant", Text: "I cannot see it"},
		{Role: "tool", Text: "output", ToolCallID: "t1"},
	}}
	out := req.WithoutImages()
	if !strings.HasPrefix(out.Messages[0].Text, "[2 image(s) left out: this model cannot see images]") ||
		!strings.Contains(out.Messages[0].Text, "Do not guess") {
		t.Fatalf("a picture-only turn should become its own note: %q", out.Messages[0].Text)
	}
	if out.Messages[1].Text != "I cannot see it" || out.Messages[2].Text != "output" {
		t.Fatal("messages that carried no image must pass through untouched")
	}
	if len(req.Messages[0].Images) != 2 {
		t.Fatal("stripping must not mutate the request it was given")
	}
}

// bodyOf posts one request through a real provider and returns the JSON it sent.
func bodyOf(t *testing.T, newProvider func(*http.Client, string) Provider, req Request) map[string]any {
	t.Helper()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("the request body is not JSON: %v (%s)", err, raw)
		}
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	st, err := newProvider(srv.Client(), srv.URL).Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if body == nil {
		t.Fatal("no request was posted")
	}
	return body
}

func TestOpenAIPayloadCarriesADataURLPart(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewOpenAI("oa", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, imageRequest())
	content := body["messages"].([]any)[0].(map[string]any)["content"]
	parts, ok := content.([]any)
	if !ok {
		t.Fatalf("a message with a picture must be sent as a part list, got %T", content)
	}
	var sawText, sawImage bool
	for _, p := range parts {
		m := p.(map[string]any)
		switch m["type"] {
		case "text":
			sawText = m["text"] == "what is in this picture?"
		case "image_url":
			u := m["image_url"].(map[string]any)["url"].(string)
			sawImage = u == "data:image/png;base64,aGVsbG8="
		}
	}
	if !sawText || !sawImage {
		t.Fatalf("the parts are wrong: %v", parts)
	}
}

func TestOpenAIPayloadStaysAPlainStringWithoutImages(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewOpenAI("oa", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, Request{Messages: []Message{{Role: "user", Text: "plain"}}})
	content := body["messages"].([]any)[0].(map[string]any)["content"]
	if content != "plain" {
		t.Fatalf("a text-only message should stay a string, got %#v", content)
	}
}

func TestAnthropicPayloadCarriesABase64Source(t *testing.T) {
	body := bodyOf(t, func(c *http.Client, url string) Provider {
		return NewAnthropic("an", config.Provider{BaseURL: url, APIKey: "k"}, c)
	}, imageRequest())
	blocks := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	var sawText, sawImage bool
	for _, b := range blocks {
		m := b.(map[string]any)
		switch m["type"] {
		case "text":
			sawText = m["text"] == "what is in this picture?"
		case "image":
			src := m["source"].(map[string]any)
			sawImage = src["type"] == "base64" && src["media_type"] == "image/png" && src["data"] == "aGVsbG8="
		}
	}
	if !sawText || !sawImage {
		t.Fatalf("the blocks are wrong: %v", blocks)
	}
}
