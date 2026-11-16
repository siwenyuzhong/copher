package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

const titlePrompt = "explain the auth middleware in this service please"

// awaitTitle waits for the model-written title to land, and reports the title seen.
func awaitTitle(t *testing.T, a *session.Actor, placeholder string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if title := a.Meta().Title; title != placeholder {
			return title
		}
		time.Sleep(20 * time.Millisecond)
	}
	return a.Meta().Title
}

func runTurn(t *testing.T, a *session.Actor, text string) {
	t.Helper()
	ctx := context.Background()
	if err := a.Prompt(ctx, core.Prompt{Text: text}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
}

// A session created without a title gets a placeholder from the prompt, then the
// real title a model writes arrives beside the turn.
func TestAutoTitleReplacesPlaceholder(t *testing.T) {
	h := newHarness(t)
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Location: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	runTurn(t, a, titlePrompt)

	placeholder := titlePrompt
	if got := awaitTitle(t, a, placeholder); got != "explain the auth middleware in this" {
		t.Fatalf("title = %q", got)
	}
	if len(a.Messages()) == 0 {
		t.Fatal("the turn left no history")
	}
}

// A title the user chose is never overwritten by the model.
func TestManualTitleIsKept(t *testing.T) {
	h := newHarness(t)
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{
		Location: t.TempDir(), Title: "已命名的会话",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(context.Background(), meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	runTurn(t, a, titlePrompt)
	time.Sleep(400 * time.Millisecond)
	if got := a.Meta().Title; got != "已命名的会话" {
		t.Fatalf("title was replaced with %q", got)
	}
}

// An unreachable small model must not cost the session its title: the request
// falls back to the model the turn is already using.
func TestTitleFallsBackToSessionModel(t *testing.T) {
	h := newHarness(t)
	h.cfg.SmallModel = "fake/missing"
	got, err := h.eng.Title(context.Background(), "refactor the payment retry loop and keep it short", "fake/echo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "refactor the payment") {
		t.Fatalf("title = %q", got)
	}
}

// A chatty model that answers with a 300-rune blob still gets a title: the
// answer is rescued to its first 40 runes — the placeholder it would have
// kept is a clipped prompt anyway.
func TestTitleRescuesRamblingAnswer(t *testing.T) {
	h := newHarness(t)
	h.cfg.SmallModel = ""
	got, err := h.eng.Title(context.Background(), strings.Repeat("话", 300), "fake/echo")
	if err != nil {
		t.Fatalf("a verbose reply should be rescued, not rejected: %v", err)
	}
	if want := strings.Repeat("话", 40); got != want {
		t.Fatalf("title = %q, want the first 40 runes", got)
	}
}
