// Package client is a small Go client for the copher HTTP API.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/provider"
	"copher/internal/skills"
)

// Client talks to a copher server.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// APIError is a non-2xx response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("copher api %d: %s", e.Status, e.Message)
}

// New constructs a client. An empty baseURL defaults to localhost.
func New(baseURL, token string) *Client {
	if baseURL == "" {
		baseURL = "http://127.0.0.1:4096"
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		HTTP:    &http.Client{},
	}
}

// CreateSessionInput is the body of POST /api/sessions.
type CreateSessionInput struct {
	Agent    string `json:"agent,omitempty"`
	Model    string `json:"model,omitempty"`
	Title    string `json:"title,omitempty"`
	Location string `json:"location,omitempty"`
}

// SessionList is a page of sessions.
type SessionList struct {
	Sessions []core.Session `json:"sessions"`
	Next     string         `json:"next"`
}

// ForkInput selects the history to copy into a new session.
type ForkInput struct {
	MessageID string `json:"messageID,omitempty"`
	Title     string `json:"title,omitempty"`
}

// ToolInfo describes one tool.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Mutating    bool            `json:"mutating"`
	Schema      json.RawMessage `json:"schema"`
}

// CreateSession creates a session.
func (c *Client) CreateSession(ctx context.Context, in CreateSessionInput) (core.Session, error) {
	var out core.Session
	err := c.do(ctx, http.MethodPost, "/api/sessions", in, &out)
	return out, err
}

// ListSessions lists sessions for a project.
func (c *Client) ListSessions(ctx context.Context, projectID string, limit int) (SessionList, error) {
	q := url.Values{}
	if projectID != "" {
		q.Set("projectID", projectID)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	var out SessionList
	err := c.do(ctx, http.MethodGet, "/api/sessions?"+q.Encode(), nil, &out)
	return out, err
}

// GetSession fetches one session.
func (c *Client) GetSession(ctx context.Context, id string) (core.Session, error) {
	var out core.Session
	err := c.do(ctx, http.MethodGet, "/api/sessions/"+url.PathEscape(id), nil, &out)
	return out, err
}

// DeleteSession removes a session.
func (c *Client) DeleteSession(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/sessions/"+url.PathEscape(id), nil, nil)
}

// UpdateSession patches title, agent or model.
func (c *Client) UpdateSession(ctx context.Context, id string, patch map[string]any) (core.Session, error) {
	var out core.Session
	err := c.do(ctx, http.MethodPatch, "/api/sessions/"+url.PathEscape(id), patch, &out)
	return out, err
}

// Prompt queues a prompt and returns its id.
func (c *Client) Prompt(ctx context.Context, id string, p core.Prompt) (string, error) {
	var out struct {
		PromptID string `json:"promptID"`
	}
	err := c.do(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(id)+"/prompt", p, &out)
	return out.PromptID, err
}

// Fork creates a new session from another session's history.
func (c *Client) Fork(ctx context.Context, id string, in ForkInput) (core.Session, error) {
	var out core.Session
	err := c.do(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(id)+"/fork", in, &out)
	return out, err
}

// Move changes a session's working directory.
func (c *Client) Move(ctx context.Context, id, location string) (core.Session, error) {
	var out core.Session
	err := c.do(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(id)+"/move",
		map[string]any{"location": location}, &out)
	return out, err
}

// Inbox lists prompts waiting behind the current turn.
func (c *Client) Inbox(ctx context.Context, id string) ([]core.Prompt, error) {
	var out struct {
		Prompts []core.Prompt `json:"prompts"`
	}
	err := c.do(ctx, http.MethodGet, "/api/sessions/"+url.PathEscape(id)+"/inbox", nil, &out)
	return out.Prompts, err
}

// CancelQueued removes a prompt from the inbox.
func (c *Client) CancelQueued(ctx context.Context, id, promptID string) error {
	return c.do(ctx, http.MethodDelete,
		"/api/sessions/"+url.PathEscape(id)+"/inbox/"+url.PathEscape(promptID), nil, nil)
}

// Interrupt cancels the current turn.
func (c *Client) Interrupt(ctx context.Context, id string) (bool, error) {
	var out struct {
		Interrupted bool `json:"interrupted"`
	}
	err := c.do(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(id)+"/interrupt", nil, &out)
	return out.Interrupted, err
}

// Compact starts compaction.
func (c *Client) Compact(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(id)+"/compact", nil, nil)
}

// UndoResult reports the group a revert applied.
type UndoResult struct {
	Turn  int64    `json:"turn"`
	Label string   `json:"label"`
	Files []string `json:"files"`
}

// Undo rolls back the files the last journaled turn changed. force overwrites
// files that were edited outside the journal.
func (c *Client) Undo(ctx context.Context, id string, force bool) (UndoResult, error) {
	return c.revert(ctx, id, "undo", force)
}

// Redo re-applies a group that Undo rolled back.
func (c *Client) Redo(ctx context.Context, id string, force bool) (UndoResult, error) {
	return c.revert(ctx, id, "redo", force)
}

func (c *Client) revert(ctx context.Context, id, verb string, force bool) (UndoResult, error) {
	var out UndoResult
	err := c.do(ctx, http.MethodPost,
		"/api/sessions/"+url.PathEscape(id)+"/"+verb, map[string]any{"force": force}, &out)
	return out, err
}

// Messages fetches all messages.
func (c *Client) Messages(ctx context.Context, id string) ([]core.Message, error) {
	var out struct {
		Messages []core.Message `json:"messages"`
	}
	err := c.do(ctx, http.MethodGet, "/api/sessions/"+url.PathEscape(id)+"/messages", nil, &out)
	return out.Messages, err
}

// Wait waits for the session to become idle.
func (c *Client) Wait(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/sessions/"+url.PathEscape(id)+"/wait", nil, nil)
}

// ReplyPermission resolves a permission request.
func (c *Client) ReplyPermission(ctx context.Context, id, requestID string, decision core.Decision) error {
	return c.do(ctx, http.MethodPost,
		"/api/sessions/"+url.PathEscape(id)+"/permissions/"+url.PathEscape(requestID),
		map[string]any{"decision": string(decision)}, nil)
}

// ReplyForm answers a form.
func (c *Client) ReplyForm(ctx context.Context, id, formID string, answers map[string]any) error {
	return c.do(ctx, http.MethodPost,
		"/api/sessions/"+url.PathEscape(id)+"/forms/"+url.PathEscape(formID),
		map[string]any{"answers": answers}, nil)
}

// Models lists models.
func (c *Client) Models(ctx context.Context) ([]provider.ModelInfo, error) {
	var out struct {
		Models []provider.ModelInfo `json:"models"`
	}
	err := c.do(ctx, http.MethodGet, "/api/models", nil, &out)
	return out.Models, err
}

// Agents lists agent configurations.
func (c *Client) Agents(ctx context.Context) (map[string]config.Agent, string, error) {
	var out struct {
		Agents  map[string]config.Agent `json:"agents"`
		Default string                  `json:"default"`
	}
	err := c.do(ctx, http.MethodGet, "/api/agents", nil, &out)
	return out.Agents, out.Default, err
}

// Tools lists tools.
func (c *Client) Tools(ctx context.Context) ([]ToolInfo, error) {
	var out struct {
		Tools []ToolInfo `json:"tools"`
	}
	err := c.do(ctx, http.MethodGet, "/api/tools", nil, &out)
	return out.Tools, err
}

// Skills lists skills.
func (c *Client) Skills(ctx context.Context) ([]skills.Skill, error) {
	var out struct {
		Skills []skills.Skill `json:"skills"`
	}
	err := c.do(ctx, http.MethodGet, "/api/skills", nil, &out)
	return out.Skills, err
}

// Health checks the server.
func (c *Client) Health(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/healthz", nil, &out)
	return out, err
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(data))
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &APIError{Status: resp.StatusCode, Message: msg}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}

// EventStream is a live session event feed.
type EventStream struct {
	resp   *http.Response
	scan   *bufio.Scanner
	cancel context.CancelFunc
	last   uint64
	data   []string
}

// Stream opens the session event feed. after=0 replays the in-memory window.
func (c *Client) Stream(ctx context.Context, id string, after uint64) (*EventStream, error) {
	ctx, cancel := context.WithCancel(ctx)
	// Send after explicitly: 0 replays the retained window, while callers
	// that want a live tail pass the last sequence they have already seen.
	q := fmt.Sprintf("?after=%d", after)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.BaseURL+"/api/sessions/"+url.PathEscape(id)+"/event"+q, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		return nil, &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(data))}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	return &EventStream{resp: resp, scan: sc, cancel: cancel}, nil
}

// Recv returns the next event.
func (es *EventStream) Recv() (core.Event, error) {
	for es.scan.Scan() {
		line := es.scan.Text()
		if line == "" {
			if len(es.data) == 0 {
				continue
			}
			raw := strings.Join(es.data, "\n")
			es.data = es.data[:0]
			var ev core.Event
			if err := json.Unmarshal([]byte(raw), &ev); err != nil {
				continue
			}
			es.last = ev.Seq
			return ev, nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			es.data = append(es.data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := es.scan.Err(); err != nil {
		return core.Event{}, err
	}
	return core.Event{}, io.EOF
}

// LastSeq is the sequence of the last delivered event.
func (es *EventStream) LastSeq() uint64 { return es.last }

// Close stops the stream.
func (es *EventStream) Close() error {
	es.cancel()
	return es.resp.Body.Close()
}
