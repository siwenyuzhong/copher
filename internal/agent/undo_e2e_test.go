package agent_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/tool"
	"copher/internal/undo"
)

// writeAsGlob stands in for a writing tool: the offline provider only knows how to
// call glob, so replacing glob with a tool that declares the "edit" action drives
// the undo journal through the real turn loop.
type writeAsGlob struct{ dir string }

func (writeAsGlob) Name() string        { return "glob" }
func (writeAsGlob) Description() string { return "test stand-in" }
func (writeAsGlob) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"}}}`)
}
func (writeAsGlob) Mutating() bool { return true }
func (w writeAsGlob) Authorize(json.RawMessage) (string, []string, error) {
	return "edit", []string{"touched.txt"}, nil
}
func (w writeAsGlob) Execute(context.Context, *tool.Env, json.RawMessage) (tool.Result, error) {
	p := filepath.Join(w.dir, "touched.txt")
	prev, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append(prev, 'x'), 0o644); err != nil {
		return tool.Result{}, err
	}
	return tool.Result{Output: "touched"}, nil
}

// A turn's file changes are journaled, so /undo restores what the turn replaced and
// /redo replays it.
func TestTurnIsUndoable(t *testing.T) {
	h := newHarness(t)
	// The stand-in below is a mutating tool and the offline provider answers the
	// challenge by running it again, so with the acceptance gate on this turn
	// writes twice. The gate has its own tests; here the subject is the journal.
	off := false
	ag := h.cfg.Agents["build"]
	ag.Verification = &off
	ag.Review = &off
	h.cfg.Agents["build"] = ag
	dir := t.TempDir()
	p := filepath.Join(dir, "touched.txt")
	if err := os.WriteFile(p, []byte("start"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The session works in dir, which is where the tool's relative path resolves.
	meta, err := h.mgr.Create(context.Background(), session.CreateInput{Title: "undo", Location: dir})
	if err != nil {
		t.Fatal(err)
	}
	j := undo.New(h.st, h.cfg)
	h.eng.SetUndo(j)
	h.mgr.SetUndo(j)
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
	if got := readStr(t, p); got != "startx" {
		t.Fatalf("the turn did not run the tool: %q", got)
	}

	res, err := a.Undo(wctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 || readStr(t, p) != "start" {
		t.Fatalf("undo did not restore: %+v content=%q", res, readStr(t, p))
	}
	if _, err := a.Redo(wctx, false); err != nil {
		t.Fatal(err)
	}
	if readStr(t, p) != "startx" {
		t.Fatalf("redo did not replay: %q", readStr(t, p))
	}
}

func readStr(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
