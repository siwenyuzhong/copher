package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// A Streamable HTTP server pushes notifications on a GET stream: the client opens
// it once and is told about a changed tool list instead of polling for one. The
// same connection also carries responses to POSTed requests on servers that prefer
// to answer there, so anything that is not a response to a known id is treated as
// a notification.

// listen opens the server-initiated stream. It returns immediately; the reading
// happens in a goroutine that stops when the client closes or ctx ends.
func (c *httpClient) listen(ctx context.Context, log *slog.Logger) {
	c.mu.Lock()
	fn := c.notifier
	c.mu.Unlock()
	if fn == nil {
		return
	}
	run, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.cancel = cancel
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer cancel()
		defer c.wg.Done()
		for run.Err() == nil {
			if err := c.readStream(run); err != nil && run.Err() == nil {
				log.Debug("mcp http stream ended", "server", c.name, "err", err)
			}
			if c.pushRefused() {
				// The server said it has no push channel. Reconnecting would be
				// polling with a worse name, and the notification is the only
				// reason to prefer it.
				return
			}
			select {
			case <-run.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
}

// pushRefused reports whether the server answered the stream request with a
// "not here" status.
func (c *httpClient) pushRefused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.noStream
}

func (c *httpClient) readStream(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if session := c.sessionID(); session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	if err := c.applyAuth(req); err != nil {
		return err
	}
	// No total timeout here, unlike a request: a push channel is meant to stay
	// open far longer than one RPC deadline, and the context and the reconnect
	// loop are what bound it.
	resp, err := (&http.Client{Transport: c.client.Transport}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		// The server has no push channel; polling is not offered, so nothing to do.
		c.mu.Lock()
		c.noStream = true
		c.mu.Unlock()
		return nil
	}
	if resp.StatusCode/100 != 2 {
		return &httpError{status: resp.StatusCode}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 32<<20)
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line != "" && !strings.HasPrefix(line, "data:") {
			continue
		}
		if line == "" {
			if len(data) == 0 {
				continue
			}
			c.dispatch(strings.Join(data, "\n"))
			data = data[:0]
			continue
		}
		data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
	}
	return sc.Err()
}

// dispatch hands one frame to the notifier unless it is a response to a request
// this client is already reading on the POST side.
func (c *httpClient) dispatch(payload string) {
	var msg struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int64           `json:"id"`
		Method  string          `json:"method"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		return
	}
	if msg.Method == "" {
		return
	}
	c.mu.Lock()
	fn := c.notifier
	c.mu.Unlock()
	if fn != nil {
		fn(msg.Method)
	}
}

type httpError struct{ status int }

func (e *httpError) Error() string { return "mcp http " + http.StatusText(e.status) }

func (c *httpClient) sessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

// setNotifier installs the callback and starts the push stream, if the config asked
// for a remote server that can push at all.
func (c *httpClient) setNotifier(name string, log *slog.Logger, ctx context.Context, fn func(method string)) {
	c.mu.Lock()
	c.notifier = fn
	c.name = name
	c.mu.Unlock()
	c.listen(ctx, log)
}

func (c *httpClient) Close() error {
	c.mu.Lock()
	c.closed = true
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.wg.Wait()
	return nil
}
