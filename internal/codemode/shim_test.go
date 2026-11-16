package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/testenv"
)

func requireNode(t *testing.T) {
	t.Helper()
	if _, ok := Available(); !ok {
		testenv.Skip(t, "node is not installed", "the JavaScript shim that runs tool code")
	}
}

type fakeHost struct {
	mu    sync.Mutex
	calls []string
	slow  time.Duration
}

func (f *fakeHost) List() []ToolInfo {
	return []ToolInfo{
		{Name: "add", Description: "adds two numbers", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "echo", Description: "returns its argument", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "slow", Description: "takes a while", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
}

func (f *fakeHost) Do(ctx context.Context, name string, args map[string]any) (Outcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	slow := f.slow
	f.mu.Unlock()
	switch name {
	case "add":
		a, _ := args["a"].(float64)
		b, _ := args["b"].(float64)
		encoded, _ := json.Marshal(map[string]any{"sum": a + b})
		return Outcome{Text: fmt.Sprint(int(a + b)), JSON: encoded}, nil
	case "echo":
		return Outcome{Text: fmt.Sprint(args["say"])}, nil
	case "slow":
		if slow > 0 {
			select {
			case <-ctx.Done():
				return Outcome{}, ctx.Err()
			case <-time.After(slow):
			}
		}
		return Outcome{Text: "done"}, nil
	}
	return Outcome{}, fmt.Errorf("unknown tool %q", name)
}

func (f *fakeHost) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func testConfig() Config {
	return Config{Timeout: 30 * time.Second, Log: slog.New(slog.NewTextHandler(&syncBuffer{}, nil))}
}

type syncBuffer struct{ mu sync.Mutex }

func (b *syncBuffer) Write(p []byte) (int, error) { return len(p), nil }

func TestRunCallsToolsThroughTheHost(t *testing.T) {
	requireNode(t)
	host := &fakeHost{}
	code := `
const twice = await tools.add({ a: 2, b: 3 });
const said = await tools.echo({ say: "hi" });
const [x, y] = await Promise.all([tools.add({ a: 1, b: 1 }), tools.add({ a: 4, b: 5 })]);
console.log("console says", said);
export default { twice, said, x, y, names: globalThis.availableTools };
`
	res, err := Run(context.Background(), testConfig(), host, code)
	if err != nil {
		t.Fatalf("run: %v (console %q)", err, res.Console)
	}
	var got struct {
		Twice map[string]any `json:"twice"`
		Said  string         `json:"said"`
		X     map[string]any `json:"x"`
		Y     map[string]any `json:"y"`
		Names []string       `json:"names"`
	}
	if err := json.Unmarshal(res.Value, &got); err != nil {
		t.Fatalf("value %s: %v", res.Value, err)
	}
	if got.Twice["sum"] != float64(5) {
		t.Errorf("a JSON tool result did not reach the script: %+v", got.Twice)
	}
	if got.Said != "hi" {
		t.Errorf("a text tool result did not reach the script: %q", got.Said)
	}
	if got.X["sum"] != float64(2) || got.Y["sum"] != float64(9) {
		t.Errorf("parallel calls came back wrong: %+v %+v", got.X, got.Y)
	}
	if strings.Join(got.Names, ",") != "add,echo,slow" {
		t.Errorf("availableTools = %v", got.Names)
	}
	if !strings.Contains(res.Console, "console says hi") {
		t.Errorf("console = %q", res.Console)
	}
	want := map[string]bool{"add": true, "echo": true, "slow": false}
	for _, name := range host.called() {
		if !want[name] {
			t.Fatalf("unexpected tool call %q", name)
		}
	}
}

func TestRunReportsAThrownError(t *testing.T) {
	requireNode(t)
	res, err := Run(context.Background(), testConfig(), &fakeHost{}, `
console.log("before the throw");
throw new Error("boom here");
`)
	if err == nil {
		t.Fatalf("expected an error, got %+v", res)
	}
	if !strings.Contains(err.Error(), "boom here") {
		t.Errorf("error = %v", err)
	}
	if !strings.Contains(res.Console, "before the throw") {
		t.Errorf("output printed before the throw was lost: %q", res.Console)
	}
}

func TestUnknownToolFailsTheCallAndNotTheRunProtocol(t *testing.T) {
	requireNode(t)
	_, err := Run(context.Background(), testConfig(), &fakeHost{}, `await tools.nope({});`)
	if err == nil {
		t.Fatal("a call to an unlisted tool should surface as an error")
	}
	if !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("error = %v", err)
	}
}

func TestRunRefusesToOutliveItsTimeout(t *testing.T) {
	requireNode(t)
	host := &fakeHost{slow: 10 * time.Second}
	cfg := testConfig()
	cfg.Timeout = 600 * time.Millisecond
	start := time.Now()
	_, err := Run(context.Background(), cfg, host, `await tools.slow({});`)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("the subprocess was not killed promptly: it lived %s", elapsed)
	}
}

func TestConsoleOutputIsCapped(t *testing.T) {
	requireNode(t)
	res, err := Run(context.Background(), testConfig(), &fakeHost{}, `
for (let i = 0; i < 20000; i++) console.log("line " + i + " " + "x".repeat(60));
`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(res.Console) > MaxConsoleBytes+1<<10 {
		t.Errorf("console grew to %d bytes", len(res.Console))
	}
	if !strings.Contains(res.Console, "truncated at 1 MiB") {
		t.Errorf("no truncation notice in %d bytes of output", len(res.Console))
	}
}

func TestPlainNodeOutputStillReachesTheCaller(t *testing.T) {
	requireNode(t)
	// A syntax error is written by node itself, in plain text, and it is the only
	// clue the model gets.
	res, err := Run(context.Background(), testConfig(), &fakeHost{}, `const = ;`)
	if err == nil {
		t.Fatal("a syntactically invalid script should fail")
	}
	if !strings.Contains(res.Console, "SyntaxError") && !strings.Contains(err.Error(), "SyntaxError") {
		t.Errorf("error = %v console = %q", err, res.Console)
	}
}
