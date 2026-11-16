package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"

	"copher/internal/core"
	"copher/internal/tool"
)

// countTool is a read-only call that counts how often it was actually performed,
// which is the only number the reuse assertions care about.
type countTool struct {
	name    string
	mutates bool
	output  string

	mu   sync.Mutex
	runs int
}

func (c *countTool) Name() string        { return c.name }
func (c *countTool) Description() string { return c.name }
func (c *countTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"number"}},"required":["path"]}`)
}
func (c *countTool) Mutating() bool { return c.mutates }
func (c *countTool) Authorize(json.RawMessage) (string, []string, error) {
	return "read", nil, nil
}
func (c *countTool) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs
}

func (c *countTool) Execute(ctx context.Context, env *tool.Env, input json.RawMessage) (tool.Result, error) {
	c.mu.Lock()
	c.runs++
	c.mu.Unlock()
	return tool.Result{Output: c.output}, nil
}

// execTool and proxiedTool are the two shapes reuse must refuse for a reason
// outside Mutating(): a tool that reaches a program, and a tool whose semantics
// belong to somebody upstream.
type execTool struct{ countTool }

func (t *execTool) Executes() bool { return true }

type proxiedTool struct{ countTool }

func (t *proxiedTool) Proxied() bool { return true }

func doneCall(name, raw, output, callID string) *core.Part {
	return &core.Part{
		ID:   "part_" + callID,
		Type: core.PartTool,
		Tool: &core.ToolPart{
			CallID: callID, Name: name, RawInput: raw, Output: output, State: core.StateDone,
		},
	}
}

// history lays finished calls out oldest first, the way a host returns them.
func history(parts ...*core.Part) []*core.Message {
	return []*core.Message{{ID: "msg_old", Role: core.RoleAssistant, Parts: parts}}
}

// askCall is the duplicate the model just asked for: same tool, same arguments,
// a call ID nobody has seen.
func askCall(name, raw string) *core.Part {
	return &core.Part{
		ID:   "part_new",
		Type: core.PartTool,
		Tool: &core.ToolPart{CallID: "call_new", Name: name, RawInput: raw, State: core.StateStreaming},
	}
}

func runOne(t *testing.T, e *Engine, h *fakeHost, registry map[string]tool.Tool, name, raw string) *core.ToolPart {
	t.Helper()
	p := askCall(name, raw)
	asst := &core.Message{ID: "asst", Role: core.RoleAssistant, Parts: []*core.Part{p}}
	if _, err := e.runTools(context.Background(), h, asst, []*core.Part{p}, registry, nil); err != nil {
		t.Fatalf("runTools: %v", err)
	}
	return p.Tool
}

// An identical read-only call inside the reuse window is answered from the
// earlier one instead of doing the work again — and because that earlier output
// is still one of the newest results, the answer points upstairs rather than
// spending a second copy of the same bytes.
func TestIdenticalReadOnlyCallIsNotRunTwice(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	read := &countTool{name: "read", output: "the whole file"}
	registry := map[string]tool.Tool{"read": read}
	h := &fakeHost{id: "ses_reuse", workdir: t.TempDir(),
		msgs: history(doneCall("read", `{"path":"a.md","offset":40}`, "the whole file", "call_old"))}
	// Reordered and respaced arguments are still the same call.
	tp := runOne(t, e, h, registry, "read", `{ "offset" : 40, "path": "a.md" }`)
	if read.count() != 0 {
		t.Fatalf("the duplicate ran %d times", read.count())
	}
	if tp.State != core.StateDone || tp.Error != "" {
		t.Fatalf("a reused call must finish clean: %s %q", tp.State, tp.Error)
	}
	if !strings.Contains(tp.Output, "call_old") || !strings.Contains(tp.Output, "没有重复执行") {
		t.Fatalf("answer does not name the call it reuses: %q", tp.Output)
	}
	if strings.Contains(tp.Output, "the whole file") {
		t.Fatalf("the pointer copies the output again: %q", tp.Output)
	}
}

// Once the output has slipped past the newest results the request keeps whole,
// the model can no longer read it above, so the reuse has to hand back the text.
func TestReusedAnswerCarriesTheTextOnceItLeftTheContext(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	read := &countTool{name: "read", output: "the whole file"}
	registry := map[string]tool.Tool{"read": read}
	var parts []*core.Part
	parts = append(parts, doneCall("read", `{"path":"a.md"}`, "the whole file", "call_old"))
	// Exactly toolKeepRecent newer results: the first one is no longer whole.
	for i := 0; i < toolKeepRecent; i++ {
		raw := `{"path":"filler` + strconv.Itoa(i) + `.md"}`
		parts = append(parts, doneCall("read", raw, "filler", "call_f"+strconv.Itoa(i)))
	}
	h := &fakeHost{id: "ses_reuse_text", workdir: t.TempDir(), msgs: history(parts...)}
	tp := runOne(t, e, h, registry, "read", `{"path":"a.md"}`)
	if read.count() != 0 {
		t.Fatalf("the duplicate ran %d times", read.count())
	}
	if !strings.Contains(tp.Output, "the whole file") {
		t.Fatalf("the clipped answer lost its text: %q", tp.Output)
	}
	if !strings.Contains(tp.Output, "call_old") {
		t.Fatalf("the answer does not say it was reused: %q", tp.Output)
	}
}

// Past the window, an earlier reading is evidence about the past, not the file as
// it stands now: the call runs.
func TestReuseStopsPastTheWindow(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	read := &countTool{name: "read", output: "the whole file"}
	registry := map[string]tool.Tool{"read": read}
	var parts []*core.Part
	parts = append(parts, doneCall("read", `{"path":"a.md"}`, "the whole file", "call_old"))
	for i := 0; i < toolReuseWindow; i++ {
		raw := `{"path":"filler` + strconv.Itoa(i) + `.md"}`
		parts = append(parts, doneCall("read", raw, "filler", "call_f"+strconv.Itoa(i)))
	}
	h := &fakeHost{id: "ses_stale", workdir: t.TempDir(), msgs: history(parts...)}
	tp := runOne(t, e, h, registry, "read", `{"path":"a.md"}`)
	if read.count() != 1 {
		t.Fatalf("a reading this old must be re-run, ran %d times", read.count())
	}
	if tp.Output != "the whole file" {
		t.Fatalf("the call did not run: %q", tp.Output)
	}
}

// Anything in between that could have moved the bytes — a write, a program, an
// upstream tool, a name the registry no longer knows — ends the walk. No earlier
// reading is evidence about the present.
func TestReuseEndsWhereSomethingCouldHaveChanged(t *testing.T) {
	for _, tc := range []struct {
		label    string
		interven tool.Tool
		name     string
	}{
		{"write", &countTool{name: "write", mutates: true}, "write"},
		{"executes", &execTool{countTool{name: "shell"}}, "shell"},
		{"proxied", &proxiedTool{countTool{name: "remote"}}, "remote"},
	} {
		e, _ := waveEngine(t, 8, nil)
		read := &countTool{name: "read", output: "the whole file"}
		registry := map[string]tool.Tool{"read": read, tc.name: tc.interven}
		h := &fakeHost{id: "ses_" + tc.label, workdir: t.TempDir(), msgs: history(
			doneCall("read", `{"path":"a.md"}`, "the whole file", "call_old"),
			doneCall(tc.name, `{"path":"a.md"}`, "changed", "call_mid"),
		)}
		tp := runOne(t, e, h, registry, "read", `{"path":"a.md"}`)
		if read.count() != 1 {
			t.Fatalf("%s intervened but the read was still reused (runs=%d): %q", tc.label, read.count(), tp.Output)
		}
	}
}

// A question is answered by a person. Asking it twice is the point of asking it,
// so no cached answer may close it.
func TestQuestionIsNeverAnsweredFromACache(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	q := &countTool{name: "question", output: "the user said yes"}
	registry := map[string]tool.Tool{"question": q}
	h := &fakeHost{id: "ses_ask", workdir: t.TempDir(),
		msgs: history(doneCall("question", `{"path":"a.md"}`, "the user said yes", "call_old"))}
	tp := runOne(t, e, h, registry, "question", `{"path":"a.md"}`)
	if q.count() != 1 {
		t.Fatalf("a question was answered from history (runs=%d): %q", q.count(), tp.Output)
	}
	if tp.Output != "the user said yes" {
		t.Fatalf("the question did not reach the user: %q", tp.Output)
	}
}

// Looking at a picture answers in two channels: the text of what was found and
// the pixels themselves, hung on Result.Data for the request builder to attach.
// A reused answer refills only the first, so the second look would report what a
// page says with no page in front of the model.
func TestLookingIsNeverAnsweredFromACache(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	if e.reusable(&tool.InspectFile{}) {
		t.Fatal("inspect_file may be reused, which drops the pictures from the replay")
	}
	look := &countTool{name: "inspect_file", output: "a bar chart of quarterly revenue"}
	registry := map[string]tool.Tool{"inspect_file": look}
	h := &fakeHost{id: "ses_look", workdir: t.TempDir(),
		msgs: history(doneCall("inspect_file", `{"path":"a.png"}`, "a bar chart of quarterly revenue", "call_old"))}
	runOne(t, e, h, registry, "inspect_file", `{"path":"a.png"}`)
	if look.count() != 1 {
		t.Fatalf("a second look was answered from history (runs=%d)", look.count())
	}
}

// A call is the same call if its arguments are the same object: key order,
// spacing and number formatting cannot make a read of a different file.
func TestCallKeyCanonicalisesArguments(t *testing.T) {
	same := callKey("read", `{"b":2,"a":1}`) == callKey("read", `{ "a" : 1, "b" : 2 }`)
	if !same {
		t.Fatal("reordered arguments make a different key")
	}
	if callKey("read", `{"a":1}`) == callKey("read", `{"a":2}`) {
		t.Fatal("different arguments share a key")
	}
	if callKey("read", `{"a":1}`) == callKey("grep", `{"a":1}`) {
		t.Fatal("different tools share a key")
	}
	// Malformed arguments fall back to the text rather than matching everything.
	if callKey("read", `{`) == callKey("read", `{"path":"x"}`) {
		t.Fatal("invalid JSON collides with a real call")
	}
}

// The reuse index is read while the wave runs, and a tool that counts its own
// executions is only meaningful if the count is race-clean.
func TestFreshResultsIgnoresUnfinishedAndUnknownCalls(t *testing.T) {
	e, _ := waveEngine(t, 8, nil)
	read := &countTool{name: "read", output: "the whole file"}
	registry := map[string]tool.Tool{"read": read}
	h := &fakeHost{id: "ses_partial", workdir: t.TempDir(), msgs: []*core.Message{
		{ID: "m1", Role: core.RoleAssistant, Parts: []*core.Part{
			doneCall("read", `{"path":"a.md"}`, "the whole file", "call_old"),
		}},
		{ID: "m2", Role: core.RoleAssistant, Parts: []*core.Part{
			// Still streaming: whatever it will say is not an answer yet.
			{ID: "p", Type: core.PartTool, Tool: &core.ToolPart{
				CallID: "call_run", Name: "read", RawInput: `{"path":"b.md"}`, State: core.StateRunning}},
		}},
	}}
	fresh := e.freshResults(h, registry)
	if len(fresh) != 1 {
		t.Fatalf("index = %d entries, want only the finished call: %+v", len(fresh), fresh)
	}
	if _, ok := fresh[callKey("read", `{"path":"a.md"}`)]; !ok {
		t.Fatalf("the finished call is missing: %+v", fresh)
	}
	// A name the registry has dropped ends the walk: nobody can say what it did.
	unknown := &fakeHost{id: "ses_unknown", workdir: t.TempDir(), msgs: []*core.Message{
		{ID: "m1", Role: core.RoleAssistant, Parts: []*core.Part{doneCall("read", `{"path":"a.md"}`, "x", "call_old")}},
		{ID: "m2", Role: core.RoleAssistant, Parts: []*core.Part{doneCall("vanished", `{}`, "y", "call_gone")}},
	}}
	if len(e.freshResults(unknown, registry)) != 0 {
		t.Fatal("results older than an unknown tool are still treated as fresh")
	}
}
