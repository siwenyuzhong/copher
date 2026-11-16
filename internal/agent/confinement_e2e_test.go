package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"copher/internal/core"
	"copher/internal/session"
)

// TestSessionRootBoundsTheTools is the promise a private checkout lives on. A
// delegated child that was handed a copy of the repository has to be unable to name
// the original with an absolute path: without a root of its own it stands in the copy
// and writes through into the caller's files, and the patch it hands back describes
// work that never happened.
func TestSessionRootBoundsTheTools(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	private := filepath.Join(h.cfg.Root, "copy")
	if err := os.MkdirAll(private, 0o755); err != nil {
		t.Fatal(err)
	}
	caller := filepath.Join(h.cfg.Root, "callers.txt")
	if err := os.WriteFile(caller, []byte("the caller's own\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var asked []string
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		mu.Lock()
		asked = append(asked, req.Action+" "+strings.Join(req.Resources, " "))
		mu.Unlock()
		if req.Action == "external_directory" {
			return core.DecisionReject
		}
		return core.DecisionOnce
	})

	meta, err := h.mgr.Create(ctx, session.CreateInput{
		Title: "confined", Location: private, SandboxRoot: private, Mode: core.ModeAccept,
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	idle := func() {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := a.WaitIdle(wctx); err != nil {
			t.Fatal(err)
		}
	}

	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] write {"path":"` + caller + `","content":"through the wall"}`}); err != nil {
		t.Fatal(err)
	}
	idle()
	if got := readStr(t, caller); got != "the caller's own\n" {
		t.Fatalf("the session wrote into the tree it is confined away from: %q", got)
	}
	mu.Lock()
	external := []string{}
	for _, q := range asked {
		if strings.HasPrefix(q, "external_directory") {
			external = append(external, q)
		}
	}
	mu.Unlock()
	if len(external) != 1 || !strings.Contains(external[0], caller) {
		t.Fatalf("writing outside the session's own root did not ask for that path: %q", external)
	}

	// The confinement is a boundary, not a lockout: the same session writes freely
	// inside the directory it was given.
	mu.Lock()
	asked = nil
	mu.Unlock()
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] write {"path":"mine.txt","content":"the child's own"}`}); err != nil {
		t.Fatal(err)
	}
	idle()
	if got := readStr(t, filepath.Join(private, "mine.txt")); got != "the child's own" {
		t.Fatalf("the session could not write inside its own root: %q", got)
	}
	mu.Lock()
	inside := append([]string(nil), asked...)
	mu.Unlock()
	if len(inside) != 0 {
		t.Fatalf("a write inside the session's root was asked about: %q", inside)
	}
}

// A session that was never given a root answers to the workspace, which is what every
// session a person opens works under.
func TestSessionWithoutARootUsesTheWorkspace(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var asked []string
	var mu sync.Mutex
	h.mgr.SetAutoDecision(func(req core.PermissionRequest) core.Decision {
		mu.Lock()
		asked = append(asked, req.Action)
		mu.Unlock()
		return core.DecisionOnce
	})
	meta, err := h.mgr.Create(ctx, session.CreateInput{Title: "plain", Location: h.cfg.Root})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.mgr.Get(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(ctx, core.Prompt{Text: `[[tool]] write {"path":"in-the-workspace.txt","content":"ours"}`}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := a.WaitIdle(wctx); err != nil {
		t.Fatal(err)
	}
	if got := readStr(t, filepath.Join(h.cfg.Root, "in-the-workspace.txt")); got != "ours" {
		t.Fatalf("the plain session could not write its workspace: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, action := range asked {
		if action == "external_directory" {
			t.Fatal("a session with no root of its own was asked about a file in its workspace")
		}
	}
}
