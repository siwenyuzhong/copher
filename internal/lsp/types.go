package lsp

import (
	"encoding/json"
	"fmt"
)

type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// TextEdit is one edit in the wire format a server sends back.
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// Diagnostic is one published problem. Severity is the LSP enum: 1 error,
// 2 warning, 3 information, 4 hint.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("lsp: %s (%d)", e.Message, e.Code) }

// message carries both directions of the JSON-RPC pair. A client call sets ID
// and Method; a response sets ID with Result or Error; a notification sets
// Method with Params and no ID. Server-to-client requests have both Method and
// ID, and must be answered or the server stalls.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// clientCapabilities declares the minimum this client implements. Everything is
// static: dynamic registration would have a server ask us to register
// capabilities mid-session, which we cannot answer.
var clientCapabilities = map[string]any{
	"textDocument": map[string]any{
		"synchronization":    map[string]any{"dynamicRegistration": false, "didSave": true},
		"formatting":         map[string]any{"dynamicRegistration": false},
		"publishDiagnostics": map[string]any{"relatedInformation": false, "versionSupport": false},
		// Navigation is declared rather than hoped for: a server that is not told the
		// client asks these questions leaves the methods out of its own answers.
		"hover":          map[string]any{"dynamicRegistration": false, "contentFormat": []string{"markdown", "plaintext"}},
		"definition":     map[string]any{"dynamicRegistration": false, "linkSupport": false},
		"references":     map[string]any{"dynamicRegistration": false},
		"documentSymbol": map[string]any{"dynamicRegistration": false, "hierarchicalDocumentSymbolSupport": true},
		"rename":         map[string]any{"dynamicRegistration": false, "prepareSupport": false},
	},
	"workspace": map[string]any{
		"applyEdit":             false,
		"configuration":         true,
		"workspaceEdit":         map[string]any{"documentChanges": true},
		"didChangeWatchedFiles": map[string]any{"dynamicRegistration": false},
		"symbol":                map[string]any{"dynamicRegistration": false},
	},
	"window": map[string]any{"workDoneProgress": false},
}
