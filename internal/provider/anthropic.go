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

// Anthropic implements the Messages streaming protocol.
type Anthropic struct {
	id      string
	baseURL string
	key     string
	headers map[string]string
	client  *http.Client
}

// NewAnthropic builds an Anthropic provider.
func NewAnthropic(id string, pc config.Provider, client *http.Client) *Anthropic {
	base := strings.TrimRight(pc.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	return &Anthropic{id: id, baseURL: base, key: pc.APIKey, headers: pc.Headers, client: client}
}

func (a *Anthropic) ID() string { return a.id }

type anthBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	Source    *anthSource     `json:"source,omitempty"`
	Cache     *anthCache      `json:"cache_control,omitempty"`
}

// anthCache is a prompt-caching breakpoint: everything up to and including
// the marked block is reused on the next request with the same prefix. A
// multi-step turn re-sends the whole system prompt and tool catalog every
// time, so the two stable spots below cut that prefill cost to a cache read.
type anthCache struct {
	Type string `json:"type"` // "ephemeral"
}

// anthSource is where a picture comes from. Only base64 is used: a URL would make
// the provider fetch it, and these bytes came off the user's own disk.
type anthSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
}

type anthMessage struct {
	Role    string      `json:"role"`
	Content []anthBlock `json:"content"`
}

type anthTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	Cache       *anthCache      `json:"cache_control,omitempty"`
}

func (a *Anthropic) Stream(ctx context.Context, req Request) (Stream, error) {
	if a.key == "" {
		return nil, fmt.Errorf("provider %s has no API key (set apiKey or apiKeyEnv)", a.id)
	}
	msgs := make([]anthMessage, 0, len(req.Messages))
	appendMsg := func(role string, blocks ...anthBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content = append(msgs[n-1].Content, blocks...)
			return
		}
		msgs = append(msgs, anthMessage{Role: role, Content: blocks})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			appendMsg("user", anthBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Text})
		case "assistant":
			if m.Text != "" {
				appendMsg("assistant", anthBlock{Type: "text", Text: m.Text})
			}
			for _, tc := range m.ToolCalls {
				input := tc.Input
				if len(input) == 0 {
					input = json.RawMessage("{}")
				}
				appendMsg("assistant", anthBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: input})
			}
		default:
			if strings.TrimSpace(m.Text) != "" {
				appendMsg("user", anthBlock{Type: "text", Text: m.Text})
			}
			for _, im := range m.Images {
				appendMsg("user", anthBlock{Type: "image", Source: &anthSource{
					Type: "base64", MediaType: im.Mime, Data: im.Base64,
				}})
			}
		}
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}
	body := map[string]any{
		"model":      req.Model,
		"messages":   msgs,
		"max_tokens": maxTokens,
		"stream":     true,
	}
	if req.System != "" {
		// Block form carries the caching breakpoint; a bare string cannot.
		body["system"] = []anthBlock{{
			Type: "text", Text: req.System, Cache: &anthCache{Type: "ephemeral"},
		}}
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.ToolChoice != "" {
		// Anthropic spells tool_choice as an object, not the OpenAI string:
		// "required" is {"type":"any"}, "auto" is {"type":"auto"}.
		switch req.ToolChoice {
		case "required":
			body["tool_choice"] = map[string]any{"type": "any"}
		case "auto":
			body["tool_choice"] = map[string]any{"type": "auto"}
		default:
			body["tool_choice"] = req.ToolChoice
		}
	}
	if req.Reasoning && req.ReasoningEffort != "off" {
		// The budget is the time-to-first-word knob: every thinking token
		// is generated before anything visible arrives. The graded efforts
		// map onto concrete budgets; "" keeps the previous middle-of-the-
		// road default.
		budget := 4096
		switch req.ReasoningEffort {
		case "minimal", "low":
			budget = 1024
		case "medium":
			budget = 4096
		case "high":
			budget = 8192
		}
		if maxTokens-1024 < budget {
			budget = maxTokens - 1024
		}
		if budget >= 1024 {
			body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
			// Anthropic rejects any temperature other than 1 while thinking is on.
			delete(body, "temperature")
		}
	}
	if len(req.Tools) > 0 {
		tools := make([]anthTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, anthTool{Name: t.Name, Description: t.Description, InputSchema: t.Schema})
		}
		// One breakpoint at the end of the catalog caches system + tools
		// together — the part of the request that never changes mid-turn.
		tools[len(tools)-1].Cache = &anthCache{Type: "ephemeral"}
		body["tools"] = tools
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/v1/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("content-type", "application/json")
	hreq.Header.Set("x-api-key", a.key)
	hreq.Header.Set("anthropic-version", "2023-06-01")
	for k, v := range a.headers {
		hreq.Header.Set(k, v)
	}
	resp, err := a.client.Do(hreq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readError(resp)
	}
	return &anthStream{body: resp.Body, lr: newLineReader(resp.Body), tools: map[int]bool{}}, nil
}

type anthStream struct {
	body  io.ReadCloser
	lr    *lineReader
	queue []Delta
	done  bool
	usage Usage
	tools map[int]bool
	// finish is the stop_reason from the last message_delta. "max_tokens" means
	// the reply hit the output cap mid-sentence, not that the answer was finished.
	finish string
}

// Finish reports the provider's stop reason ("" when the stream never gave one).
func (s *anthStream) Finish() string { return s.finish }

type anthEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage struct {
			InputTokens              int `json:"input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *anthStream) Recv() (Delta, error) {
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

func (s *anthStream) readEvent() error {
	var event string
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
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if len(data) == 0 {
		return nil
	}
	var ev anthEvent
	if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &ev); err != nil {
		return nil
	}
	if ev.Type == "" {
		ev.Type = event
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			s.usage.Input = ev.Message.Usage.InputTokens
			s.usage.CacheRead = ev.Message.Usage.CacheReadInputTokens
			s.usage.CacheWrite = ev.Message.Usage.CacheCreationInputTokens
		}
	case "content_block_start":
		if ev.ContentBlock != nil {
			switch ev.ContentBlock.Type {
			case "tool_use":
				s.tools[ev.Index] = true
				s.queue = append(s.queue, Delta{
					Kind: DeltaToolStart, ToolIndex: ev.Index,
					ToolID: ev.ContentBlock.ID, ToolName: ev.ContentBlock.Name,
				})
			}
		}
	case "content_block_delta":
		if ev.Delta != nil {
			switch ev.Delta.Type {
			case "text_delta":
				s.queue = append(s.queue, Delta{Kind: DeltaText, Text: ev.Delta.Text})
			case "thinking_delta":
				s.queue = append(s.queue, Delta{Kind: DeltaReasoning, Text: ev.Delta.Thinking})
			case "input_json_delta":
				if ev.Delta.PartialJSON != "" {
					s.queue = append(s.queue, Delta{Kind: DeltaToolArgs, ToolIndex: ev.Index, Args: ev.Delta.PartialJSON})
				}
			}
		}
	case "content_block_stop":
		if s.tools[ev.Index] {
			delete(s.tools, ev.Index)
			s.queue = append(s.queue, Delta{Kind: DeltaToolEnd, ToolIndex: ev.Index})
		}
	case "message_delta":
		if ev.Delta != nil && ev.Delta.StopReason != "" {
			s.finish = ev.Delta.StopReason
		}
		if ev.Usage != nil {
			s.usage.Output = ev.Usage.OutputTokens
		}
	case "message_stop":
		s.queue = append(s.queue, Delta{Kind: DeltaUsage, Usage: &s.usage})
		s.queue = append(s.queue, Delta{Kind: DeltaDone})
		s.done = true
	case "error":
		if ev.Error != nil {
			return fmt.Errorf("provider error: %s", ev.Error.Message)
		}
	}
	return nil
}

func (s *anthStream) Close() error { return s.body.Close() }
