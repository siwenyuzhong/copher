package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// ResourceInfo is one entry of a server's resource list.
type ResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// PromptInfo is one entry of a server's prompt list.
type PromptInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
}

// Resources lists what a server exposes as readable resources. A server that does
// not implement the feature answers with method-not-found, which the aggregate
// helpers below read as "none" rather than as a failure.
func (s *Server) Resources(ctx context.Context) ([]ResourceInfo, error) {
	var res struct {
		Resources []ResourceInfo `json:"resources"`
	}
	if err := s.client.Call(ctx, "resources/list", map[string]any{}, &res); err != nil {
		return nil, fmt.Errorf("resources/list: %w", err)
	}
	return res.Resources, nil
}

// ReadResource fetches one resource: text comes back as text, a binary payload as
// bytes with its mime type.
func (s *Server) ReadResource(ctx context.Context, uri string) (string, []byte, string, error) {
	var res struct {
		Contents []struct {
			URI      string `json:"uri"`
			MIMEType string `json:"mimeType"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"contents"`
	}
	if err := s.client.Call(ctx, "resources/read", map[string]any{"uri": uri}, &res); err != nil {
		return "", nil, "", fmt.Errorf("resources/read: %w", err)
	}
	if len(res.Contents) == 0 {
		return "", nil, "", fmt.Errorf("resources/read: %s returned nothing", uri)
	}
	c := res.Contents[0]
	if c.Blob != "" {
		data, err := base64.StdEncoding.DecodeString(c.Blob)
		if err != nil {
			return "", nil, c.MIMEType, fmt.Errorf("resources/read: %s is not base64: %w", uri, err)
		}
		return "", data, c.MIMEType, nil
	}
	return c.Text, nil, c.MIMEType, nil
}

// Prompts lists a server's prompt templates.
func (s *Server) Prompts(ctx context.Context) ([]PromptInfo, error) {
	var res struct {
		Prompts []PromptInfo `json:"prompts"`
	}
	if err := s.client.Call(ctx, "prompts/list", map[string]any{}, &res); err != nil {
		return nil, fmt.Errorf("prompts/list: %w", err)
	}
	return res.Prompts, nil
}

// GetPrompt renders one template with the given arguments.
func (s *Server) GetPrompt(ctx context.Context, name string, args map[string]string) (string, error) {
	var res struct {
		Messages []struct {
			Role    string `json:"role"`
			Content struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := s.client.Call(ctx, "prompts/get", map[string]any{
		"name": name, "arguments": args,
	}, &res); err != nil {
		return "", fmt.Errorf("prompts/get: %w", err)
	}
	var out string
	for _, m := range res.Messages {
		if m.Content.Text == "" {
			continue
		}
		if out != "" {
			out += "\n"
		}
		out += m.Role + ": " + m.Content.Text
	}
	if out == "" {
		return "", fmt.Errorf("prompt %q produced no text", name)
	}
	return out, nil
}

// AllResources aggregates every connected server. Optional features are optional
// in the fullest sense: a server that has no resources is simply absent here.
func (m *Manager) AllResources(ctx context.Context) map[string][]ResourceInfo {
	out := map[string][]ResourceInfo{}
	for _, s := range m.connected() {
		list, err := s.Resources(ctx)
		if err != nil || len(list) == 0 {
			continue
		}
		out[s.Name] = list
	}
	return out
}

// AllPrompts aggregates every connected server's prompt templates.
func (m *Manager) AllPrompts(ctx context.Context) map[string][]PromptInfo {
	out := map[string][]PromptInfo{}
	for _, s := range m.connected() {
		list, err := s.Prompts(ctx)
		if err != nil || len(list) == 0 {
			continue
		}
		out[s.Name] = list
	}
	return out
}

// connected returns the live servers, for callers that read optional features
// (resources, prompts) rather than tools.
func (m *Manager) connected() []*Server {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]*Server(nil), m.servers...)
}

// findServer returns the connected server by name.
func (m *Manager) findServer(name string) (*Server, bool) {
	for _, s := range m.connected() {
		if s.Name == name {
			return s, true
		}
	}
	return nil, false
}

// ReadResource fetches one resource from one server. The CLI front door needs it:
// a list of URIs nobody can open is not a feature.
func (m *Manager) ReadResource(ctx context.Context, server, uri string) (string, []byte, string, error) {
	s, ok := m.findServer(server)
	if !ok {
		return "", nil, "", fmt.Errorf("mcp server %q is not connected", server)
	}
	return s.ReadResource(ctx, uri)
}

// GetPrompt renders one server's prompt template with the given arguments.
func (m *Manager) GetPrompt(ctx context.Context, server, name string, args map[string]string) (string, error) {
	s, ok := m.findServer(server)
	if !ok {
		return "", fmt.Errorf("mcp server %q is not connected", server)
	}
	return s.GetPrompt(ctx, name, args)
}
