package agent_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// The live subagent feed exists only while events stream. A person who reopens
// the app still needs a way into the child's transcript, so the tool card on the
// durable parent message must carry the session id after a cold reload.
func TestSubagentSessionIDSurvivesReload(t *testing.T) {
	h := newHarness(t)
	h.eng.SetSpawner(func(context.Context, core.Session, string, string, core.SpawnOptions) (core.SpawnResult, error) {
		return core.SpawnResult{SessionID: "ses_child_persisted", Text: "child answered"}, nil
	})
	ctx := context.Background()
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "delegation"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] subagent {"agent":"explore","prompt":"look around"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}

	h.mgr.Close()
	mgr2 := session.NewManager(h.st, h.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer mgr2.Close()
	a2, err := mgr2.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found *core.SubagentRef
	for _, m := range a2.Messages() {
		for _, p := range m.Parts {
			if p.Type == core.PartTool && p.Tool != nil && p.Tool.Name == "subagent" {
				if len(p.Tool.Subagents) > 0 {
					ref := p.Tool.Subagents[0]
					found = &ref
				}
			}
		}
	}
	if found == nil || found.SessionID != "ses_child_persisted" {
		t.Fatalf("the durable tool card lost the child session: %+v", found)
	}
}
