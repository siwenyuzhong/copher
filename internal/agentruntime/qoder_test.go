package agentruntime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
)

// fakeQoder is a small Go program that speaks the part of Qoder's stream-json
// protocol this client uses. It is built once per test run, so the turn runs
// over a real pipe against a real process rather than against a mock of one.
//
// It reads one user message, then emits: a system init naming a session id, an
// assistant message carrying a reasoning block and a tool_use, the matching tool
// result, a text block, and a result event. When --resume is on its command line
// it says so in the text, which is how the test proves continuity is requested.
const fakeQoder = `package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

func send(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

func main() {
	resumed := false
	for _, a := range os.Args[1:] {
		if a == "--resume" {
			resumed = true
		}
	}
	// Read the one user message. Closing stdin is the client's signal that input
	// is complete, so a read returning EOF is expected.
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<22)
	for sc.Scan() {
		if len(strings.TrimSpace(sc.Text())) > 0 {
			break
		}
	}

	send(map[string]any{"type": "system", "subtype": "init",
		"session_id": "qoder_sess_1", "qodercli_version": "9.9.9", "model": "fake-model"})
	send(map[string]any{"type": "assistant", "session_id": "qoder_sess_1",
		"message": map[string]any{"content": []map[string]any{
			{"type": "thinking", "thinking": "thinking-about-it"},
			{"type": "tool_use", "id": "call_1", "name": "Bash",
				"input": map[string]any{"command": "echo hi"}},
		}}})
	send(map[string]any{"type": "user", "session_id": "qoder_sess_1",
		"message": map[string]any{"content": []map[string]any{
			{"type": "tool_result", "tool_use_id": "call_1", "is_error": false,
				"content": "hi"},
		}}})
	text := "answer"
	if resumed {
		text = "answer-resumed"
	}
	send(map[string]any{"type": "assistant", "session_id": "qoder_sess_1",
		"message": map[string]any{"content": []map[string]any{
			{"type": "text", "text": text},
		}}})
	send(map[string]any{"type": "result", "subtype": "success", "is_error": false,
		"result": text, "stop_reason": "end_turn", "num_turns": 2})
}
`

// buildFakeQoder compiles the fake CLI and returns the binary path.
func buildFakeQoder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeQoder), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fakeqoder")
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake qoder: %v\n%s", err, out)
	}
	return bin
}

// TestQoderTurnMapsEventsToMessage drives the Qoder client over a real pipe
// against the fake CLI: reasoning becomes a reasoning part, the tool_use and its
// result become one completed tool part, and the final text lands on the
// assistant message.
func TestQoderTurnMapsEventsToMessage(t *testing.T) {
	bin := buildFakeQoder(t)
	rt := NewQoder(QoderSpec{Command: bin})
	defer rt.CloseAll()
	if !rt.Available() {
		t.Fatal("qoder runtime should be available for an existing binary")
	}

	h := newFakeHost("ses_qoder")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() { done <- rt.Run(ctx, h, core.Prompt{Text: "hello qoder"}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("turn did not finish")
	}

	m := h.lastAssistant()
	if m == nil {
		t.Fatal("no assistant message was appended")
	}
	if !strings.Contains(m.Text(), "answer") {
		t.Errorf("assistant text = %q, want it to contain the result", m.Text())
	}
	var reasoning, tool *core.Part
	for _, p := range m.Parts {
		switch p.Type {
		case core.PartReasoning:
			reasoning = p
		case core.PartTool:
			tool = p
		}
	}
	if reasoning == nil || !strings.Contains(reasoning.Text, "thinking-about-it") {
		t.Errorf("reasoning part = %v, want the thinking block", reasoning)
	}
	if tool == nil || tool.Tool == nil {
		t.Fatal("no tool part was appended")
	}
	if tool.Tool.Name != "shell" {
		t.Errorf("tool name = %q, want shell", tool.Tool.Name)
	}
	if tool.Tool.Output != "hi" {
		t.Errorf("tool output = %q, want hi", tool.Tool.Output)
	}
	if tool.Tool.State != core.StateDone {
		t.Errorf("tool state = %q, want done", tool.Tool.State)
	}
}

// TestQoderResumesTheConversation checks that the second turn asks Qoder to
// resume the session the first turn opened, rather than starting over.
func TestQoderResumesTheConversation(t *testing.T) {
	bin := buildFakeQoder(t)
	rt := NewQoder(QoderSpec{Command: bin})
	defer rt.CloseAll()
	h := newFakeHost("ses_qoder_twice")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := rt.Run(ctx, h, core.Prompt{Text: "first"}); err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if got := rt.sessionID(h.ID()); got != "qoder_sess_1" {
		t.Fatalf("bound session id = %q, want qoder_sess_1", got)
	}
	if err := rt.Run(ctx, h, core.Prompt{Text: "second"}); err != nil {
		t.Fatalf("second turn: %v", err)
	}
	// The fake reports "answer-resumed" only when --resume is on its command
	// line, so this is the proof the second turn continued the conversation.
	m := h.lastAssistant()
	if m == nil || !strings.Contains(m.Text(), "answer-resumed") {
		t.Fatalf("second turn text = %q, want it to show the resume path", textOf(m))
	}
	if n := len(rt.sessions); n != 1 {
		t.Errorf("the runtime holds %d sessions, want 1", n)
	}
}

func textOf(m *core.Message) string {
	if m == nil {
		return "<nil>"
	}
	return m.Text()
}

// TestQoderPermissionModeMapping checks the mode translation, including the two
// that both mean "run silently".
func TestQoderPermissionModeMapping(t *testing.T) {
	cases := map[string]string{
		core.ModeDefault: "default",
		core.ModeAccept:  "accept_edits",
		core.ModePlan:    "plan",
		core.ModeBypass:  "bypass_permissions",
		core.ModeFull:    "bypass_permissions",
		"":               "default",
	}
	for mode, want := range cases {
		if got := qoderPermissionMode(mode); got != want {
			t.Errorf("qoderPermissionMode(%q) = %q, want %q", mode, got, want)
		}
	}
}

// TestQoderAvailableFollowsTheBinary checks the routing decision: a runtime
// whose program is not installed reports itself unavailable so the session falls
// back to the built-in engine.
func TestQoderAvailableFollowsTheBinary(t *testing.T) {
	rt := NewQoder(QoderSpec{Command: filepath.Join(t.TempDir(), "not-installed")})
	if rt.Available() {
		t.Error("a missing qoder binary must not be reported as available")
	}
	if NewQoder(QoderSpec{}).Available() {
		t.Error("a runtime with no command must not be reported as available")
	}
}
