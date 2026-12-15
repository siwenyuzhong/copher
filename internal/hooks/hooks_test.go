package hooks

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
)

func runner(t *testing.T, hooks config.Hooks) *Runner {
	t.Helper()
	h := hooks
	h.Enabled = true
	if h.Timeout == 0 {
		h.Timeout = 5 * time.Second
	}
	cfg := &config.Config{Workdir: t.TempDir()}
	cfg.Hooks = h
	return New(cfg, nil)
}

func shell(script string) config.Hook {
	return config.Hook{Command: "sh", Args: []string{"-c", script}}
}

// TestFullLifecycleEventsAreRegistered guards the expanded hook surface: every
// event a client can bind must be both advertised and dispatchable. A missing
// entry here silently turns a configured hook into a no-op.
func TestFullLifecycleEventsAreRegistered(t *testing.T) {
	want := []string{
		PreToolUse, PostToolUse, PostToolUseFailure, PostToolBatch,
		PermissionRequest, SessionStart, SessionEnd, UserPromptSubmit,
		PreCompact, PostCompact, SubagentStart, SubagentStop, Stop,
		StopFailure, Notification,
	}
	seen := map[string]bool{}
	for _, e := range Events {
		seen[e] = true
	}
	for _, e := range want {
		if !seen[e] {
			t.Errorf("event %q missing from Events", e)
		}
	}
}

func TestConfigResolvesEveryEvent(t *testing.T) {
	cmd := shell("true")
	h := config.Hooks{
		Enabled:            true,
		PostToolUseFailure: []config.Hook{cmd},
		PostToolBatch:      []config.Hook{cmd},
		PermissionRequest:  []config.Hook{cmd},
		SessionEnd:         []config.Hook{cmd},
		PreCompact:         []config.Hook{cmd},
		PostCompact:        []config.Hook{cmd},
		SubagentStart:      []config.Hook{cmd},
		SubagentStop:       []config.Hook{cmd},
		Stop:               []config.Hook{cmd},
		StopFailure:        []config.Hook{cmd},
		Notification:       []config.Hook{cmd},
	}
	for _, event := range []string{
		PostToolUseFailure, PostToolBatch, PermissionRequest, SessionEnd,
		PreCompact, PostCompact, SubagentStart, SubagentStop, Stop, StopFailure, Notification,
	} {
		if got := h.For(event); len(got) != 1 || got[0].Event != event {
			t.Errorf("For(%q) = %+v, want one hook tagged with the event", event, got)
		}
	}
}

func TestExitTwoBlocks(t *testing.T) {
	r := runner(t, config.Hooks{PreToolUse: []config.Hook{
		{Command: "sh", Args: []string{"-c", "echo refused >&2; exit 2"}},
	}})
	v := r.Run(context.Background(), PreToolUse, Payload{Tool: "edit"})
	if !v.Block {
		t.Fatalf("expected a block, got %+v", v)
	}
	if v.Reason != "refused" {
		t.Fatalf("reason: %q", v.Reason)
	}
}

func TestZeroGivesNotesAndNonZeroWarns(t *testing.T) {
	r := runner(t, config.Hooks{PostToolUse: []config.Hook{
		shell("echo looked at it"),
		shell("echo noisy >&2; exit 1"),
	}})
	v := r.Run(context.Background(), PostToolUse, Payload{Tool: "edit"})
	if v.Block {
		t.Fatal("post hook cannot block")
	}
	if len(v.Notes) != 2 {
		t.Fatalf("notes: %+v", v.Notes)
	}
	if v.Notes[0] != "looked at it" {
		t.Fatalf("stdout note: %q", v.Notes[0])
	}
	if !strings.Contains(v.Notes[1], "exited 1") || !strings.Contains(v.Notes[1], "noisy") {
		t.Fatalf("nonzero note: %q", v.Notes[1])
	}
}

func TestMatcher(t *testing.T) {
	r := runner(t, config.Hooks{PreToolUse: []config.Hook{
		func() config.Hook {
			h := shell("echo refused >&2; exit 2")
			h.Matcher = "edit,write"
			return h
		}(),
		func() config.Hook {
			h := shell("echo rm refusing >&2; exit 2")
			h.Matcher = "^shell$"
			return h
		}(),
	}})
	if v := r.Run(context.Background(), PreToolUse, Payload{Tool: "read"}); v.Block {
		t.Fatal("a matcher for other tools blocked read")
	}
	if v := r.Run(context.Background(), PreToolUse, Payload{Tool: "write"}); !v.Block || v.Reason != "refused" {
		t.Fatalf("comma list: %+v", v)
	}
	if v := r.Run(context.Background(), PreToolUse, Payload{Tool: "shell"}); !v.Block || v.Reason != "rm refusing" {
		t.Fatalf("regex: %+v", v)
	}
	// A tool-scoped hook must not fire for an event that has no tool.
	if v := r.Run(context.Background(), SessionStart, Payload{}); v.Block || len(v.Notes) > 0 {
		t.Fatalf("session start: %+v", v)
	}
}

func TestStdinCarriesThePayload(t *testing.T) {
	r := runner(t, config.Hooks{PreToolUse: []config.Hook{
		shell(`cat`),
	}})
	v := r.Run(context.Background(), PreToolUse, Payload{
		SessionID: "ses_1", Tool: "edit", Input: `{"path":"a.go"}`, Workdir: "/tmp/x",
	})
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], `"sessionID":"ses_1"`) ||
		!strings.Contains(v.Notes[0], `"tool":"edit"`) {
		t.Fatalf("stdin: %+v", v.Notes)
	}
}

func TestSecretsAreNotPassedThrough(t *testing.T) {
	t.Setenv("COPHER_API_KEY", "super-secret")
	t.Setenv("OPENAI_API_KEY", "super-secret")
	r := runner(t, config.Hooks{UserPromptSubmit: []config.Hook{
		shell(`printenv COPHER_API_KEY OPENAI_API_KEY; printenv PATH >/dev/null && echo has-path`),
	}})
	v := r.Run(context.Background(), UserPromptSubmit, Payload{Prompt: "hi"})
	joined := strings.Join(v.Notes, "\n")
	if strings.Contains(joined, "super-secret") {
		t.Fatalf("an api key reached the hook: %q", joined)
	}
	if !strings.Contains(joined, "has-path") {
		t.Fatalf("PATH should still be available: %q", joined)
	}
}

func TestTimeoutIsAWarningOnly(t *testing.T) {
	h := shell("sleep 2")
	h.TimeoutText = "20ms"
	h.Timeout = 20 * time.Millisecond
	r := runner(t, config.Hooks{PreToolUse: []config.Hook{h}})
	start := time.Now()
	v := r.Run(context.Background(), PreToolUse, Payload{Tool: "edit"})
	if time.Since(start) > time.Second {
		t.Fatalf("timeout not applied: %s", time.Since(start))
	}
	if v.Block {
		t.Fatal("a slow hook must not block the tool")
	}
}

func TestBrokenCommandIsIgnored(t *testing.T) {
	r := runner(t, config.Hooks{PreToolUse: []config.Hook{
		{Command: "/nonexistent/copher-hook"},
	}})
	if v := r.Run(context.Background(), PreToolUse, Payload{Tool: "edit"}); v.Block || len(v.Notes) > 0 {
		t.Fatalf("broken hook changed the run: %+v", v)
	}
}

func TestDisabled(t *testing.T) {
	cfg := &config.Config{}
	r := New(cfg, nil)
	if r.Enabled() {
		t.Fatal("no hooks configured")
	}
	cfg.Hooks = config.Hooks{PreToolUse: []config.Hook{shell("exit 2")}}
	if r.Enabled() {
		t.Fatal("hooks must stay off unless enabled")
	}
	cfg.Hooks.Enabled = true
	if !r.Enabled() {
		t.Fatal("enabled hooks were not detected")
	}
	var nilRunner *Runner
	if nilRunner.Enabled() {
		t.Fatal("nil runner must report disabled")
	}
	if v := nilRunner.Run(context.Background(), PreToolUse, Payload{}); v.Block {
		t.Fatal("nil runner blocked")
	}
}
