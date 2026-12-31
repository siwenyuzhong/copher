package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"copher/internal/config"
)

// OpenAI implements the Chat Completions protocol (also used by most
// OpenAI-compatible gateways).
type OpenAI struct {
	id             string
	baseURL        string
	key            string
	headers        map[string]string
	maxTokensField string
	streamUsage    bool
	client         *http.Client
}

// isDeepSeekRef reports whether a model ref names a DeepSeek model. Their
// compatible layer does not document enable_thinking, and gateways in front of
// it vary between ignoring the key and rejecting the whole request.
func isDeepSeekRef(model string) bool {
	return strings.Contains(strings.ToLower(model), "deepseek")
}

// NewOpenAI builds an OpenAI-compatible provider.
func NewOpenAI(id string, pc config.Provider, client *http.Client) *OpenAI {
	base := strings.TrimRight(pc.BaseURL, "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	if !strings.HasSuffix(base, "/v1") && strings.Contains(base, "api.openai.com") {
		base += "/v1"
	}
	field := pc.MaxTokensField
	if field == "" {
		field = "max_tokens"
	}
	streamUsage := true
	if pc.StreamUsage != nil {
		streamUsage = *pc.StreamUsage
	}
	return &OpenAI{
		id: id, baseURL: base, key: pc.APIKey, headers: pc.Headers,
		maxTokensField: field, streamUsage: streamUsage, client: client,
	}
}

func (o *OpenAI) ID() string { return o.id }

type oaFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaToolCall struct {
	ID       string     `json:"id,omitempty"`
	Type     string     `json:"type,omitempty"`
	Function oaFunction `json:"function"`
}

type oaDeltaToolCall struct {
	Index    int        `json:"index"`
	ID       string     `json:"id,omitempty"`
	Type     string     `json:"type,omitempty"`
	Function oaFunction `json:"function"`
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    any          `json:"content,omitempty"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func (o *OpenAI) Stream(ctx context.Context, req Request) (Stream, error) {
	if o.key == "" {
		return nil, fmt.Errorf("provider %s has no API key (set apiKey or apiKeyEnv)", o.id)
	}
	msgs := make([]oaMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, oaMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			msgs = append(msgs, oaMessage{Role: "tool", Content: m.Text, ToolCallID: m.ToolCallID})
		case "assistant":
			om := oaMessage{Role: "assistant"}
			if m.Text != "" {
				om.Content = m.Text
			}
			for _, c := range m.ToolCalls {
				args := string(c.Input)
				if args == "" {
					args = "{}"
				}
				om.ToolCalls = append(om.ToolCalls, oaToolCall{
					ID: c.ID, Type: "function",
					Function: oaFunction{Name: c.Name, Arguments: args},
				})
			}
			msgs = append(msgs, om)
		default:
			msgs = append(msgs, oaMessage{Role: "user", Content: m.userContent()})
		}
	}

	body := map[string]any{
		"model":    req.Model,
		"messages": msgs,
		"stream":   true,
	}
	if req.MaxTokens > 0 {
		body[o.maxTokensField] = req.MaxTokens
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.ToolChoice != "" {
		body["tool_choice"] = req.ToolChoice
	}
	if req.Reasoning || req.ReasoningEffort != "" {
		switch req.ReasoningEffort {
		case "off":
			// Thinking is what the user waits behind before the first word:
			// "off" reaches DashScope-style endpoints, where enable_thinking
			// is the binary switch. reasoning_effort is deliberately not
			// sent: strict gateways reject values they do not know, and the
			// binary switch already does the job here.
			//
			// DeepSeek's compatible layer does not use enable_thinking, and a
			// gateway in front of it may answer the key with a 400. The fold
			// treats that refusal as fatal, so the switch is omitted for
			// DeepSeek refs; a model that keeps thinking still reaches the
			// summary through the reasoning-channel fallback.
			if !isDeepSeekRef(req.Model) {
				body["enable_thinking"] = false
			}
		default:
			// Opt-in thinking toggle for DashScope-style compatible
			// endpoints (qwen3 family); requires streaming, which we
			// always use.
			if req.Reasoning {
				body["enable_thinking"] = true
			}
			switch req.ReasoningEffort {
			case "minimal", "low", "medium", "high":
				body["reasoning_effort"] = req.ReasoningEffort
			}
		}
	}
	if len(req.Tools) > 0 {
		tools := make([]oaTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			var tool oaTool
			tool.Type = "function"
			tool.Function.Name = t.Name
			tool.Function.Description = t.Description
			tool.Function.Parameters = t.Schema
			tools = append(tools, tool)
		}
		body["tools"] = tools
	}
	if o.streamUsage {
		body["stream_options"] = map[string]any{"include_usage": true}
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Authorization", "Bearer "+o.key)
	for k, v := range o.headers {
		hreq.Header.Set(k, v)
	}
	resp, err := o.client.Do(hreq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readError(resp)
	}
	return &oaStream{body: resp.Body, lr: newLineReader(resp.Body), started: map[int]bool{}}, nil
}

type oaStream struct {
	body    io.ReadCloser
	lr      *lineReader
	queue   []Delta
	started map[int]bool
	done    bool
	usage   Usage
	hasUse  bool
	// finish is the last finish_reason the gateway reported. The engine reads it
	// after the stream closes: "length" means the reply was cut off by the output
	// cap, which is a pause in the middle of a sentence, not an answer.
	finish string
}

// Finish reports the provider's stop reason ("" when the stream never gave one).
func (s *oaStream) Finish() string { return s.finish }

type oaChunk struct {
	Choices []struct {
		Delta struct {
			Content          string            `json:"content"`
			ReasoningContent string            `json:"reasoning_content"`
			Reasoning        string            `json:"reasoning"`
			ToolCalls        []oaDeltaToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func (s *oaStream) Recv() (Delta, error) {
	for len(s.queue) == 0 {
		if s.done {
			return Delta{}, io.EOF
		}
		if err := s.readEvent(); err != nil {
			if err == io.EOF {
				s.done = true
				continue
			}
			return Delta{}, err
		}
	}
	d := s.queue[0]
	s.queue = s.queue[1:]
	return d, nil
}

func (s *oaStream) readEvent() error {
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
	payload := strings.Join(data, "\n")
	if payload == "[DONE]" {
		if s.hasUse {
			s.queue = append(s.queue, Delta{Kind: DeltaUsage, Usage: &s.usage})
		}
		s.queue = append(s.queue, Delta{Kind: DeltaDone})
		s.done = true
		return nil
	}
	var ch oaChunk
	if err := json.Unmarshal([]byte(payload), &ch); err != nil {
		return nil // ignore malformed keep-alives
	}
	if ch.Error != nil {
		return fmt.Errorf("provider error: %s", ch.Error.Message)
	}
	if ch.Usage != nil {
		s.usage.Input += ch.Usage.PromptTokens
		s.usage.Output += ch.Usage.CompletionTokens
		// Prompt tokens are reported with the cached prefix already inside them.
		s.usage.CacheInInput = true
		if ch.Usage.PromptTokensDetails != nil {
			s.usage.CacheRead += ch.Usage.PromptTokensDetails.CachedTokens
		}
		s.hasUse = true
	}
	for _, c := range ch.Choices {
		if c.FinishReason != "" {
			s.finish = c.FinishReason
		}
		if c.Delta.ReasoningContent != "" {
			s.queue = append(s.queue, Delta{Kind: DeltaReasoning, Text: c.Delta.ReasoningContent})
		} else if c.Delta.Reasoning != "" {
			s.queue = append(s.queue, Delta{Kind: DeltaReasoning, Text: c.Delta.Reasoning})
		}
		if c.Delta.Content != "" {
			s.queue = append(s.queue, Delta{Kind: DeltaText, Text: c.Delta.Content})
		}
		for _, tc := range c.Delta.ToolCalls {
			if !s.started[tc.Index] && (tc.ID != "" || tc.Function.Name != "") {
				s.started[tc.Index] = true
				s.queue = append(s.queue, Delta{Kind: DeltaToolStart, ToolIndex: tc.Index, ToolID: tc.ID, ToolName: tc.Function.Name})
			}
			if tc.Function.Arguments != "" {
				s.queue = append(s.queue, Delta{Kind: DeltaToolArgs, ToolIndex: tc.Index, Args: tc.Function.Arguments})
			}
		}
	}
	return nil
}

func (s *oaStream) Close() error { return s.body.Close() }
