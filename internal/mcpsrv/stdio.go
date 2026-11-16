package mcpsrv

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
)

// ServeStdio speaks newline-delimited JSON-RPC on stdin and stdout, which is what
// every stdio MCP client expects. Requests are handled one at a time: a client
// can pipeline them, but a tool that changes the workspace must not run under a
// second call that is reading the same files.
func (s *Server) ServeStdio(ctx context.Context) error {
	return s.Serve(ctx, os.Stdin, os.Stdout)
}

// Serve is ServeStdio over any pair of streams, so the transport can be tested
// without a pipe and a process.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	br := bufio.NewReader(in)
	// One writer for both directions. Replies and notifications land on the same
	// pipe, and an encoder written from two goroutines would interleave half a
	// frame between them.
	w := &lineWriter{enc: json.NewEncoder(out)}
	notes := make(chan rpcNotify, 16)
	written := make(chan struct{})
	go func() {
		defer close(written)
		for n := range notes {
			w.write(n)
		}
	}()
	// Unregister before closing: Announce must never see a channel it can still
	// send on after the writer has stopped reading it.
	defer func() {
		s.setPush(nil)
		close(notes)
		<-written
	}()
	s.setPush(notes)
	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			s.serveLine(ctx, w, line)
		}
		if err != nil {
			if isClosing(err) {
				return nil
			}
			return err
		}
	}
}

// lineWriter serialises everything that goes out on one connection.
type lineWriter struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (w *lineWriter) write(v any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// A client that has gone is reported by the read side, which is the one that
	// ends this transport; a failed write must not look like a request failure.
	_ = w.enc.Encode(v)
}

func (s *Server) serveLine(ctx context.Context, w *lineWriter, line []byte) {
	line = trimSpace(line)
	if len(line) == 0 {
		return
	}
	// A batch is an array of requests; answering it means one array of replies,
	// and dropping the brackets is how a client hangs waiting for a response.
	if line[0] == '[' {
		var reqs []rpcRequest
		if err := json.Unmarshal(line, &reqs); err != nil {
			w.write(rpcReply{JSONRPC: "2.0", Error: newError(codeParseError, err.Error())})
			return
		}
		var replies []rpcReply
		for _, req := range reqs {
			if rep, ok := s.serve(ctx, req); ok {
				replies = append(replies, rep)
			}
		}
		if len(replies) == 0 {
			return
		}
		w.write(replies)
		return
	}
	req, err := parseOne(line)
	if err != nil {
		w.write(rpcReply{JSONRPC: "2.0", Error: newError(codeParseError, err.Error())})
		return
	}
	rep, ok := s.serve(ctx, req)
	if !ok {
		return
	}
	w.write(rep)
}

func trimSpace(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && isSpace(b[start]) {
		start++
	}
	for end > start && isSpace(b[end-1]) {
		end--
	}
	return b[start:end]
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

func isClosing(err error) bool {
	return err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.Canceled)
}
