package tool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// ListMCPResources lists readable resources from every connected MCP server.
type ListMCPResources struct{}

func (ListMCPResources) Name() string { return "list_mcp_resources" }
func (ListMCPResources) Description() string {
	return "List readable resources from every connected MCP server. Each resource has a URI, name, and optional description/MIME type. " +
		"Use read_mcp_resource to fetch a resource's contents by its URI. A server that does not implement resources/list is simply absent from the result. " +
		"Returns a JSON object keyed by server name, each mapping to a list of resource entries. Empty object means no connected server exposes resources."
}
func (ListMCPResources) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{},"additionalProperties":false}`)
}
func (ListMCPResources) Mutating() bool { return false }
func (ListMCPResources) Authorize(in json.RawMessage) (string, []string, error) {
	return "read_mcp_resource", []string{"mcp:resources"}, nil
}
func (ListMCPResources) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	if env.MCP == nil {
		return Result{}, fmt.Errorf("no MCP servers are configured; add mcp.servers to .copher/config.json")
	}
	res := env.MCP.AllResources(ctx)
	raw, _ := json.MarshalIndent(res, "", "  ")
	data, _ := json.Marshal(res)
	var d map[string]any
	_ = json.Unmarshal(data, &d)
	return Result{Output: string(raw), Data: d}, nil
}

// ReadMCPResource fetches one resource's contents from one MCP server.
type ReadMCPResource struct{}

func (ReadMCPResource) Name() string { return "read_mcp_resource" }
func (ReadMCPResource) Description() string {
	return "Read a resource's contents from a connected MCP server. Text resources come back as text; binary payloads come back as base64-encoded data with the MIME type. " +
		"Call list_mcp_resources first to discover available server names, resource URIs and MIME types. " +
		"Both `server` and `uri` are required."
}
func (ReadMCPResource) Schema() json.RawMessage {
	return schema(`{"type":"object","properties":{"server":{"type":"string","description":"The connected MCP server name"},"uri":{"type":"string","description":"The resource URI to read"}},"required":["server","uri"]}`)
}
func (ReadMCPResource) Mutating() bool { return false }
func (ReadMCPResource) Authorize(in json.RawMessage) (string, []string, error) {
	var a struct {
		Server string `json:"server"`
	}
	if err := decode(in, &a); err != nil {
		return "", nil, err
	}
	return "read_mcp_resource", []string{"mcp:" + a.Server}, nil
}
func (ReadMCPResource) Execute(ctx context.Context, env *Env, in json.RawMessage) (Result, error) {
	if env.MCP == nil {
		return Result{}, fmt.Errorf("no MCP servers are configured; add mcp.servers to .copher/config.json")
	}
	var a struct {
		Server string `json:"server"`
		URI    string `json:"uri"`
	}
	if err := decode(in, &a); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(a.Server) == "" {
		return Result{}, fmt.Errorf("server is required")
	}
	if strings.TrimSpace(a.URI) == "" {
		return Result{}, fmt.Errorf("uri is required")
	}
	text, blob, mimeType, err := env.MCP.ReadResource(ctx, a.Server, a.URI)
	if err != nil {
		return Result{}, err
	}
	if len(blob) > 0 {
		// Binary payload: return base64 with MIME type so the model knows how to interpret it.
		out := map[string]any{
			"server":     a.Server,
			"uri":        a.URI,
			"mimeType":   mimeType,
			"encoding":   "base64",
			"data":       base64.StdEncoding.EncodeToString(blob),
			"dataLength": len(blob),
		}
		raw, _ := json.MarshalIndent(out, "", "  ")
		return Result{Output: string(raw), Data: out}, nil
	}
	out := map[string]any{
		"server":   a.Server,
		"uri":      a.URI,
		"mimeType": mimeType,
		"text":     text,
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	return Result{Output: string(raw), Data: out}, nil
}
