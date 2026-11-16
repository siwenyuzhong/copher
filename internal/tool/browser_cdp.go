package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// A browser is driven over the Chrome DevTools Protocol: one JSON message in, one out,
// with the id echoed back. It is the wire Chrome itself speaks for its remote
// debugging port, which means no driver, no npm package and no network beyond
// loopback — the alternative was a Playwright install, and this repository builds with
// GOPROXY=off.

type cdpMessage struct {
	ID        int             `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdpError       `json:"error,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e cdpError) Error() string { return fmt.Sprintf("devtools error %d: %s", e.Code, e.Message) }

// cdpConn is one websocket to a browser, shared by every call. Events arrive on the
// same socket as answers, so a reader goroutine dispatches by id and nobody else
// touches the connection; without that, two concurrent calls would each be able to
// read the other's reply off the wire.
type cdpConn struct {
	conn *websocket.Conn

	// writeMu serialises sends: gorilla refuses two concurrent writers, and the
	// reader never takes it.
	writeMu sync.Mutex

	mu      sync.Mutex
	next    int
	waiters map[int]chan cdpMessage
	err     error

	closed chan struct{}
	once   sync.Once
}

func dialCDP(ctx context.Context, url string) (*cdpConn, error) {
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, resp, err := d.DialContext(ctx, url, nil)
	if err != nil {
		// The response body says why a handshake was refused — Chrome answers a
		// rejected Origin with a sentence, and "bad handshake" alone would send
		// somebody hunting through the launch flags for the one that matters.
		if resp != nil && resp.Body != nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
			resp.Body.Close()
			if detail := strings.TrimSpace(string(b)); detail != "" {
				return nil, fmt.Errorf("devtools handshake with %s: %v (%s)", url, err, detail)
			}
		}
		return nil, fmt.Errorf("devtools handshake with %s: %w", url, err)
	}
	c := &cdpConn{conn: ws, waiters: map[int]chan cdpMessage{}, closed: make(chan struct{})}
	go c.read()
	return c, nil
}

func (c *cdpConn) read() {
	defer c.closeAll(fmt.Errorf("the devtools connection closed"))
	for {
		var msg cdpMessage
		if err := c.conn.ReadJSON(&msg); err != nil {
			if strings.Contains(err.Error(), "missing type field") {
				// An unparsable frame is still a frame somebody else can use; a
				// protocol we cannot read is not worth keeping open.
				continue
			}
			return
		}
		if msg.ID == 0 {
			// Events are dropped on purpose. Only Page.loadEventFired would be worth
			// waiting for, and polling document.readyState answers the same question
			// with no background reader to keep alive across a click.
			continue
		}
		c.mu.Lock()
		ch := c.waiters[msg.ID]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- msg:
			default:
			}
		}
	}
}

// call sends one method and waits for its answer.
func (c *cdpConn) call(ctx context.Context, method string, params any, sessionID string) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return nil, err
	}
	c.next++
	id := c.next
	ch := make(chan cdpMessage, 1)
	c.waiters[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.waiters, id)
		c.mu.Unlock()
	}()

	msg := cdpMessage{ID: id, Method: method, Params: raw, SessionID: sessionID}
	c.writeMu.Lock()
	werr := c.conn.WriteJSON(msg)
	c.writeMu.Unlock()
	if werr != nil {
		return nil, fmt.Errorf("sending %s: %w", method, werr)
	}

	select {
	case <-ctx.Done():
		// The answer may still arrive later on a socket other calls share; the
		// reader finds no waiter for it and drops it, which is why the deadline is
		// safe to honour here rather than a corruption risk.
		return nil, ctx.Err()
	case <-c.closed:
		return nil, fmt.Errorf("the devtools connection closed while waiting for %s", method)
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("%s: %w", method, resp.Error)
		}
		return resp.Result, nil
	}
}

func (c *cdpConn) closeAll(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	pending := make([]chan cdpMessage, 0, len(c.waiters))
	for _, ch := range c.waiters {
		pending = append(pending, ch)
	}
	c.mu.Unlock()
	c.once.Do(func() { close(c.closed) })
	for _, ch := range pending {
		select {
		case ch <- cdpMessage{Error: &cdpError{Message: err.Error()}}:
		default:
		}
	}
}

func (c *cdpConn) Close() error {
	c.closeAll(fmt.Errorf("the devtools connection was closed"))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	return c.conn.Close()
}
