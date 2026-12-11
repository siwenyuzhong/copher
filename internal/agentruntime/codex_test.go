package agentruntime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// fakeCodexAppServer is a small Go program that speaks the part of the Codex
// app-server this client uses. It is built once per test run, so the protocol
// is exercised over a real pipe against a real process rather than against a
// mock of one.
const fakeCodexAppServer = `package main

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

func note(method string, params any) {
	send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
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
				"codexHome": "/tmp/codex-home", "platformFamily": "unix",
				"platformOs": "macos", "userAgent": "codex/0.0.1-fake",
			}})
		case "initialized":
			// A notification: no answer.
		case "thread/start":
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
				"thread": map[string]any{"id": "thr_fake", "cliVersion": "0.0.1"},
				"model":  "gpt-5", "cwd": "/tmp",
			}})
		case "turn/start":
			// Ask for an approval first: the client must answer before the turn
			// can finish, and the answer is what the delta reports.
			send(map[string]any{"jsonrpc": "2.0", "id": int64(901), "method": "item/commandExecution/requestApproval",
				"params": map[string]any{
					"itemId": "item_1", "threadId": "thr_fake", "turnId": "turn_1",
					"command": "go build ./...", "cwd": "/tmp", "startedAtMs": 1,
				}})
			decision := waitForDecision(sc)
			note("item/agentMessage/delta", map[string]any{
				"delta": "answer=", "itemId": "item_1", "threadId": "thr_fake", "turnId": "turn_1"})
			note("item/started", map[string]any{
				"threadId": "thr_fake", "turnId": "turn_1", "startedAtMs": 1,
				"item": map[string]any{"id": "item_2", "type": "commandExecution",
					"command": "go test ./...", "cwd": "/tmp", "status": "in_progress"}})
			note("item/completed", map[string]any{
				"threadId": "thr_fake", "turnId": "turn_1", "completedAtMs": 2,
				"item": map[string]any{"id": "item_2", "type": "commandExecution",
					"command": "go test ./...", "cwd": "/tmp", "status": "completed",
					"aggregatedOutput": "ok"}})
			note("item/agentMessage/delta", map[string]any{
				"delta": decision, "itemId": "item_1", "threadId": "thr_fake", "turnId": "turn_1"})
			note("turn/completed", map[string]any{
				"threadId": "thr_fake",
				"turn":     map[string]any{"id": "turn_1", "status": "completed"}})
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
				"turn": map[string]any{"id": "turn_1"}}})
		default:
			if m.ID != nil {
				send(map[string]any{"jsonrpc": "2.0", "id": m.ID,
					"error": map[string]any{"code": -32601, "message": "no such method"}})
			}
		}
	}
}

func waitForDecision(sc *bufio.Scanner) string {
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.ID != nil && m.Method == "" {
			var r struct {
				Decision string ` + "`json:\"decision\"`" + `
			}
			b, _ := json.Marshal(m.Result)
			if json.Unmarshal(b, &r) == nil && r.Decision != "" {
				return r.Decision
			}
			return string(b)
		}
	}
	return "eof"
}
`

// buildFakeCodex compiles the fake app-server and returns the binary path.
func buildFakeCodex(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeCodexAppServer), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fakecodex")
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake codex: %v\n%s", err, out)
	}
	return bin
}

// TestCodexTurnMapsEventsToMessage drives the Codex app-server client over a
// real pipe against a fake app-server.
//
// It is the same proof the ACP runtime has: the approval question reached the
// host, the answer reached the agent, the streamed text landed on the
// assistant message, and the command execution landed as a tool part.
func TestCodexTurnMapsEventsToMessage(t *testing.T) {
	bin := buildFakeCodex(t)
	rt := NewCodex(CodexSpec{Command: bin})
	defer rt.CloseAll()
	if !rt.Available() {
		t.Fatal("codex runtime should be available for an existing binary")
	}

	h := newFakeHost("ses_codex")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx, h, core.Prompt{Text: "hello codex"}) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("turn did not finish")
	}

	if len(h.asks) != 1 {
		t.Fatalf("want 1 approval question, got %d", len(h.asks))
	}
	if got := h.asks[0].Action; got != "agent.shell" {
		t.Errorf("approval action = %q, want agent.shell", got)
	}
	if len(h.asks[0].Resources) == 0 || h.asks[0].Resources[0] != "go build ./..." {
		t.Errorf("approval resources = %v, want the command first", h.asks[0].Resources)
	}

	m := h.lastAssistant()
	if m == nil {
		t.Fatal("no assistant message was appended")
	}
	// The agent's answer reports the decision the client sent back, which only
	// happens if the reply was routed to the right turn.
	if !strings.Contains(m.Text(), "answer=accept") {
		t.Errorf("assistant text = %q, want it to carry the approval answer", m.Text())
	}

	var toolPart bool
	for _, p := range m.Parts {
		if p.Type != core.PartTool {
			continue
		}
		toolPart = true
		if p.Tool.CallID != "item_2" {
			t.Errorf("tool call id = %q, want item_2", p.Tool.CallID)
		}
		if p.Tool.State != core.StateDone {
			t.Errorf("tool state = %q, want done", p.Tool.State)
		}
		if !strings.Contains(p.Tool.Output, "ok") {
			t.Errorf("tool output = %q, want it to carry the command output", p.Tool.Output)
		}
	}
	if !toolPart {
		t.Error("the command execution did not become a tool part")
	}
}

// TestCodexApprovalDecisionMapsPersonAnswer checks that the person's answer
// becomes the decision Codex understands.
//
// The mapping is the thing that can go wrong silently: answering "decline"
// when the person said "always" is a bug that only shows up later, as an
// agent that keeps asking, or as one that ran something it should not have.
func TestCodexApprovalDecisionMapsPersonAnswer(t *testing.T) {
	bin := buildFakeCodex(t)
	for _, tc := range []struct {
		name string
		ans  core.Decision
		want string
	}{
		{"once", core.DecisionOnce, "accept"},
		{"always", core.DecisionAlways, "acceptForSession"},
		{"reject", core.DecisionReject, "decline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := NewCodex(CodexSpec{Command: bin})
			defer rt.CloseAll()
			h := newFakeHost("ses_codex_" + tc.name)
			h.answer = tc.ans
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := rt.Run(ctx, h, core.Prompt{Text: "hello"}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			m := h.lastAssistant()
			if m == nil {
				t.Fatal("no assistant message was appended")
			}
			if !strings.Contains(m.Text(), "answer="+tc.want) {
				t.Errorf("assistant text = %q, want the decision %q", m.Text(), tc.want)
			}
		})
	}
}

// TestCodexReusesOneThreadPerSession checks that a second turn in the same
// conversation continues the thread rather than opening a new one.
//
// Codex holds model context in the thread, so a new thread per turn would
// mean the agent forgets everything it was told one message earlier.
func TestCodexReusesOneThreadPerSession(t *testing.T) {
	bin := buildFakeCodex(t)
	rt := NewCodex(CodexSpec{Command: bin})
	defer rt.CloseAll()
	h := newFakeHost("ses_codex_twice")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := rt.Run(ctx, h, core.Prompt{Text: "first"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if err := rt.Run(ctx, h, core.Prompt{Text: "second"}); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	rt.mu.Lock()
	threads := len(rt.sessions)
	rt.mu.Unlock()
	if threads != 1 {
		t.Errorf("the runtime holds %d sessions, want 1", threads)
	}
}

// TestCodexAvailableFollowsTheBinary checks the routing decision: a runtime
// whose program is not installed must report itself unavailable, so the
// session falls back to the built-in engine instead of failing the turn.
func TestCodexAvailableFollowsTheBinary(t *testing.T) {
	rt := NewCodex(CodexSpec{Command: filepath.Join(t.TempDir(), "not-installed")})
	if rt.Available() {
		t.Error("a missing codex binary must not be reported as available")
	}
	empty := NewCodex(CodexSpec{})
	if empty.Available() {
		t.Error("an empty command must not be reported as available")
	}
}

// TestClaudeAndAntigravityUseTheACPProtocol checks that the two ACP-backed
// runtimes are the same client with a different program.
//
// They are separate runtimes only in name; a mistake that made one of them
// speak a different protocol would show up here as a program that is asked
// for something the ACP server does not answer.
func TestClaudeAndAntigravityUseTheACPProtocol(t *testing.T) {
	bin := buildFakeAgent(t)
	claude := NewClaude(ClaudeSpec{Command: bin})
	defer claude.CloseAll()
	anti := NewAntigravity(AntigravitySpec{Command: bin})
	defer anti.CloseAll()

	for name, rt := range map[string]*Runtime{"claude": claude, "antigravity": anti} {
		t.Run(name, func(t *testing.T) {
			if !rt.Available() {
				t.Fatal("runtime should be available for an existing binary")
			}
			h := newFakeHost("ses_" + name)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := rt.Run(ctx, h, core.Prompt{Text: "hello"}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			m := h.lastAssistant()
			if m == nil {
				t.Fatal("no assistant message was appended")
			}
			if !strings.Contains(m.Text(), "answer=opt_allow_once") {
				t.Errorf("assistant text = %q, want the ACP turn to have finished", m.Text())
			}
		})
	}
}

// TestAvailableProgram checks the lookup rule every runtime shares.
func TestAvailableProgram(t *testing.T) {
	if AvailableProgram("") {
		t.Error("an empty program must not be available")
	}
	if AvailableProgram(filepath.Join(t.TempDir(), "not-installed")) {
		t.Error("a missing program must not be available")
	}
	// The test binary itself is on disk, so it is a program that exists.
	if !AvailableProgram(os.Args[0]) {
		t.Error("an existing file must be reported as available")
	}
}

// TestCodexUserInputShape checks how a copher prompt becomes the input list
// turn/start takes.
//
// The shapes are not cosmetic: Codex rejects an input it does not recognise,
// and a file attachment that arrives as a bare path would reach the agent as
// a line of text rather than as the file.
func TestCodexUserInputShape(t *testing.T) {
	in := codexUserInput("do the thing", []core.Attachment{
		{Type: "file", Path: "/tmp/a.go"},
		{Type: "image", Mime: "image/png", Data: "AAAA"},
		{Type: "text", Text: "extra"},
	}, "/work")
	if len(in) != 4 {
		t.Fatalf("got %d inputs, want 4: %v", len(in), in)
	}
	if in[0]["type"] != "text" || in[0]["text"] != "do the thing" {
		t.Errorf("first input = %v, want the prompt text", in[0])
	}
	if in[1]["type"] != "text" || in[1]["text"] != "/tmp/a.go" {
		t.Errorf("file input = %v, want the path as text", in[1])
	}
	url, _ := in[2]["url"].(string)
	if !strings.HasPrefix(url, "data:image/png;base64,") {
		t.Errorf("image input = %v, want a data url", in[2])
	}
	if in[3]["text"] != "extra" {
		t.Errorf("text attachment = %v", in[3])
	}
}

// TestCodexRuntimeReportsItsHandshake checks that the handshake is reported,
// so the log says what the program turned out to be.
func TestCodexRuntimeReportsItsHandshake(t *testing.T) {
	bin := buildFakeCodex(t)
	rt := NewCodex(CodexSpec{Command: bin})
	defer rt.CloseAll()
	var kinds []string
	rt.SetEventSink(func(sessionID, kind string, data any) {
		kinds = append(kinds, kind)
	})
	h := newFakeHost("ses_codex_ready")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := rt.Run(ctx, h, core.Prompt{Text: "hello"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var ready bool
	for _, k := range kinds {
		if k == "ready" {
			ready = true
		}
	}
	if !ready {
		t.Errorf("events = %v, want a ready event", kinds)
	}
}

// TestCodexReportsItsOwnRejection checks that a turn the agent refuses is
// reported as a prompt error rather than failing silently.
//
// The agent's own rejection is the only description of what went wrong that a
// person can act on — an expired key, a model the account cannot reach.
func TestCodexReportsItsOwnRejection(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	// A server that answers the handshake and then refuses every turn.
	program := `package main

import (
	"bufio"
	"encoding/json"
	"os"
)

type msg struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      *int64          ` + "`json:\"id,omitempty\"`" + `
	Method  string          ` + "`json:\"method,omitempty\"`" + `
	Result  any             ` + "`json:\"result,omitempty\"`" + `
}

func send(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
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
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"userAgent": "fake"}})
		case "thread/start":
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
				"thread": map[string]any{"id": "thr_fake"}}})
		case "turn/start":
			send(map[string]any{"jsonrpc": "2.0", "id": m.ID,
				"error": map[string]any{"code": -32000, "message": "Authentication required"}})
		}
	}
}
`
	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fakecodex")
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake codex: %v\n%s", err, out)
	}

	rt := NewCodex(CodexSpec{Command: bin})
	defer rt.CloseAll()
	var got []string
	rt.SetEventSink(func(sessionID, kind string, data any) {
		if kind == "prompt_error" {
			got = append(got, fmt.Sprint(data))
		}
	})
	h := newFakeHost("ses_codex_err")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := rt.Run(ctx, h, core.Prompt{Text: "hello"})
	if err == nil {
		t.Fatal("a refused turn must fail")
	}
	if len(got) == 0 || !strings.Contains(got[0], "Authentication required") {
		t.Errorf("prompt errors = %v, want the agent's own reason", got)
	}
}
