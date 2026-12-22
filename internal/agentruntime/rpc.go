// Package agentruntime talks to an agent that runs as its own program rather
// than as a prompt stream this process loops over.
//
// The protocol is ACP (Agent Client Protocol): JSON-RPC 2.0, one message per
// line, over the child's stdin/stdout. It was chosen over a per-agent adapter
// because the agents that speak it can be driven by the same client, and
// because the one installed on this machine — OpenCode — speaks it natively.
//
// A connection is not a provider. A provider turns messages into tokens and
// back; an agent runtime already owns a conversation, its own tools and its
// own idea of a working directory, and what it wants from us is a prompt, an
// event stream and answers to the permissions it asks. This package is that
// side of the conversation, shaped so a copher session can be the host.
package agentruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

// ErrClosed is returned for a call on a connection whose process is gone.
var ErrClosed = errors.New("agent runtime: connection closed")

// rpcMessage is one line on the wire. Every field is optional depending on
// which of the three shapes the line is: a call (method+id), a notification
// (method, no id) or a response (id, result or error).
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if len(e.Data) > 0 && string(e.Data) != "{}" {
		return fmt.Sprintf("agent runtime: %s (%d): %s", e.Message, e.Code, string(e.Data))
	}
	return fmt.Sprintf("agent runtime: %s (%d)", e.Message, e.Code)
}

// conn is one agent process and the JSON-RPC session over it.
//
// Reads happen on a single goroutine and writes are serialized, because both
// streams are line-oriented and a half-written frame desynchronises the
// protocol for good. Incoming calls (the agent asking something of us — a
// permission, a file read) are handed to onCall and never block the read loop,
// so an agent that asks while we are waiting on something else still gets an
// answer.
type conn struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser

	writeMu sync.Mutex
	idMu    sync.Mutex
	nextID  int64

	mu       sync.Mutex
	pending  map[int64]chan rpcMessage
	closed   bool
	closeErr error

	// onCall handles an incoming request. It must answer — an unanswered call
	// leaves the agent waiting forever — and it runs on its own goroutine per
	// call so a slow answer does not stop the events behind it.
	onCall func(ctx context.Context, method string, params json.RawMessage) (any, error)
	// onNote receives incoming notifications (session/update and friends).
	onNote func(method string, params json.RawMessage)

	// done is closed when the read loop ends, whichever way it ended.
	done   chan struct{}
	exited chan error
}

// startConn launches the command and wires the streams.
func startConn(ctx context.Context, name string, args []string, dir string, env []string) (*conn, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	// The agent speaks the protocol on stdin/stdout; anything it prints to
	// stderr is diagnostics and must not be mixed into the message stream.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &conn{
		cmd:     cmd,
		stdin:   stdin,
		stdout:  stdout,
		pending: map[int64]chan rpcMessage{},
		done:    make(chan struct{}),
		exited:  make(chan error, 1),
	}
	// Stderr is drained rather than piped into a buffer: a child whose stderr
	// pipe fills up blocks on its next write, and an agent that logs is an
	// agent that eventually blocks mid-turn. It is not surfaced because it is
	// not the protocol, and a permission prompt is not the place to argue
	// about diagnostics; the last lines are kept for the exit error instead.
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	go c.readLoop()
	go func() {
		err := cmd.Wait()
		c.mu.Lock()
		c.closed = true
		if c.closeErr == nil {
			c.closeErr = ErrClosed
		}
		pending := c.pending
		c.pending = map[int64]chan rpcMessage{}
		c.mu.Unlock()
		for _, ch := range pending {
			close(ch)
		}
		select {
		case c.exited <- err:
		default:
		}
		close(c.done)
	}()
	return c, nil
}

func (c *conn) readLoop() {
	sc := bufio.NewScanner(c.stdout)
	// A single session/update can carry a whole file's worth of text; the
	// default 64 KiB line ceiling would fail on exactly the frames that matter.
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var m rpcMessage
		if err := json.Unmarshal(line, &m); err != nil {
			// A line that is not JSON is not the protocol. Skipping it keeps a
			// stray banner from ending the session.
			continue
		}
		switch {
		case m.ID != nil && m.Method != "":
			go c.answerCall(m)
		case m.ID != nil:
			c.deliver(m)
		case m.Method != "":
			if c.onNote != nil {
				c.onNote(m.Method, m.Params)
			}
		}
	}
}

func (c *conn) deliver(m rpcMessage) {
	c.mu.Lock()
	ch, ok := c.pending[*m.ID]
	if ok {
		delete(c.pending, *m.ID)
	}
	c.mu.Unlock()
	if ok {
		ch <- m
	}
}

// answerCall resolves an incoming request through onCall and writes the reply.
// A handler that returns an error still answers: a method we do not implement
// is reported as such rather than left hanging.
func (c *conn) answerCall(m rpcMessage) {
	var (
		result any
		err    error
	)
	if c.onCall == nil {
		err = fmt.Errorf("method not supported: %s", m.Method)
	} else {
		// The call has no deadline of its own: the host's own waiting (a
		// permission prompt, say) already bounds it, and cutting it here would
		// answer a question nobody answered.
		result, err = c.onCall(context.Background(), m.Method, m.Params)
	}
	resp := rpcMessage{JSONRPC: "2.0", ID: m.ID}
	if err != nil {
		resp.Error = &rpcError{Code: -32603, Message: err.Error()}
	} else {
		b, mErr := json.Marshal(result)
		if mErr != nil {
			resp.Error = &rpcError{Code: -32603, Message: mErr.Error()}
		} else {
			resp.Result = b
		}
	}
	_ = c.write(resp)
}

func (c *conn) write(m rpcMessage) error {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if _, err := c.stdin.Write(b); err != nil {
		return err
	}
	return nil
}

// alive reports whether the child process is still there. A caller that caches
// a connection has to ask before reusing it: the read loop marks the connection
// closed when the process exits, and a turn that reused it afterwards would only
// ever see ErrClosed.
func (c *conn) alive() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed
}

// call sends a request and waits for its response.
func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	c.idMu.Lock()
	c.nextID++
	id := c.nextID
	c.idMu.Unlock()

	ch := make(chan rpcMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.write(rpcMessage{ID: &id, Method: method, Params: raw}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case m, ok := <-ch:
		if !ok {
			return nil, ErrClosed
		}
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, ErrClosed
	}
}

// notify sends a notification, which has no response.
func (c *conn) notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(rpcMessage{Method: method, Params: raw})
}

// close ends the process: the input stream is closed first so a well-behaved
// agent can exit on its own, then it is killed if it has not.
func (c *conn) close(grace time.Duration) {
	_ = c.stdin.Close()
	select {
	case <-c.done:
		return
	case <-time.After(grace):
	}
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
	}
}
