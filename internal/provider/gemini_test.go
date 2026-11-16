package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
)

// geminiSeen is what one request left the transport: the URL it was posted to, the
// headers, and the decoded body.
type geminiSeen struct {
	Request *http.Request
	Body    map[string]any
}

// geminiSrv answers a stream with the given body and records what was sent. Every
// test below is a claim about one of those three, so none of them can pass without
// the wire actually being spoken to.
func geminiSrv(t *testing.T, stream string) (base string, seen *geminiSeen) {
	t.Helper()
	seen = &geminiSeen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen.Body = map[string]any{}
		if err := json.Unmarshal(raw, &seen.Body); err != nil {
			t.Errorf("the request body is not JSON: %v (%s)", err, raw)
		}
		seen.Request = r.Clone(context.Background())
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, stream)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, seen
}

func geminiAt(base string) *Gemini {
	return NewGemini("gm", config.Provider{BaseURL: base, APIKey: "secret-key"}, &http.Client{})
}

// drain reads a stream to the end and returns the deltas in order.
func drain(t *testing.T, st Stream) []Delta {
	t.Helper()
	defer st.Close()
	var out []Delta
	for {
		d, err := st.Recv()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
		if len(out) > 200 {
			t.Fatal("the stream never ends")
		}
	}
}

func geminiDeltas(t *testing.T, base string, req Request) []Delta {
	t.Helper()
	st, err := geminiAt(base).Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return drain(t, st)
}

func textReq(text string) Request {
	return Request{Model: "gemini-2.5-pro", Messages: []Message{{Role: "user", Text: text}}}
}

// The default endpoint is a claim about a vendor, so it is checked as a claim: a URL
// nobody dialed, rather than a live call to Google from a unit test.
func TestGeminiDefaultEndpointIsTheVendorStreamVerb(t *testing.T) {
	g := NewGemini("gm", config.Provider{APIKey: "k"}, &http.Client{})
	if !strings.HasPrefix(g.baseURL, "https://generativelanguage.googleapis.com") {
		t.Fatalf("base: %s", g.baseURL)
	}
	u := g.endpoint("gemini-2.5-pro")
	want := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"
	if u != want {
		t.Fatalf("\ngot  %s\nwant %s", u, want)
	}
	// A tuned model already spells itself as a resource name, and that slash is part
	// of the name rather than part of the routing.
	if got := g.endpoint("models/tuned-1"); !strings.HasSuffix(got, "/v1beta/models/tuned-1:streamGenerateContent?alt=sse") {
		t.Fatalf("a resource name must not be nested twice: %s", got)
	}
}

func TestGeminiKeyTravelsInItsOwnHeader(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	st, err := geminiAt(base).Stream(context.Background(), textReq("hi"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if got := seen.Request.Header.Get("x-goog-api-key"); got != "secret-key" {
		t.Fatalf("the key belongs in x-goog-api-key, not Authorization: %q / %q",
			got, seen.Request.Header.Get("Authorization"))
	}
}

func TestGeminiKeepsAnAPIVersionItWasGiven(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	// The stand-in server answers any path, so the URL below really is the claim: a
	// base URL that names its version must not be given another one.
	g := NewGemini("gm", config.Provider{BaseURL: base + "/v1", APIKey: "k"}, &http.Client{})
	st, err := g.Stream(context.Background(), textReq("hi"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	// The httptest server stands in for a gateway that names its version in the base
	// URL; appending a second one there would ask for an endpoint that does not exist.
	if !strings.HasPrefix(seen.Request.URL.Path, "/v1/models/") {
		t.Fatalf("a base URL that names its version must not get another: %s", seen.Request.URL.Path)
	}
}

func TestGeminiRequestShape(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	temp := 0.2
	st, err := geminiAt(base).Stream(context.Background(), Request{
		Model:  "gemini-2.5-pro",
		System: "be brief",
		Messages: []Message{
			{Role: "user", Text: "read it"},
			{Role: "assistant", Text: "reading", ToolCalls: []ToolCall{
				{ID: "call_1", Name: "read", Input: json.RawMessage(`{"path":"a.go"}`)},
			}},
			{Role: "tool", Text: "package main", ToolName: "read", ToolCallID: "call_1"},
			{Role: "user", Text: "and now?"},
		},
		MaxTokens: 4321, Temperature: &temp,
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	sys := seen.Body["systemInstruction"].(map[string]any)
	if parts := sys["parts"].([]any); parts[0].(map[string]any)["text"] != "be brief" {
		t.Fatalf("the system prompt did not land in systemInstruction: %v", sys)
	}
	cfg := seen.Body["generationConfig"].(map[string]any)
	if cfg["maxOutputTokens"] != float64(4321) || cfg["temperature"] != 0.2 {
		t.Fatalf("tuning was not carried over: %v", cfg)
	}
	contents := seen.Body["contents"].([]any)
	// The tool result and the message that follows it are both the user's, so they
	// travel as one turn rather than as two neighbours.
	if len(contents) != 3 {
		t.Fatalf("want user, model, user(+result), got %d: %v", len(contents), contents)
	}
	model := contents[1].(map[string]any)
	if model["role"] != "model" {
		t.Fatalf("an assistant turn is called model here: %v", model)
	}
	call := model["parts"].([]any)[1].(map[string]any)["functionCall"].(map[string]any)
	if call["name"] != "read" || call["args"].(map[string]any)["path"] != "a.go" {
		t.Fatalf("the functionCall is wrong: %v", call)
	}
	toolTurn := contents[2].(map[string]any)
	parts := toolTurn["parts"].([]any)
	resp := parts[0].(map[string]any)["functionResponse"].(map[string]any)
	if toolTurn["role"] != "user" || resp["name"] != "read" ||
		resp["response"].(map[string]any)["content"] != "package main" {
		t.Fatalf("a tool result comes back inside a user turn: %v", toolTurn)
	}
	if parts[1].(map[string]any)["text"] != "and now?" {
		t.Fatalf("the message after a tool round was dropped: %v", parts[1])
	}
}

func TestGeminiFoldsSeveralToolResultsIntoOneTurn(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	st, err := geminiAt(base).Stream(context.Background(), Request{Model: "m", Messages: []Message{
		{Role: "user", Text: "both"},
		{Role: "assistant", ToolCalls: []ToolCall{
			{ID: "c1", Name: "read", Input: json.RawMessage(`{}`)},
			{ID: "c2", Name: "list_dir", Input: json.RawMessage(`{}`)},
		}},
		{Role: "tool", Text: "one", ToolName: "read", ToolCallID: "c1"},
		{Role: "tool", Text: "two", ToolName: "list_dir", ToolCallID: "c2"},
		{Role: "user", Text: "thanks"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	// The engine records one message per call; the API reads a round trip as one turn
	// holding every answer, and refuses the same pair split across neighbours.
	contents := seen.Body["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("want user, model, user — the two results share a turn, got %d: %v", len(contents), contents)
	}
	round := contents[1].(map[string]any)
	if round["role"] != "model" {
		t.Fatalf("the calls are the model's: %v", round)
	}
	if n := len(round["parts"].([]any)); n != 2 {
		t.Fatalf("the two functionCalls are one turn: %d parts", n)
	}
	results := contents[2].(map[string]any)
	if results["role"] != "user" {
		t.Fatalf("the results belong to the user: %v", results)
	}
	parts := results["parts"].([]any)
	if len(parts) != 3 {
		t.Fatalf("two results and the message behind them are one turn: %v", parts)
	}
	if parts[0].(map[string]any)["functionResponse"] == nil ||
		parts[1].(map[string]any)["functionResponse"] == nil {
		t.Fatalf("both answers must be in order: %v", parts)
	}
	if parts[2].(map[string]any)["text"] != "thanks" {
		t.Fatalf("the new question came after the answers it waits on: %v", parts[2])
	}
}

func TestGeminiSeparatesThoughtFromAnswer(t *testing.T) {
	stream := `data: {"candidates":[{"content":{"parts":[{"text":"plan","thought":true}]}}]}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"answer"}],"role":"model"},"finishReason":"STOP"}]}` + "\n\n"
	base, _ := geminiSrv(t, stream)
	d := geminiDeltas(t, base, textReq("hi"))
	if len(d) < 2 {
		t.Fatalf("want a thought and an answer: %v", d)
	}
	if d[0].Kind != DeltaReasoning || d[0].Text != "plan" {
		t.Fatalf("a thought part must reach the reasoning track: %v", d[0])
	}
	if d[1].Kind != DeltaText || d[1].Text != "answer" {
		t.Fatalf("the answer belongs to the text track: %v", d[1])
	}
}

func TestGeminiThoughtIsNotEchoedBack(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	st, err := geminiAt(base).Stream(context.Background(), Request{Model: "m", Messages: []Message{
		{Role: "assistant", Text: "answer", Reasoning: "private chain of thought"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	parts := seen.Body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["text"] != "answer" {
		t.Fatalf("thinking has nowhere to travel on the way back: %v", parts)
	}
}

func TestGeminiFunctionCallsArriveWhole(t *testing.T) {
	stream := `data: {"candidates":[{"content":{"parts":[` +
		`{"functionCall":{"name":"edit","args":{"path":"a.go"}}},` +
		`{"functionCall":{"name":"read","args":{"path":"b.go","offset":3}}}` +
		`],"role":"model"},"finishReason":"STOP"}]}` + "\n\n"
	base, _ := geminiSrv(t, stream)
	d := geminiDeltas(t, base, textReq("two calls"))
	var starts, args, ends int
	byIndex := map[int]string{}
	for _, x := range d {
		switch x.Kind {
		case DeltaToolStart:
			starts++
			if x.ToolID == "" {
				t.Fatal("an id is minted here: the tool collector keys its part on it")
			}
		case DeltaToolArgs:
			args++
			byIndex[x.ToolIndex] = x.Args
			if !json.Valid([]byte(x.Args)) {
				t.Fatalf("arguments must be complete JSON, never a fragment: %q", x.Args)
			}
		case DeltaToolEnd:
			ends++
		}
	}
	if starts != 2 || args != 2 || ends != 2 {
		t.Fatalf("want two whole calls, got %d/%d/%d: %v", starts, args, ends, d)
	}
	if byIndex[0] != `{"path":"a.go"}` {
		t.Fatalf("the first call is wrong: %s", byIndex[0])
	}
	if !strings.Contains(byIndex[1], `"offset":3`) {
		t.Fatalf("a number argument must survive: %s", byIndex[1])
	}
}

func TestGeminiCallWithNoArgumentsStillFeedsTheTool(t *testing.T) {
	base, _ := geminiSrv(t, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"list_dir"}}]}}]}`+"\n\n")
	for _, x := range geminiDeltas(t, base, textReq("ls")) {
		if x.Kind == DeltaToolStart && x.ToolName != "list_dir" {
			t.Fatalf("the name is the only thing identifying this call: %v", x)
		}
		if x.Kind == DeltaToolArgs && x.Args != "{}" {
			t.Fatalf("an argument-less call must still be valid JSON: %q", x.Args)
		}
	}
}

func TestGeminiMaxTokensMeansAnInterruptedAnswer(t *testing.T) {
	base, _ := geminiSrv(t, `data: {"candidates":[{"content":{"parts":[{"text":"half a sent"}]},"finishReason":"MAX_TOKENS"}]}`+"\n\n")
	st, err := geminiAt(base).Stream(context.Background(), textReq("go"))
	if err != nil {
		t.Fatal(err)
	}
	drain(t, st)
	f, ok := st.(Finisher)
	if !ok {
		t.Fatal("a stream that knows why it stopped must say so")
	}
	if !Truncated(f.Finish()) {
		t.Fatalf("MAX_TOKENS has to read as a truncation or the turn silently ends: %q", f.Finish())
	}
}

func TestGeminiBlockedPromptSaysWhy(t *testing.T) {
	base, _ := geminiSrv(t, `data: {"promptFeedback":{"blockReason":"SAFETY"},"candidates":[]}`+"\n\n")
	st, err := geminiAt(base).Stream(context.Background(), textReq("no"))
	if err != nil {
		t.Fatal(err)
	}
	drain(t, st)
	if got := st.(Finisher).Finish(); got != "content_filter" {
		t.Fatalf("a refused prompt is not an empty answer: %q", got)
	}
}

func TestGeminiUsageCountsOncePerRequest(t *testing.T) {
	stream := `data: {"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10}}` + "\n\n" +
		`data: {"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":25,"thoughtsTokenCount":5,"cachedContentTokenCount":8}}` + "\n\n"
	base, _ := geminiSrv(t, stream)
	var last *Usage
	for _, x := range geminiDeltas(t, base, textReq("hi")) {
		if x.Kind == DeltaUsage {
			last = x.Usage
		}
	}
	if last == nil {
		t.Fatal("the tokens a request was billed for have to arrive")
	}
	// These counters describe the whole request in every chunk, so the largest
	// reading is the only correct one: summing them would bill 200 input tokens here.
	if last.Input != 100 || last.Output != 30 || last.CacheRead != 8 {
		t.Fatalf("usage should be the largest reading, not the sum: %+v", last)
	}
}

func TestGeminiThinkingBudget(t *testing.T) {
	for _, tc := range []struct {
		reasoning bool
		effort    string
		want      int
		skip      bool
	}{
		{false, "", 0, true},
		{true, "", -1, false},
		{false, "off", 0, false},
		{true, "high", -1, false},
		{true, "low", 1024, false},
	} {
		base, seen := geminiSrv(t, "data: {}\n\n")
		st, err := geminiAt(base).Stream(context.Background(), Request{
			Model: "m", Reasoning: tc.reasoning, ReasoningEffort: tc.effort,
			Messages: []Message{{Role: "user", Text: "hi"}},
		})
		if err != nil {
			t.Fatalf("%v %q: %v", tc.reasoning, tc.effort, err)
		}
		st.Close()
		cfg, _ := seen.Body["generationConfig"].(map[string]any)
		thinking, _ := cfg["thinkingConfig"].(map[string]any)
		if tc.skip {
			if thinking != nil {
				t.Fatalf("an untouched request must not state an opinion about thinking: %v", cfg)
			}
			continue
		}
		if got := thinking["thinkingBudget"]; got != float64(tc.want) {
			t.Fatalf("effort %q should budget %d, got %v", tc.effort, tc.want, got)
		}
	}
}

func TestGeminiDropsSchemaKeywordsTheWireFormatHasNoWordFor(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	st, err := geminiAt(base).Stream(context.Background(), Request{
		Model:    "m",
		Messages: []Message{{Role: "user", Text: "hi"}},
		Tools: []ToolSpec{{Name: "edit", Description: "edit a file", Schema: json.RawMessage(
			`{"type":"OBJECT","$schema":"http://json-schema.org/draft-07/schema#","additionalProperties":false,` +
				`"properties":{"path":{"type":"STRING"},"flags":{"type":"array","items":{"type":"NUMBER"}}}}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	decl := seen.Body["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	params := decl["parameters"].(map[string]any)
	if _, ok := params["$schema"]; ok {
		t.Fatal("an unknown key is a rejected request, not a warning")
	}
	if _, ok := params["additionalProperties"]; ok {
		t.Fatal("additionalProperties is not part of the accepted subset")
	}
	if params["type"] != "object" {
		t.Fatalf("the type must be lower-cased where it appears: %v", params["type"])
	}
	nested := params["properties"].(map[string]any)
	if nested["path"].(map[string]any)["type"] != "string" {
		t.Fatalf("a nested type was missed: %v", nested["path"])
	}
	if nested["flags"].(map[string]any)["items"].(map[string]any)["type"] != "number" {
		t.Fatal("a type inside an array was missed")
	}
}

func TestGeminiToolWithoutAReadableSchemaIsStillDeclared(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	st, err := geminiAt(base).Stream(context.Background(), Request{Model: "m",
		Messages: []Message{{Role: "user", Text: "hi"}},
		Tools:    []ToolSpec{{Name: "whoami", Schema: json.RawMessage(`"not an object"`)}}})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	decl := seen.Body["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	if _, ok := decl["parameters"]; ok {
		t.Fatal("a schema that cannot be read is left out rather than sent as junk")
	}
	if decl["name"] != "whoami" {
		t.Fatalf("the tool itself must survive: %v", decl)
	}
}

func TestGeminiRateLimitDelayInTheBodyIsHonoured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"code":429,"message":"Resource has been exhausted",`+
			`"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"12s"}]}}`)
	}))
	defer srv.Close()
	_, err := geminiAt(srv.URL).Stream(context.Background(), textReq("hi"))
	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("a 429 has to reach the engine as an HTTPError it can retry: %v", err)
	}
	if he.Status != 429 || !he.Retryable() {
		t.Fatalf("status: %d", he.Status)
	}
	// This API puts the wait in the body rather than in a header, so a transport that
	// did not lift it out leaves the engine backing off blind.
	if he.RetryAfter != 12*time.Second {
		t.Fatalf("retryDelay was ignored: %v", he.RetryAfter)
	}
}

func TestGeminiErrorThatIsNotARateLimitStillReachesTheCaller(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"$schema\""}}`)
	}))
	defer srv.Close()
	_, err := geminiAt(srv.URL).Stream(context.Background(), textReq("hi"))
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 400 || he.Retryable() {
		t.Fatalf("a 400 must not look retryable: %v", err)
	}
	if !strings.Contains(he.Body, "$schema") {
		t.Fatalf("the vendor's own words are the only clue to a rejected schema: %s", he.Body)
	}
}

func TestGeminiMissingKeyRefusesBeforeTheWire(t *testing.T) {
	g := NewGemini("gm", config.Provider{}, &http.Client{})
	if _, err := g.Stream(context.Background(), textReq("hi")); err == nil {
		t.Fatal("a provider with no key can answer nothing but a refusal")
	}
}

func TestGeminiWithoutAModelRefusesBeforeTheWire(t *testing.T) {
	base, _ := geminiSrv(t, "data: {}\n\n")
	if _, err := geminiAt(base).Stream(context.Background(), Request{
		Messages: []Message{{Role: "user", Text: "hi"}}}); err == nil {
		t.Fatal("the model id is part of the URL, so there is nowhere to post without it")
	}
}

func TestRegistryBuildsAGeminiProvider(t *testing.T) {
	r, err := NewRegistry(&config.Config{Providers: map[string]config.Provider{
		"gm": {Type: "gemini", APIKey: "k", Models: []config.ModelConfig{
			{ID: "gemini-2.5-pro", Vision: true, Reasoning: true},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p, model, err := r.Resolve("gm/gemini-2.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(*Gemini); !ok {
		t.Fatalf("type gemini should build the native transport, got %T", p)
	}
	if model != "gemini-2.5-pro" {
		t.Fatalf("model: %q", model)
	}
	info, ok := r.Model("gm/gemini-2.5-pro")
	if !ok || info.Context != 1048576 {
		t.Fatalf("the published window of a 1M model must not be guessed small: %+v", info)
	}
}

func TestGeminiImageTravelsAsAnInlinePart(t *testing.T) {
	base, seen := geminiSrv(t, "data: {}\n\n")
	req := imageRequest()
	req.Model = "gemini-2.5-pro"
	st, err := geminiAt(base).Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	parts := seen.Body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("the caption and the picture are two parts: %v", parts)
	}
	inline := parts[1].(map[string]any)["inlineData"].(map[string]any)
	if inline["mimeType"] != "image/png" || inline["data"] != "aGVsbG8=" {
		t.Fatalf("the picture is wrong: %v", inline)
	}
}
