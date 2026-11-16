package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/hooks"
	"copher/internal/session"
)

// runGlob drives one turn with the stand-in writing tool and returns the tool
// part the turn produced.
func runGlob(t *testing.T, h *harness) *core.ToolPart {
	t.Helper()
	dir := t.TempDir()
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Title: "hooks", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	h.eng.Tools().Add(writeAsGlob{dir: dir})
	a, err := h.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Prompt(ctx, core.Prompt{Text: "list files"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	for _, m := range a.Messages() {
		for _, p := range m.Parts {
			if p.Tool != nil {
				return p.Tool
			}
		}
	}
	return nil
}

func hookShell(script string) config.Hook {
	return config.Hook{Command: "sh", Args: []string{"-c", script}}
}

// A PreToolUse hook refusing with exit 2 stops the call before the user is asked
// to approve it, and the reason reaches the model as the tool error.
func TestHookBlocksTool(t *testing.T) {
	h := newHarness(t)
	h.cfg.Hooks = config.Hooks{
		Enabled: true,
		PreToolUse: []config.Hook{
			func() config.Hook {
				hk := hookShell("echo no globbing >&2; exit 2")
				hk.Matcher = "glob"
				return hk
			}(),
		},
	}
	h.eng.SetHooks(hooks.New(h.cfg, nil))
	tp := runGlob(t, h)
	if tp == nil {
		t.Fatal("no tool part")
	}
	if tp.State != core.StateError || !strings.Contains(tp.Error, "blocked by hook: no globbing") {
		t.Fatalf("hook did not block: %+v", tp)
	}
}

// A hook that allows the call can still add context: its stdout is appended to
// the tool output the model reads.
func TestHookAnnotatesTool(t *testing.T) {
	h := newHarness(t)
	note := hookShell("echo looked at it")
	note.Matcher = "glob,edit"
	post := hookShell("echo after the fact")
	post.Matcher = "^glob$"
	h.cfg.Hooks = config.Hooks{Enabled: true, PreToolUse: []config.Hook{note}, PostToolUse: []config.Hook{post}}
	h.eng.SetHooks(hooks.New(h.cfg, nil))
	tp := runGlob(t, h)
	if tp == nil || tp.State != core.StateDone {
		t.Fatalf("call did not succeed: %+v", tp)
	}
	if !strings.Contains(tp.Output, "touched") || !strings.Contains(tp.Output, "looked at it") ||
		!strings.Contains(tp.Output, "after the fact") {
		t.Fatalf("hook notes missing from output: %q", tp.Output)
	}
}

// A UserPromptSubmit hook refusing the prompt leaves nothing behind: no message,
// no turn.
func TestHookBlocksPrompt(t *testing.T) {
	h := newHarness(t)
	blocked := hookShell("echo not today >&2; exit 2")
	h.cfg.Hooks = config.Hooks{Enabled: true, UserPromptSubmit: []config.Hook{blocked}}
	h.eng.SetHooks(hooks.New(h.cfg, nil))
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Title: "hooks"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Prompt(ctx, core.Prompt{Text: "list files"}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if len(a.Messages()) != 0 {
		t.Fatalf("a blocked prompt was persisted: %+v", a.Messages())
	}
}
