// Package mcp implements a Model Context Protocol client for local (stdio) and
// remote (streamable HTTP) servers.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"copher/internal/attach"
	"copher/internal/config"
	"copher/internal/tool"
	"copher/internal/version"
)

const protocolVersion = "2024-11-05"

// ToolInfo is one tool advertised by an MCP server.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"inputSchema"`
}

// Server is a connected MCP endpoint.
type Server struct {
	Name   string
	cfg    config.MCPServer
	client rpcClient
	tools  []ToolInfo
	log    *slog.Logger
}

type rpcClient interface {
	Call(ctx context.Context, method string, params any, out any) error
	Notify(ctx context.Context, method string, params any) error
	Close() error
}

// Manager owns all configured MCP servers.
type Manager struct {
	mu      sync.RWMutex
	servers []*Server
	tools   []*Tool
	reg     *tool.Registry
	log     *slog.Logger
	// ctx bounds the push streams: closing it stops every remote listener.
	ctx context.Context
	// dir is the state directory, where an OAuth token is kept between runs.
	dir string
}

// startupConnectTimeout bounds the initialize + listTools handshake during
// application startup. A server that is slow or unreachable must not hold the
// desktop window hostage for its full per-request timeout; it is retried in the
// background instead.
const startupConnectTimeout = 3 * time.Second

// retryInterval is how often a server that failed the startup handshake is
// retried in the background until it comes up or the manager is closed.
const retryInterval = 15 * time.Second

// Start connects all configured servers concurrently. Individual failures are
// logged and retried in the background so they neither prevent the application
// from starting nor leave the MCP tools permanently missing. stateDir may be
// empty, in which case a server that needs OAuth reports that it cannot store
// the token.
func Start(ctx context.Context, cfg *config.Config, log *slog.Logger, stateDir string) *Manager {
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{log: log, ctx: ctx, dir: stateDir}
	if cfg == nil {
		return m
	}
	// Connect all servers concurrently, bounded by startupConnectTimeout. An
	// unreachable server can no longer hold startup for its full per-request
	// timeout; it is retried in the background instead.
	var wg sync.WaitGroup
	for name, sc := range cfg.MCP.Servers {
		if sc.Type == "" {
			if sc.Command != "" {
				sc.Type = "local"
			} else if sc.URL != "" {
				sc.Type = "remote"
			}
		}
		if sc.Timeout <= 0 {
			sc.Timeout = 60 * time.Second
		}
		wg.Add(1)
		go func(name string, sc config.MCPServer) {
			defer wg.Done()
			initCtx, cancel := context.WithTimeout(ctx, startupConnectTimeout)
			s, err := connect(initCtx, m, name, sc, log)
			cancel()
			if err != nil {
				log.Warn("mcp server unavailable", "server", name, "err", err)
				go m.retry(name, sc)
				return
			}
			m.addServer(s)
			log.Info("mcp server connected", "server", name, "tools", len(s.tools))
		}(name, sc)
	}
	wg.Wait()
	return m
}

// retry reconnects a server that failed the startup handshake. It stops when
// the manager is closed or ctx is canceled.
func (m *Manager) retry(name string, sc config.MCPServer) {
	ticker := time.NewTicker(retryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.mu.RLock()
			connected := false
			for _, s := range m.servers {
				if s.Name == name {
					connected = true
					break
				}
			}
			m.mu.RUnlock()
			if connected {
				return
			}
			initCtx, cancel := context.WithTimeout(m.ctx, startupConnectTimeout)
			s, err := connect(initCtx, m, name, sc, m.log)
			cancel()
			if err != nil {
				m.log.Debug("mcp retry failed", "server", name, "err", err)
				continue
			}
			m.addServer(s)
			m.log.Info("mcp server connected", "server", name, "tools", len(s.tools))
			return
		}
	}
}

// addServer registers a freshly connected server and its tools.
func (m *Manager) addServer(s *Server) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// A background retry may have already connected this server.
	for _, existing := range m.servers {
		if existing.Name == s.Name {
			s.client.Close()
			return
		}
	}
	m.servers = append(m.servers, s)
	for _, ti := range s.tools {
		m.tools = append(m.tools, newTool(s, ti))
	}
	if m.reg != nil {
		prefix := toolNameSanitizer.ReplaceAllString(s.Name, "-") + "_"
		set := make([]tool.Tool, 0, len(s.tools))
		for _, ti := range s.tools {
			set = append(set, newTool(s, ti))
		}
		m.reg.ReplacePrefix(prefix, set)
	}
}

func connect(ctx context.Context, m *Manager, name string, sc config.MCPServer, log *slog.Logger) (*Server, error) {
	var (
		c   rpcClient
		err error
	)
	switch strings.ToLower(sc.Type) {
	case "local", "stdio":
		c, err = newStdioClient(sc)
	case "remote", "http", "sse":
		var p *peer
		if p, err = newPeer(name, sc, m.dir, log); err != nil {
			return nil, err
		}
		c = newHTTPClient(sc, p)
	default:
		return nil, fmt.Errorf("unknown mcp type %q", sc.Type)
	}
	if err != nil {
		return nil, err
	}
	s := &Server{Name: name, cfg: sc, client: c, log: log}

	initCtx, cancel := context.WithTimeout(ctx, sc.Timeout)
	defer cancel()
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := c.Call(initCtx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "copher", "version": version.Version},
	}, &initRes); err != nil {
		c.Close()
		return nil, fmt.Errorf("initialize: %w", err)
	}
	if err := c.Notify(initCtx, "notifications/initialized", map[string]any{}); err != nil {
		// Some servers do not accept notifications; continue.
		log.Debug("mcp initialized notification failed", "server", name, "err", err)
	}

	tools, err := s.listTools(initCtx)
	if err != nil {
		c.Close()
		return nil, err
	}
	s.tools = tools
	// A local server may change its tool list later; the notification is the only
	// way to learn about it without polling.
	onChanged := func(method string) {
		if method == "notifications/tools/list_changed" {
			go m.refreshTools(name)
		}
	}
	if sc, ok := c.(*stdioClient); ok {
		sc.setNotifier(onChanged)
	}
	if hc, ok := c.(*httpClient); ok {
		// A remote server can push the same notification on its GET stream.
		hc.setNotifier(name, log, m.ctx, onChanged)
	}
	return s, nil
}

// listTools pages through the server's tool list.
func (s *Server) listTools(ctx context.Context) ([]ToolInfo, error) {
	var (
		out    []ToolInfo
		cursor string
	)
	for page := 0; page < 10; page++ {
		var res struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if err := s.client.Call(ctx, "tools/list", params, &res); err != nil {
			return nil, fmt.Errorf("tools/list: %w", err)
		}
		for _, t := range res.Tools {
			if t.Name == "" {
				continue
			}
			schema := t.InputSchema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			out = append(out, ToolInfo{Name: t.Name, Description: t.Description, Schema: schema})
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return out, nil
}

// refreshTools re-reads one server's tools after a list_changed notification and
// swaps them into the registry, dropping the ones that disappeared. A server that
// stops answering leaves the previous list in place rather than breaking the agent.
func (m *Manager) refreshTools(name string) {
	m.mu.RLock()
	var s *Server
	for _, cand := range m.servers {
		if cand.Name == name {
			s = cand
		}
	}
	reg := m.reg
	m.mu.RUnlock()
	if s == nil || reg == nil {
		return
	}
	timeout := s.cfg.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	list, err := s.listTools(ctx)
	if err != nil {
		m.log.Warn("mcp tool refresh failed", "server", name, "err", err)
		return
	}
	tools := make([]*Tool, 0, len(list))
	set := make([]tool.Tool, 0, len(list))
	for _, ti := range list {
		t := newTool(s, ti)
		tools = append(tools, t)
		set = append(set, t)
	}
	rebuilt := make([]*Tool, 0, len(m.Tools())+len(tools))
	for _, t := range m.Tools() {
		if t.server.Name != name {
			rebuilt = append(rebuilt, t)
		}
	}
	rebuilt = append(rebuilt, tools...)
	m.mu.Lock()
	s.tools = list
	m.tools = rebuilt
	m.mu.Unlock()
	reg.ReplacePrefix(toolNameSanitizer.ReplaceAllString(name, "-")+"_", set)
	m.log.Info("mcp tools refreshed", "server", name, "tools", len(list))
}

// Tools returns all discovered MCP tools.
func (m *Manager) Tools() []*Tool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Tool, len(m.tools))
	copy(out, m.tools)
	return out
}

// Register adds discovered tools to a registry.
func (m *Manager) Register(r *tool.Registry) {
	m.mu.Lock()
	m.reg = r
	m.mu.Unlock()
	for _, t := range m.Tools() {
		r.Add(t)
	}
}

// Close shuts down all servers.
func (m *Manager) Close() {
	m.mu.Lock()
	servers := m.servers
	m.servers = nil
	m.tools = nil
	m.mu.Unlock()
	for _, s := range servers {
		if err := s.client.Close(); err != nil {
			m.log.Debug("mcp close", "server", s.Name, "err", err)
		}
	}
}

// Servers returns connected server names and tool counts.
func (m *Manager) Servers() []map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]map[string]any, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, map[string]any{"name": s.Name, "type": s.cfg.Type, "tools": len(s.tools)})
	}
	return out
}

// ------------------------------------------------------------------ Tool

var toolNameSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// Tool adapts an MCP tool to the local tool interface.
type Tool struct {
	server *Server
	info   ToolInfo
	name   string
}

func newTool(s *Server, ti ToolInfo) *Tool {
	name := toolNameSanitizer.ReplaceAllString(s.Name, "-") + "_" + toolNameSanitizer.ReplaceAllString(ti.Name, "-")
	if len(name) > 64 {
		name = name[:64]
	}
	return &Tool{server: s, info: ti, name: name}
}

func (t *Tool) Name() string        { return t.name }
func (t *Tool) Mutating() bool      { return true }
func (t *Tool) Description() string { return t.info.Description }

// ServerName is the configured server this tool came from, which is how a listing
// groups what it has back into the entries the operator wrote.
func (t *Tool) ServerName() string { return t.server.Name }

// Proxied marks this schema as the server's own: a field it does not list is not
// evidence the call is wrong, so the gate refuses nothing on that basis.
func (t *Tool) Proxied() bool { return true }

// Origin names the configured server, so its reply is framed as somebody else's words.
func (t *Tool) Origin() string { return "mcp:" + t.server.Name }

func (t *Tool) Schema() json.RawMessage {
	if len(t.info.Schema) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return t.info.Schema
}

func (t *Tool) Authorize(in json.RawMessage) (string, []string, error) {
	return "mcp", []string{t.server.Name + "/" + t.info.Name}, nil
}

func (t *Tool) Execute(ctx context.Context, env *tool.Env, in json.RawMessage) (tool.Result, error) {
	var args map[string]any
	if len(in) > 0 {
		if err := json.Unmarshal(in, &args); err != nil {
			return tool.Result{}, fmt.Errorf("invalid arguments: %w", err)
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	timeout := t.server.cfg.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var res struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Data     string          `json:"data"`
			MimeType string          `json:"mimeType"`
			URI      string          `json:"uri"`
			Resource json.RawMessage `json:"resource"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := t.server.client.Call(cctx, "tools/call", map[string]any{
		"name": t.info.Name, "arguments": args,
	}, &res); err != nil {
		return tool.Result{}, err
	}
	var b strings.Builder
	var images []string
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			b.WriteString(c.Text)
			b.WriteString("\n")
		case "image":
			// A picture used to come back as a count of its own bytes, which is the
			// one thing an image is not. Servers like a browser automation return a
			// screenshot precisely when the question is what the page looks like, so
			// the bytes are put down and handed over the same door the browser tool
			// uses: the engine attaches them to a message the model can see.
			path, err := saveImage(ctx, env, c.Data, c.MimeType)
			if err != nil {
				fmt.Fprintf(&b, "[image %s could not be attached: %v]\n", c.MimeType, err)
				continue
			}
			images = append(images, path)
			fmt.Fprintf(&b, "[image attached from %s]\n", path)
		case "resource":
			if len(c.Resource) > 0 {
				b.WriteString(string(c.Resource))
				b.WriteString("\n")
			} else {
				fmt.Fprintf(&b, "[resource %s]\n", c.URI)
			}
		default:
			if c.Text != "" {
				b.WriteString(c.Text)
				b.WriteString("\n")
			}
		}
	}
	if len(res.StructuredContent) > 0 && strings.TrimSpace(string(res.StructuredContent)) != "null" {
		b.WriteString(string(res.StructuredContent))
	}
	out := strings.TrimSpace(b.String())
	data := map[string]any{"server": t.server.Name, "tool": t.info.Name}
	if len(images) > 0 {
		data[tool.ImageArtifact] = images
	}
	if res.IsError {
		if out == "" {
			out = "MCP tool reported an error"
		}
		return tool.Result{Output: out, Data: data}, errors.New(out)
	}
	if out == "" {
		out = "(no output)"
	}
	return tool.Result{Output: out, Data: data}, nil
}

// saveImage puts one base64 picture from a server on disk and returns its path. The
// cap is the engine's own image ceiling: a server that answers with a hundred
// megabytes is not being refused because it is malicious, but because nothing past
// that size can be shown to a model anyway.
func saveImage(ctx context.Context, env *tool.Env, data, mimeType string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	if err != nil {
		return "", fmt.Errorf("the server sent a picture that is not base64: %w", err)
	}
	if len(raw) == 0 {
		return "", errors.New("the picture is empty")
	}
	if len(raw) > attach.MaxImageBytes {
		return "", fmt.Errorf("the picture is %d bytes, over the %d byte image limit", len(raw), attach.MaxImageBytes)
	}
	// The extension is what a reader on the other side guesses the bytes are, so it
	// comes from the declared type and defaults to the one a screenshot has.
	ext := ".png"
	switch {
	case strings.HasPrefix(mimeType, "image/jpeg"):
		ext = ".jpg"
	case strings.HasPrefix(mimeType, "image/gif"):
		ext = ".gif"
	case strings.HasPrefix(mimeType, "image/webp"):
		ext = ".webp"
	case strings.HasPrefix(mimeType, "image/svg"):
		ext = ".svg"
	}
	tmp, err := os.CreateTemp("", "copher-mcp-image-*"+ext)
	if err != nil {
		return "", err
	}
	path := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(path)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	if env != nil && env.SpillFile != nil {
		if spilled := env.SpillFile(path); spilled != "" {
			os.Remove(path)
			return spilled, nil
		}
	}
	return path, nil
}

// ------------------------------------------------------------- stdio

type stdioClient struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	mu     sync.Mutex
	nextID atomic.Int64
	wait   map[int64]chan rpcResponse
	waitMu sync.Mutex
	// notifMu guards the callback because the read loop can start before the
	// server owning this client is wired up.
	notifMu sync.Mutex
	notify  func(method string)
	closed  chan struct{}
	once    sync.Once
	log     *slog.Logger
}

func (c *stdioClient) setNotifier(fn func(method string)) {
	c.notifMu.Lock()
	c.notify = fn
	c.notifMu.Unlock()
}

func (c *stdioClient) notified(method string) {
	c.notifMu.Lock()
	fn := c.notify
	c.notifMu.Unlock()
	if fn != nil {
		fn(method)
	}
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    any    `json:"data,omitempty"`
	} `json:"error,omitempty"`
}

func newStdioClient(sc config.MCPServer) (rpcClient, error) {
	if sc.Command == "" {
		return nil, errors.New("mcp local server requires command")
	}
	cmd := exec.Command(sc.Command, sc.Args...)
	env := os.Environ()
	for k, v := range sc.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = &lineLogger{}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &stdioClient{
		cmd:    cmd,
		stdin:  stdin,
		wait:   map[int64]chan rpcResponse{},
		closed: make(chan struct{}),
		log:    slog.Default(),
	}
	go c.readLoop(stdout)
	go func() {
		_ = cmd.Wait()
		c.failPending(errors.New("mcp process exited"))
		c.once.Do(func() { close(c.closed) })
	}()
	return c, nil
}

func (c *stdioClient) readLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				var resp rpcResponse
				if json.Unmarshal(line, &resp) == nil {
					if resp.ID == 0 && resp.Method != "" {
						c.notified(resp.Method)
					} else if resp.ID != 0 {
						c.waitMu.Lock()
						ch := c.wait[resp.ID]
						delete(c.wait, resp.ID)
						c.waitMu.Unlock()
						if ch != nil {
							select {
							case ch <- resp:
							default:
							}
						}
					}
				}
			}
		}
		if err != nil {
			c.failPending(err)
			return
		}
	}
}

func (c *stdioClient) failPending(err error) {
	c.waitMu.Lock()
	pending := c.wait
	c.wait = map[int64]chan rpcResponse{}
	c.waitMu.Unlock()
	_ = err
	for _, ch := range pending {
		close(ch)
	}
}

func (c *stdioClient) Call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	c.waitMu.Lock()
	c.wait[id] = ch
	c.waitMu.Unlock()

	req := rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	c.mu.Lock()
	_, err = c.stdin.Write(append(data, '\n'))
	c.mu.Unlock()
	if err != nil {
		c.waitMu.Lock()
		delete(c.wait, id)
		c.waitMu.Unlock()
		return err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return errors.New("mcp connection closed")
		}
		if resp.Error != nil {
			return fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode mcp result: %w", err)
			}
		}
		return nil
	case <-ctx.Done():
		c.waitMu.Lock()
		delete(c.wait, id)
		c.waitMu.Unlock()
		return ctx.Err()
	case <-c.closed:
		return errors.New("mcp process exited")
	}
}

func (c *stdioClient) Notify(ctx context.Context, method string, params any) error {
	req := rpcRequest{JSONRPC: "2.0", Method: method, Params: params}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *stdioClient) Close() error {
	c.once.Do(func() { close(c.closed) })
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	c.failPending(errors.New("mcp client closed"))
	return nil
}

type lineLogger struct{}

func (lineLogger) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	if line != "" {
		slog.Default().Debug("mcp stderr", "line", line)
	}
	return len(p), nil
}

// ------------------------------------------------------------- HTTP

type httpClient struct {
	url     string
	headers map[string]string
	timeout time.Duration
	client  *http.Client
	nextID  atomic.Int64
	session string
	mu      sync.Mutex

	// peer is nil unless the server entry carries an oauth block.
	peer *peer

	// Push channel state: a server that answers 405 to GET has nothing to notify.
	name     string
	notifier func(method string)
	noStream bool
	closed   bool
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	ctxOnce  sync.Once
}

func newHTTPClient(sc config.MCPServer, p *peer) *httpClient {
	return &httpClient{
		url:     sc.URL,
		headers: sc.Headers,
		timeout: sc.Timeout,
		client:  &http.Client{Timeout: sc.Timeout},
		peer:    p,
	}
}

// applyAuth puts the Authorization header on a request. An OAuth server without a
// token is not a network failure, so the error says what to run.
func (c *httpClient) applyAuth(req *http.Request) error {
	if c.peer == nil {
		return nil
	}
	value, err := c.peer.header()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", value)
	return nil
}

func (c *httpClient) Call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	req := rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}
	resp, err := c.do(ctx, req)
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("decode mcp result: %w", err)
		}
	}
	return nil
}

func (c *httpClient) Notify(ctx context.Context, method string, params any) error {
	req := rpcRequest{JSONRPC: "2.0", Method: method, Params: params}
	_, err := c.do(ctx, req)
	return err
}

func (c *httpClient) do(ctx context.Context, req rpcRequest) (rpcResponse, error) {
	rep, err := c.attempt(ctx, req)
	if errors.Is(err, errUnauthorized) && c.peer != nil {
		// The provider revoked the token before its stated expiry, so the only
		// honest move is to fetch a new one and retry the call once.
		c.peer.expire()
		return c.attempt(ctx, req)
	}
	return rep, err
}

func (c *httpClient) attempt(ctx context.Context, req rpcRequest) (rpcResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return rpcResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return rpcResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	if session != "" {
		httpReq.Header.Set("Mcp-Session-Id", session)
	}
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}
	if err := c.applyAuth(httpReq); err != nil {
		return rpcResponse{}, err
	}
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return rpcResponse{}, err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.session = sid
		c.mu.Unlock()
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return rpcResponse{}, errUnauthorized
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return rpcResponse{JSONRPC: "2.0", ID: req.ID}, nil
	}
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return rpcResponse{}, fmt.Errorf("mcp http %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		return readSSEResponse(resp.Body, req.ID)
	}
	var out rpcResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&out); err != nil {
		return rpcResponse{}, err
	}
	return out, nil
}

func readSSEResponse(r io.Reader, id int64) (rpcResponse, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 32<<20)
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if len(data) == 0 {
				continue
			}
			var resp rpcResponse
			if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &resp); err == nil {
				if resp.ID == id {
					return resp, nil
				}
			}
			data = data[:0]
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := sc.Err(); err != nil {
		return rpcResponse{}, err
	}
	return rpcResponse{}, errors.New("mcp stream ended without a response")
}
