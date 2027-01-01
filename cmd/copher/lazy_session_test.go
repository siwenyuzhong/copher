package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/core"
)

// Opening copher, switching models, arming a mode and typing /new is a
// window that asked nothing — none of it may leave a row behind, because
// that is how /sessions filled up with empty histories. The conversation
// appears with the first prompt, carrying the deferred choices.
func TestSessionIsCreatedByFirstPrompt(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "copher.db")
	t.Setenv("COPHER_DB", db)
	cfg := config.Default()
	cfg.Workdir = dir
	a, err := app.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	count := func() int {
		list, _, err := a.Sessions.List(ctx, "", "", 100, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	before := count()

	m := newFullModel(a, "", dir, db, "warn")
	m.width, m.height = 80, 24
	m.ready = true
	if m.sid != "" {
		t.Fatal("a fresh window must own no session")
	}
	m.runCommand("/new")
	if m.sid != "" {
		t.Fatal("/new must not create a row either")
	}
	m.runCommand("/model fake/echo")
	// A typo'd mode must be refused while deferred, not parked in the window
	// to leak into the created row where no policy preset matches it.
	m.runCommand("/mode ask")
	if len(m.messages) == 0 || !strings.Contains(m.messages[len(m.messages)-1].body, "unknown mode") {
		t.Fatalf("an invalid mode parked silently: %+v", m.messages)
	}
	m.runCommand("/mode acceptEdits")
	if m.model != "fake/echo" || m.mode != core.ModeAccept {
		t.Fatalf("the deferred choices were not kept: %q %q", m.model, m.mode)
	}
	if got := count(); got != before {
		t.Fatalf("empty sessions leaked into the list: %d vs %d", got, before)
	}

	// The first prompt materialises it, mode and model and all.
	if err := m.ensureSession(); err != nil {
		t.Fatal(err)
	}
	if m.sid == "" {
		t.Fatal("ensureSession created nothing")
	}
	if err := m.ensureSession(); err != nil || m.sid == "" {
		t.Fatal("ensureSession is not idempotent")
	}
	act, err := a.Sessions.Get(ctx, m.sid)
	if err != nil {
		t.Fatal(err)
	}
	meta := act.Meta()
	if meta.Model != "fake/echo" || meta.Mode != core.ModeAccept || meta.Agent != cfg.DefaultAgent {
		t.Fatalf("the deferred intent did not reach the row: %+v", meta)
	}
	if got := count(); got != before+1 {
		t.Fatalf("the list holds %d rows, want exactly one more", got)
	}

	m.mode = core.ModeFull
	if chip, _ := modeChip(m.mode, nextMode(m.mode)); !strings.Contains(chip, "FULL") {
		t.Fatalf("fullAccess chip = %q", chip)
	}
	for _, tc := range []struct{ mode, next string }{
		{core.ModeDefault, core.ModeAccept},
		{core.ModeAccept, core.ModeBypass},
		{core.ModeBypass, core.ModeFull},
		{core.ModeFull, core.ModePlan},
		{core.ModePlan, core.ModeDefault},
	} {
		if got := nextMode(tc.mode); got != tc.next {
			t.Errorf("nextMode(%q) = %q, want %q", tc.mode, got, tc.next)
		}
	}

	// /undo before anything exists stays a note, not a store error.
	m.sid = ""
	m.runCommand("/undo")
	if m.status.text == "" || !strings.Contains(m.status.text, "还没有对话") {
		t.Fatalf("/undo on an empty window did not stay a note: %q", m.status.text)
	}
}
