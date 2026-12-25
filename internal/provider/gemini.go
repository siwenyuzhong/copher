package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"copher/internal/config"
)

// Gemini implements Google's Generative Language API, which shares neither the
// message shape nor the auth header of the two protocols above: the role of an
// assistant turn is "model", a tool result travels back inside a "user" turn as a
// functionResponse, the key goes in x-goog-api-key, and the model id is part of the
// URL rather than of the body.
type Gemini struct {
	id      string
	baseURL string
	key     string
	headers map[string]string
	client  *http.Client
}

// NewGemini builds a Gemini provider. The API version belongs to the path here, so a
// base URL that already names one is used exactly as it was written.
func NewGemini(id string, pc config.Provider, client *http.Client) *Gemini {
	base := strings.TrimRight(pc.BaseURL, "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	// v1alpha is accepted too: gateways for brand-new models publish there first, and
	// a base URL that says which version it speaks should not be second-guessed.
	if !strings.HasSuffix(base, "/v1") && !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1alpha") {
		base += "/v1beta"
	}
	return &Gemini{id: id, baseURL: base, key: pc.APIKey, headers: pc.Headers, client: client}
}

func (g *Gemini) ID() string { return g.id }

type gemInline struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type gemFunctionCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type gemFunctionResponse struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type gemPart struct {
	Text             string               `json:"text,omitempty"`
	Thought          bool                 `json:"thought,omitempty"`
	InlineData       *gemInline           `json:"inlineData,omitempty"`
	FunctionCall     *gemFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *gemFunctionResponse `json:"functionResponse,omitempty"`
}

type gemContent struct {
	Role  string    `json:"role"`
	Parts []gemPart `json:"parts"`
}

type gemThinkingConfig struct {
	ThinkingBudget int `json:"thinkingBudget"`
}

type gemGenerationConfig struct {
	MaxOutputTokens int                `json:"maxOutputTokens,omitempty"`
	Temperature     *float64           `json:"temperature,omitempty"`
	ThinkingConfig  *gemThinkingConfig `json:"thinkingConfig,omitempty"`
}

type gemDeclaration struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type gemRequest struct {
	Contents          []gemContent         `json:"contents"`
	SystemInstruction *gemContent          `json:"systemInstruction,omitempty"`
	Tools             []map[string]any     `json:"tools,omitempty"`
	ToolConfig        map[string]any       `json:"toolConfig,omitempty"`
	GenerationConfig  *gemGenerationConfig `json:"generationConfig,omitempty"`
}

// endpoint is the URL for one inference call. The model id is a path segment, so a
// tuned model named "models/x" keeps its slash — which the API reads as part of the
// resource name — while anything else that needs escaping is escaped.
func (g *Gemini) endpoint(model string) string {
	seg := strings.ReplaceAll(url.PathEscape(model), "%2F", "/")
	if !strings.Contains(seg, "/") {
		seg = "models/" + seg
	}
	return g.baseURL + "/" + seg + ":streamGenerateContent?alt=sse"
}

// contents is the conversation as Gemini wants it. The normalized message list does
// not give two things for free: every functionResponse of one tool round has to
// arrive inside a single "user" turn while the engine stores one message per call,
// and the two roles are expected to alternate. Both fall out of folding any two
// neighbouring turns that belong to the same side.
func (g *Gemini) contents(msgs []Message) []gemContent {
	var out []gemContent
	add := func(c gemContent) {
		if len(c.Parts) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == c.Role {
			out[n-1].Parts = append(out[n-1].Parts, c.Parts...)
			return
		}
		out = append(out, c)
	}
	for _, m := range msgs {
		if m.Role == "tool" {
			name := m.ToolName
			if name == "" {
				// A result nobody named is still a result the model asked for, and an
				// empty name is what gets a response rejected as not matching a call.
				name = "tool"
			}
			add(gemContent{Role: "user", Parts: []gemPart{{FunctionResponse: &gemFunctionResponse{
				Name:     name,
				Response: map[string]any{"content": m.Text},
			}}}})
			continue
		}
		c := gemContent{Role: "user"}
		switch m.Role {
		case "assistant":
			c.Role = "model"
			// The thinking of an earlier turn is deliberately not echoed back: this
			// API has no way to carry a thought the client claims, so sending one
			// reads as a forged part rather than as context.
			if m.Text != "" {
				c.Parts = append(c.Parts, gemPart{Text: m.Text})
			}
			for _, tc := range m.ToolCalls {
				c.Parts = append(c.Parts, gemPart{FunctionCall: gemCall(tc)})
			}
		default:
			if m.Text != "" || len(m.Images) == 0 {
				c.Parts = append(c.Parts, gemPart{Text: m.Text})
			}
			for _, im := range m.Images {
				c.Parts = append(c.Parts, gemPart{InlineData: &gemInline{MimeType: im.Mime, Data: im.Base64}})
			}
		}
		add(c)
	}
	return out
}

// gemCall turns a recorded tool call into a functionCall part. Arguments that do not
// parse travel as no arguments at all: a rejected request would lose the whole turn,
// while an empty call is at least visible to the reader of the transcript.
func gemCall(tc ToolCall) *gemFunctionCall {
	call := &gemFunctionCall{Name: tc.Name}
	var args map[string]any
	if len(tc.Input) > 0 && json.Unmarshal(tc.Input, &args) == nil {
		call.Args = args
	}
	return call
}

// gemParameters is the OpenAPI subset the API accepts. The keywords a local schema
// carries but the wire format has no word for are dropped, because an unknown key is
// a 400 for the whole request rather than a note about one tool.
func gemParameters(schema json.RawMessage) json.RawMessage {
	if len(schema) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(schema, &obj); err != nil {
		return nil
	}
	for _, drop := range []string{"$schema", "$defs", "definitions", "additionalProperties", "uniqueItems"} {
		delete(obj, drop)
	}
	lowerType(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	return out
}

// lowerType rewrites "type": "STRING" to the lower case the schema dialect expects,
// at every depth a tool schema can nest.
func lowerType(v any) {
	switch t := v.(type) {
	case map[string]any:
		if s, ok := t["type"].(string); ok {
			t["type"] = strings.ToLower(s)
		}
		for _, child := range t {
			lowerType(child)
		}
	case []any:
		for _, child := range t {
			lowerType(child)
		}
	}
}

// thinkingBudget is what the graded effort becomes. -1 is the API's own "let the
// model decide", so the two ends of the scale are a hard refusal and no opinion.
func thinkingBudget(effort string) int {
	switch effort {
	case "off":
		return 0
	case "minimal":
		return 128
	case "low":
		return 1024
	case "medium":
		return 4096
	case "high":
		return -1
	default:
		return -1
	}
}

func (g *Gemini) Stream(ctx context.Context, req Request) (Stream, error) {
	if g.key == "" {
		return nil, fmt.Errorf("provider %s has no API key (set apiKey or apiKeyEnv)", g.id)
	}
	if req.Model == "" {
		return nil, fmt.Errorf("provider %s was asked to stream without a model id", g.id)
	}
	body := gemRequest{Contents: g.contents(req.Messages)}
	if req.System != "" {
		body.SystemInstruction = &gemContent{Role: "user", Parts: []gemPart{{Text: req.System}}}
	}
	if len(req.Tools) > 0 {
		decls := make([]gemDeclaration, 0, len(req.Tools))
		for _, t := range req.Tools {
			decls = append(decls, gemDeclaration{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  gemParameters(t.Schema),
			})
		}
		body.Tools = []map[string]any{{"functionDeclarations": decls}}
	}
	// ToolChoice pins the reply to a tool call. Gemini spells that as a mode on
	// toolConfig rather than an OpenAI string; it is only meaningful when the
	// request actually advertises a tool to call.
	if req.ToolChoice != "" && len(req.Tools) > 0 {
		mode := "AUTO"
		if req.ToolChoice == "required" {
			mode = "ANY"
		}
		body.ToolConfig = map[string]any{"functionCallingConfig": map[string]any{"mode": mode}}
	}
	var cfg gemGenerationConfig
	if req.MaxTokens > 0 {
		cfg.MaxOutputTokens = req.MaxTokens
	}
	if req.Temperature != nil {
		cfg.Temperature = req.Temperature
	}
	if req.Reasoning || req.ReasoningEffort != "" {
		cfg.ThinkingConfig = &gemThinkingConfig{ThinkingBudget: thinkingBudget(req.ReasoningEffort)}
	}
	if cfg.MaxOutputTokens != 0 || cfg.Temperature != nil || cfg.ThinkingConfig != nil {
		body.GenerationConfig = &cfg
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint(req.Model), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("x-goog-api-key", g.key)
	for k, v := range g.headers {
		hreq.Header.Set(k, v)
	}
	resp, err := g.client.Do(hreq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, gemError(resp)
	}
	return &gemStream{body: resp.Body, lr: newLineReader(resp.Body)}, nil
}

// gemError is readError with one addition: this API reports how long to wait inside
// the JSON body rather than in a Retry-After header, and the engine's backoff can
// only use it if it is lifted out here.
func gemError(resp *http.Response) error {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	retry := parseRetryAfter(resp.Header.Get("Retry-After"))
	if retry == 0 {
		retry = gemRetryDelay(body)
	}
	return &HTTPError{Status: resp.StatusCode, Body: string(body), RetryAfter: retry}
}

type gemErr struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Details []struct {
			RetryDelay string `json:"retryDelay"`
		} `json:"details"`
	} `json:"error"`
}

func gemRetryDelay(body []byte) time.Duration {
	var e gemErr
	if json.Unmarshal(body, &e) != nil {
		return 0
	}
	for _, d := range e.Error.Details {
		if d.RetryDelay == "" {
			continue
		}
		// A protobuf duration is JSON as "12s", which time can already read.
		if wait, err := time.ParseDuration(d.RetryDelay); err == nil && wait > 0 {
			return wait
		}
	}
	return 0
}

type gemChunk struct {
	Candidates []struct {
		Content struct {
			Parts []gemPart `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		CachedContentTokenCount int `json:"cachedContentTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type gemStream struct {
	body   io.ReadCloser
	lr     *lineReader
	queue  []Delta
	done   bool
	toolAt int
	usage  Usage
	// finish is the API's finishReason in the vocabulary the engine already speaks,
	// so a reply cut off by maxOutputTokens is recognised as a half sentence.
	finish string
}

// Finish reports the provider's stop reason ("" when the stream never gave one).
func (s *gemStream) Finish() string { return s.finish }

func (s *gemStream) Recv() (Delta, error) {
	for len(s.queue) == 0 {
		if s.done {
			return Delta{}, io.EOF
		}
		if err := s.readEvent(); err != nil {
			if err == io.EOF {
				// The stream simply ends: there is no [DONE] sentinel here. Whatever
				// the model was counted for is handed over before the reader is told
				// there is nothing more.
				s.done = true
				s.queue = append(s.queue, Delta{Kind: DeltaUsage, Usage: &s.usage})
				continue
			}
			return Delta{}, err
		}
	}
	d := s.queue[0]
	s.queue = s.queue[1:]
	return d, nil
}

func (s *gemStream) readEvent() error {
	var data []string
	for {
		line, err := s.lr.readLine()
		if err != nil {
			if err == io.EOF && len(data) > 0 {
				break
			}
			return err
		}
		if line == "" {
			if len(data) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	var ch gemChunk
	if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &ch); err != nil {
		return nil // ignore a keep-alive that is not a response
	}
	if ch.Error != nil && ch.Error.Message != "" {
		return fmt.Errorf("provider error: %s", ch.Error.Message)
	}
	if u := ch.UsageMetadata; u != nil {
		// These counters are of the whole request, repeated as the stream grows, so
		// the largest reading is the true one. Summing them the way an OpenAI stream
		// is summed would report a request as its own length times its chunk count.
		s.usage.Input = max(s.usage.Input, u.PromptTokenCount)
		s.usage.Output = max(s.usage.Output, u.CandidatesTokenCount+u.ThoughtsTokenCount)
		s.usage.CacheRead = max(s.usage.CacheRead, u.CachedContentTokenCount)
		// cachedContentTokenCount is a slice of promptTokenCount, not an addition
		// to it — the same semantics an OpenAI stream reports.
		s.usage.CacheInInput = true
	}
	for _, c := range ch.Candidates {
		for _, p := range c.Content.Parts {
			switch {
			case p.Thought:
				if p.Text != "" {
					s.queue = append(s.queue, Delta{Kind: DeltaReasoning, Text: p.Text})
				}
			case p.FunctionCall != nil:
				s.emitCall(p.FunctionCall)
			case p.Text != "":
				s.queue = append(s.queue, Delta{Kind: DeltaText, Text: p.Text})
			}
		}
		if c.FinishReason != "" {
			s.finish = gemFinish(c.FinishReason)
		}
	}
	// A prompt that was refused never reaches a candidate, so the only fact the
	// stream carries is why. Without this it would read as an empty answer.
	if len(ch.Candidates) == 0 && ch.PromptFeedback != nil && ch.PromptFeedback.BlockReason != "" {
		s.finish = gemFinish(ch.PromptFeedback.BlockReason)
	}
	return nil
}

// emitCall turns one whole functionCall into the three deltas the tool collector
// expects. The API hands over the arguments complete instead of in pieces, and gives
// no id, so the index is counted here and the id is minted in the shape the engine
// already falls back to.
func (s *gemStream) emitCall(call *gemFunctionCall) {
	idx := s.toolAt
	s.toolAt++
	// A call with no arguments arrives as an absent object, which marshals to "null"
	// — and a tool fed "null" is a tool fed a document that is not its input.
	var args []byte
	if call.Args != nil {
		args, _ = json.Marshal(call.Args)
	}
	if len(args) == 0 || !json.Valid(args) || string(args) == "null" {
		args = []byte("{}")
	}
	s.queue = append(s.queue,
		Delta{Kind: DeltaToolStart, ToolIndex: idx, ToolID: "call_" + strconv.Itoa(idx+1), ToolName: call.Name},
		Delta{Kind: DeltaToolArgs, ToolIndex: idx, Args: string(args)},
		Delta{Kind: DeltaToolEnd, ToolIndex: idx},
	)
}

// gemFinish maps the API's reasons onto the words the engine branches on. An
// unrecognised one travels through lower-cased rather than being turned into "stop",
// because a reason nobody heard of is not evidence that the answer was finished.
func gemFinish(reason string) string {
	switch strings.ToUpper(reason) {
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII", "MODEL_STACKING":
		return "content_filter"
	case "STOP", "END_OF_SEQUENCE", "NO_FINISH_REASON", "OTHER":
		return "stop"
	case "TOOL_CALLS":
		return "tool_calls"
	default:
		return strings.ToLower(reason)
	}
}

func (s *gemStream) Close() error { return s.body.Close() }
