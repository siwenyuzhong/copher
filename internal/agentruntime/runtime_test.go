package agentruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// fakeCore is the test's own copy of what core.Host requires. The runtime only
// ever calls these, so a fake that records them is a faithful host for the
// purpose of proving the mapping.
type fakeHost struct {
	id       string
	meta     core.Session
	msgs     []*core.Message
	statuses []string
	deltas   []string
	asks     []core.PermissionCheck
	answer   core.Decision
	events   []string
}

func newFakeHost(id string) *fakeHost {
	return &fakeHost{id: id, meta: core.Session{ID: id, Location: os.TempDir()}, answer: core.DecisionOnce}
}

func (f *fakeHost) ID() string                    { return f.id }
func (f *fakeHost) Meta() core.Session            { return f.meta }
func (f *fakeHost) Messages() []*core.Message     { return f.msgs }
func (f *fakeHost) Workdir() string               { return f.meta.Location }
func (f *fakeHost) SetStatus(s string)            { f.statuses = append(f.statuses, s) }
func (f *fakeHost) SetTitle(s string)             {}
func (f *fakeHost) AddUsage(u core.Usage)         {}
func (f *fakeHost) Emit(typ string, data any)     { f.events = append(f.events, typ) }
func (f *fakeHost) Save(typ string, data any)     {}
func (f *fakeHost) Events() []core.Event          { return nil }
func (f *fakeHost) TakeSteers() []core.Prompt     { return nil }
func (f *fakeHost) AppendMessage(m *core.Message) { f.msgs = append(f.msgs, m.Clone()) }
func (f *fakeHost) Form(ctx context.Context, fm *core.Form) (map[string]any, error) {
	return nil, nil
}
func (f *fakeHost) Spawn(context.Context, string, string, core.SpawnOptions) (core.SpawnResult, error) {
	return core.SpawnResult{}, nil
}
func (f *fakeHost) Delta(messageID, partID, field, delta string) {
	f.deltas = append(f.deltas, field+":"+delta)
}
func (f *fakeHost) Ask(ctx context.Context, c core.PermissionCheck) (core.Decision, error) {
	f.asks = append(f.asks, c)
	return f.answer, nil
}

func (f *fakeHost) UpdateMessage(m *core.Message) {
	for i, existing := range f.msgs {
		if existing.ID == m.ID {
			f.msgs[i] = m.Clone()
			return
		}
	}
	f.msgs = append(f.msgs, m.Clone())
}

func (f *fakeHost) lastAssistant() *core.Message {
	for i := len(f.msgs) - 1; i >= 0; i-- {
		if f.msgs[i].Role == core.RoleAssistant {
			return f.msgs[i]
		}
	}
	return nil
}

// fakeAgentSource is a small Go program that speaks the parts of ACP this
// client uses. It is built once per test run, so the protocol is exercised over
// a real pipe against a real process rather than against a mock of one.
const fakeAgentSource = `package main

import (
	"bufio"
	"encoding/json"
	"os"
)

type msg struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      *int64          ` + "`json:\"id,omitempty\"`" + `
	Method  string          ` + "`json:\"method,omitempty\"`" + `
	Params  json.RawMessage ` + "`json:\"params,omitempty\"`" + `
	Result  any             ` + "`json:\"result,omitempty\"`" + `
	Error   any             ` + "`json:\"error,omitempty\"`" + `
}

func send(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

func update(sid string, u map[string]any) {
	send(map[string]any{"jsonrpc": "2.0", "method": "session/update",
		"params": map[string]any{"sessionId": sid, "update": u}})
}

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<22)
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.Method == "" {
			continue
		}
		switch m.Method {
		case "initialize":
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
				"protocolVersion": 1,
				"agentCapabilities": map[string]any{"loadSession": true},
				"agentInfo": map[string]any{"name": "FakeAgent", "version": "0.0.1"},
			}})
		case "session/new":
			var p struct {
				McpServers []json.RawMessage ` + "`json:\"mcpServers\"`" + `
			}
			_ = json.Unmarshal(m.Params, &p)
			sid := "ses_fake"
			if len(p.McpServers) > 0 {
				sid = "ses_fake_mcp"
			}
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
				"sessionId": sid,
				"configOptions": []any{map[string]any{
					"id": "model", "name": "Model", "category": "model", "type": "select",
					"currentValue": "a/b",
					"options": []any{map[string]any{"value": "a/b", "name": "A B"}},
				}},
			}})
		case "session/prompt":
			sid := "ses_fake"
			// Ask a permission first: the client must answer before the turn
			// can finish, and the answer is what the second chunk reports.
			send(map[string]any{"jsonrpc": "2.0", "id": int64(900), "method": "session/request_permission",
				"params": map[string]any{
					"sessionId": sid,
					"toolCall": map[string]any{
						"toolCallId": "call_1", "title": "Write file", "kind": "edit",
						"rawInput": map[string]any{"path": "/tmp/x"},
						"locations": []any{map[string]any{"path": "/tmp/x"}},
					},
					"options": []any{
						map[string]any{"optionId": "opt_allow_once", "name": "Allow once", "kind": "allow_once"},
						map[string]any{"optionId": "opt_allow_always", "name": "Always", "kind": "allow_always"},
						map[string]any{"optionId": "opt_reject", "name": "Reject", "kind": "reject_once"},
					},
				}})
			answer := waitForAnswer(sc)
			update(sid, map[string]any{"sessionUpdate": "agent_thought_chunk",
				"content": map[string]any{"type": "text", "text": "thinking"}})
			update(sid, map[string]any{"sessionUpdate": "tool_call",
				"toolCallId": "call_1", "title": "Write file", "kind": "edit", "status": "pending",
				"rawInput": map[string]any{"path": "/tmp/x"}})
			update(sid, map[string]any{"sessionUpdate": "agent_message_chunk",
				"content": map[string]any{"type": "text", "text": "answer=" + answer}})
			update(sid, map[string]any{"sessionUpdate": "tool_call_update",
				"toolCallId": "call_1", "status": "completed", "rawOutput": "wrote 3 bytes"})
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"stopReason": "end_turn"}})
		case "session/cancel":
			// ignored by the fake
		default:
			if m.ID != nil {
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID,
					"error": map[string]any{"code": -32601, "message": "no such method"}})
			}
		}
	}
}

func waitForAnswer(sc *bufio.Scanner) string {
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.ID != nil && m.Method == "" {
			var r struct {
				Outcome struct {
					OptionID string ` + "`json:\"optionId\"`" + `
				} ` + "`json:\"outcome\"`" + `
			}
			b, _ := json.Marshal(m.Result)
			if json.Unmarshal(b, &r) == nil && r.Outcome.OptionID != "" {
				return r.Outcome.OptionID
			}
			return string(b)
		}
	}
	return "eof"
}
`

// buildFakeAgent compiles the agent once and returns the binary path.
func buildFakeAgent(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeAgentSource), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fakeagent")
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake agent: %v\n%s", err, out)
	}
	return bin
}

// waitFor polls until fn holds or the deadline passes.
func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestRuntimeTurnMapsEventsToMessage(t *testing.T) {
	bin := buildFakeAgent(t)
	rt := New(Spec{Command: bin})
	defer rt.CloseAll()
	if !rt.Available() {
		t.Fatal("runtime should be available for an existing binary")
	}

	h := newFakeHost("ses_test")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx, h, core.Prompt{Text: "hello"}) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("turn did not finish")
	}

	// The permission question reached the host, and its answer reached the
	// agent: the chunk reports the option id, which only exists if the reply
	// was routed back.
	if len(h.asks) != 1 {
		t.Fatalf("want 1 permission question, got %d", len(h.asks))
	}
	if got := h.asks[0].Action; got != "edit" {
		t.Errorf("permission action = %q, want edit", got)
	}
	if len(h.asks[0].Resources) == 0 || h.asks[0].Resources[0] != "/tmp/x" {
		t.Errorf("permission resources = %v, want [/tmp/x]", h.asks[0].Resources)
	}

	m := h.lastAssistant()
	if m == nil {
		t.Fatal("no assistant message was appended")
	}
	if !strings.Contains(m.Text(), "answer=opt_allow_once") {
		t.Errorf("assistant text = %q, want it to carry the permission answer", m.Text())
	}
	// Reasoning goes to its own part, not into the answer: the transcript
	// folds it, and a reasoned answer that reads as one block of prose is the
	// thing that fold exists to prevent.
	var reasoning, toolPart bool
	for _, p := range m.Parts {
		if p.Type == core.PartReasoning && p.Text == "thinking" {
			reasoning = true
		}
		if p.Type == core.PartTool {
			toolPart = true
			if p.Tool.CallID != "call_1" {
				t.Errorf("tool call id = %q", p.Tool.CallID)
			}
			if p.Tool.Name != "Write file" {
				t.Errorf("tool name = %q, want the title", p.Tool.Name)
			}
			if p.Tool.State != core.StateDone {
				t.Errorf("tool state = %q, want done after the update", p.Tool.State)
			}
			if p.Tool.Output != "wrote 3 bytes" {
				t.Errorf("tool output = %q", p.Tool.Output)
			}
		}
	}
	if !reasoning {
		t.Error("reasoning chunk did not become a reasoning part")
	}
	if !toolPart {
		t.Error("tool call did not become a tool part")
	}
	if len(h.deltas) == 0 {
		t.Error("no deltas were published")
	}
}

func TestRuntimeReusesAgentSessionAcrossTurns(t *testing.T) {
	bin := buildFakeAgent(t)
	rt := New(Spec{Command: bin})
	defer rt.CloseAll()
	h := newFakeHost("ses_multi")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	for i := 0; i < 2; i++ {
		if err := rt.Run(ctx, h, core.Prompt{Text: fmt.Sprintf("turn %d", i)}); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}
	rt.mu.Lock()
	sid, ok := rt.sessions["ses_multi"]
	rt.mu.Unlock()
	if !ok || sid != "ses_fake" {
		t.Fatalf("session mapping = %q (%v), want ses_fake", sid, ok)
	}
}

func TestPermissionMapsAlwaysToAllowAlways(t *testing.T) {
	bin := buildFakeAgent(t)
	rt := New(Spec{Command: bin})
	defer rt.CloseAll()
	h := newFakeHost("ses_always")
	h.answer = core.DecisionAlways
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := rt.Run(ctx, h, core.Prompt{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	m := h.lastAssistant()
	if !strings.Contains(m.Text(), "opt_allow_always") {
		t.Fatalf("always should select the agent's allow_always option, got %q", m.Text())
	}
}

func TestPermissionMapsRejectToRejectOption(t *testing.T) {
	bin := buildFakeAgent(t)
	rt := New(Spec{Command: bin})
	defer rt.CloseAll()
	h := newFakeHost("ses_reject")
	h.answer = core.DecisionReject
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := rt.Run(ctx, h, core.Prompt{Text: "go"}); err != nil {
		t.Fatal(err)
	}
	if got := h.lastAssistant().Text(); !strings.Contains(got, "opt_reject") {
		t.Fatalf("reject should select the reject option, got %q", got)
	}
}

func TestUnavailableCommandIsRefused(t *testing.T) {
	rt := New(Spec{Command: "/nonexistent/agent"})
	if rt.Available() {
		t.Fatal("a missing binary must not report available")
	}
	h := newFakeHost("ses_missing")
	err := rt.Run(context.Background(), h, core.Prompt{Text: "hi"})
	if err == nil {
		t.Fatal("want an error for a missing binary")
	}
}

func TestEmptyPromptIsRefusedBeforeStarting(t *testing.T) {
	rt := New(Spec{Command: "/nonexistent/agent"})
	h := newFakeHost("ses_empty")
	if err := rt.Run(context.Background(), h, core.Prompt{Text: "   "}); err == nil {
		t.Fatal("want an error for an empty prompt")
	}
	if rt.started {
		t.Error("an empty prompt must not start the agent")
	}
}

var _ = json.Marshal

func TestPermissionActionSpeaksTheBuiltinVocabulary(t *testing.T) {
	cases := map[string]string{
		"edit":    "edit",
		"write":   "edit",
		"delete":  "edit",
		"move":    "edit",
		"execute": "shell",
		"shell":   "shell",
		"read":    "read",
		"search":  "read",
		"fetch":   "webfetch",
		"think":   "agent.think",
		"":        "agent.tool",
	}
	for kind, want := range cases {
		if got := permissionAction(kind); got != want {
			t.Errorf("permissionAction(%q) = %q, want %q", kind, got, want)
		}
	}
}

// A child process that dies must not take the runtime with it: the next turn
// starts a new one. Before this, a crashed agent left every later turn answering
// ErrClosed until copher itself was restarted.
func TestRuntimeRestartsAfterItsChildDies(t *testing.T) {
	bin := buildFakeAgent(t)
	rt := New(Spec{Command: bin})
	defer rt.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	h := newFakeHost("ses_restart")
	if err := rt.Run(ctx, h, core.Prompt{Text: "hello"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	rt.mu.Lock()
	first := rt.conn
	rt.mu.Unlock()
	if first == nil || first.cmd.Process == nil {
		t.Fatal("no child process after the first turn")
	}
	if err := first.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill child: %v", err)
	}
	waitFor(t, "the dead connection to be noticed", func() bool { return !first.alive() })

	// A new host id is not needed — sessions are keyed by the copher session, and
	// the runtime clears them with the process — but a fresh transcript is closer
	// to what a client sees after a crash.
	h2 := newFakeHost("ses_restart")
	if err := rt.Run(ctx, h2, core.Prompt{Text: "after the crash"}); err != nil {
		t.Fatalf("turn after the child died: %v", err)
	}
	rt.mu.Lock()
	second := rt.conn
	rt.mu.Unlock()
	if second == nil || second == first {
		t.Fatal("the runtime reused the dead connection instead of starting a new one")
	}
}

func TestSessionNewSharesConfiguredMCPServers(t *testing.T) {
	bin := buildFakeAgent(t)
	rt := New(Spec{
		Command: bin,
		MCPServers: []MCPServer{{
			Name: "ctx", Command: "/bin/mcp", Type: "local",
		}},
	})
	defer rt.CloseAll()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newFakeHost("ses_mcp")
	if err := rt.Run(ctx, h, core.Prompt{Text: "hello"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	rt.mu.Lock()
	got := rt.sessions["ses_mcp"]
	rt.mu.Unlock()
	if got != "ses_fake_mcp" {
		t.Fatalf("agent-side session = %q, want the fake to report it received the MCP list", got)
	}
}
