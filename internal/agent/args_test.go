package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"copher/internal/tool"
)

// argTool is a tool whose schema is written by this test, so the gate's reading of
// it is what is under examination and not some real tool's field list.
type argTool struct {
	schema string
	// proxied marks the schema as somebody upstream's, which the gate treats
	// differently on purpose.
	proxied bool
}

func (a argTool) Name() string        { return "argTool" }
func (a argTool) Description() string { return "test fixture" }
func (a argTool) Mutating() bool      { return false }
func (a argTool) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (a argTool) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	return tool.Result{}, nil
}
func (a argTool) Proxied() bool { return a.proxied }

func (a argTool) Schema() json.RawMessage { return json.RawMessage(a.schema) }

func TestCheckArgsRejectsUndeclaredFields(t *testing.T) {
	tx := argTool{schema: `{"type":"object","properties":{"path":{"type":"string"},"oldString":{"type":"string"}},"required":["path"]}`}
	err := checkArgs(tx, map[string]any{"path": "a.go", "old_text": "x"})
	if err == nil {
		t.Fatal("an undeclared argument was accepted; checkArgs is not wired")
	}
	// The message has to name both what was wrong and what was available, or the
	// model cannot correct it without another guess.
	if !strings.Contains(err.Error(), "old_text") {
		t.Errorf("error does not name the offending field: %q", err.Error())
	}
	for _, want := range []string{"oldString", "path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not list the accepted argument %q: %q", want, err.Error())
		}
	}

	if err := checkArgs(tx, map[string]any{"path": "a.go", "oldString": "x"}); err != nil {
		t.Errorf("a declared call was refused: %v", err)
	}
}

func TestCheckArgsNamesMissingRequired(t *testing.T) {
	tx := argTool{schema: `{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer"}},"required":["path"]}`}
	err := checkArgs(tx, map[string]any{"offset": 10})
	if err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatalf("missing required argument went unreported: %v", err)
	}
}

func TestCheckArgsDoesNotHoldUpstreamToTheSameLine(t *testing.T) {
	// A proxied tool's schema is the upstream server's self-description: an
	// unlisted field is not evidence the call is wrong.
	proxied := argTool{
		schema:  `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
		proxied: true,
	}
	if !tool.IsProxied(proxied) {
		t.Fatal("fixture is not recognised as proxied")
	}
	if err := checkArgs(proxied, map[string]any{"path": "a", "extra": 1}); err != nil {
		t.Errorf("a proxied tool was refused for an unlisted field: %v", err)
	}

	// A built-in that says it takes more than it lists is equally taken at its word.
	loose := argTool{schema: `{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":true}`}
	if err := checkArgs(loose, map[string]any{"path": "a", "extra": 1}); err != nil {
		t.Errorf("additionalProperties:true was ignored: %v", err)
	}
}

func TestCheckArgsIgnoresSchemasItCannotRead(t *testing.T) {
	// A tool with no property list at all must not have its calls refused on a
	// technicality: there is nothing to compare them against.
	bare := argTool{schema: `{"type":"object"}`}
	if err := checkArgs(bare, map[string]any{"whatever": 1}); err != nil {
		t.Errorf("a schema with no properties refused a call: %v", err)
	}
	if err := checkArgs(argTool{schema: `not json`}, map[string]any{"a": 1}); err != nil {
		t.Errorf("an unreadable schema refused a call: %v", err)
	}
}

// The gate reads only the top level of a schema, so a field the model is expected to
// write has to be in the real document rather than merely in the tool's Go struct.
func TestCheckArgsAcceptsIsolateOnSubagent(t *testing.T) {
	single := map[string]any{"agent": "general", "prompt": "go", "isolate": true}
	if err := checkArgs(tool.Subagent{}, single); err != nil {
		t.Errorf("a single isolated call was refused: %v", err)
	}
	fan := map[string]any{"tasks": []any{
		map[string]any{"agent": "general", "prompt": "one", "isolate": true},
	}}
	if err := checkArgs(tool.Subagent{}, fan); err != nil {
		t.Errorf("a fan-out with a per-task isolate was refused: %v", err)
	}
	// And the gate is really the one refusing, not the tool ignoring a field it has
	// no name for: a made-up argument still fails the same call.
	if err := checkArgs(tool.Subagent{}, map[string]any{"agent": "general", "isolate": true, "private": true}); err == nil {
		t.Error("an undeclared argument on subagent was accepted")
	}
}
