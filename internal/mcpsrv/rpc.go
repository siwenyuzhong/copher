package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
)

// JSON-RPC error codes from the specification.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func newError(code int, msg string) *rpcError { return &rpcError{Code: code, Message: msg} }

func (e *rpcError) Error() string { return e.Message }

// rpcRequest is one JSON-RPC call. The id stays raw JSON because a client may use
// a string id, and echoing back a number would break every conforming client.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcNotify is a server-initiated message: it has a method and never an id, which
// is what makes it a notification rather than a request nobody will answer.
type rpcNotify struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// serve answers one request. The bool says whether anything should be written
// back: a request without an id is a notification, and notifications are never
// answered, even when the method failed.
func (s *Server) serve(ctx context.Context, req rpcRequest) (rpcReply, bool) {
	result, rerr := s.Handle(ctx, req.Method, req.Params)
	if len(req.ID) == 0 || string(req.ID) == "null" {
		if rerr != nil {
			s.log.Debug("mcp notification failed", "method", req.Method, "err", rerr.Message)
		}
		return rpcReply{}, false
	}
	if rerr != nil {
		return rpcReply{JSONRPC: "2.0", ID: req.ID, Error: rerr}, true
	}
	return rpcReply{JSONRPC: "2.0", ID: req.ID, Result: result}, true
}

// parseOne decodes a request that may arrive alone or inside a batch.
func parseOne(data []byte) (rpcRequest, error) {
	var req rpcRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return req, err
	}
	if req.Method == "" {
		return req, errors.New("json-rpc request has no method")
	}
	return req, nil
}
