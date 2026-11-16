package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// client is a language-server subprocess speaking Content-Length framed
// JSON-RPC over stdio.
type client struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex

	next    atomic.Int64
	pmu     sync.Mutex
	pending map[int64]chan message

	onNotify  func(method string, params json.RawMessage)
	onRequest func(method string, params json.RawMessage) (json.RawMessage, *rpcError)

	dead    chan struct{}
	once    sync.Once
	closing atomic.Bool
}

var errDead = errors.New("lsp: server process exited")

func newClient(cmd *exec.Cmd) (*client, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &client{cmd: cmd, stdin: in, pending: map[int64]chan message{}, dead: make(chan struct{})}
	go c.readLoop(out)
	go func() {
		_ = cmd.Wait()
		c.kill()
	}()
	return c, nil
}

func (c *client) kill() {
	c.once.Do(func() {
		close(c.dead)
		c.pmu.Lock()
		for id, ch := range c.pending {
			close(ch)
			delete(c.pending, id)
		}
		c.pmu.Unlock()
	})
}

func (c *client) alive() bool {
	select {
	case <-c.dead:
		return false
	default:
		return true
	}
}

// writeFrame emits one message with the LSP header framing.
func (c *client) writeFrame(m message) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if !c.alive() {
		return errDead
	}
	if _, err := fmt.Fprintf(c.stdin, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	_, err = c.stdin.Write(body)
	return err
}

func (c *client) Notify(method string, params any) error {
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.writeFrame(message{JSONRPC: "2.0", Method: method, Params: pb})
}

// Call runs one request and decodes the result into out (which may be nil).
func (c *client) Call(ctx context.Context, method string, params any, out any) error {
	pb, err := json.Marshal(params)
	if err != nil {
		return err
	}
	id := c.next.Add(1)
	ch := make(chan message, 1)
	c.pmu.Lock()
	c.pending[id] = ch
	c.pmu.Unlock()
	if err := c.writeFrame(message{JSONRPC: "2.0", ID: id, Method: method, Params: pb}); err != nil {
		c.pmu.Lock()
		delete(c.pending, id)
		c.pmu.Unlock()
		return err
	}
	select {
	case <-ctx.Done():
		c.pmu.Lock()
		delete(c.pending, id)
		c.pmu.Unlock()
		return ctx.Err()
	case <-c.dead:
		return errDead
	case resp, ok := <-ch:
		if !ok {
			return errDead
		}
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	}
}

func (c *client) readLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		m, ok := readMessage(br)
		if !ok {
			c.kill()
			return
		}
		switch {
		case m.ID != 0 && m.Method != "":
			c.answerRequest(m)
		case m.ID != 0:
			c.pmu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.pmu.Unlock()
			if ch != nil {
				select {
				case ch <- m:
				default:
				}
				close(ch)
			}
		case m.Method != "" && c.onNotify != nil:
			c.onNotify(m.Method, m.Params)
		}
	}
}

// answerRequest replies to a server-initiated request. Every handler path ends
// in a response: an unanswered request blocks the server's writer forever.
func (c *client) answerRequest(m message) {
	var res json.RawMessage
	var rpcE *rpcError
	if c.onRequest != nil {
		res, rpcE = c.onRequest(m.Method, m.Params)
	} else {
		rpcE = &rpcError{Code: -32601, Message: "unsupported request"}
	}
	reply := message{JSONRPC: "2.0", ID: m.ID}
	if rpcE != nil {
		reply.Error = rpcE
	} else {
		if len(res) == 0 {
			res = json.RawMessage("null")
		}
		reply.Result = res
	}
	_ = c.writeFrame(reply)
}

func readMessage(br *bufio.Reader) (message, bool) {
	length := 0
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return message{}, false
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			length, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	if length <= 0 || length > 32<<20 {
		return message{}, false
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(br, buf); err != nil {
		return message{}, false
	}
	var m message
	if err := json.Unmarshal(buf, &m); err != nil {
		return message{}, false
	}
	return m, true
}

func (c *client) close() {
	if !c.closing.CompareAndSwap(false, true) {
		return
	}
	_ = c.Notify("exit", nil)
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	c.kill()
}
