package main

import (
	"context"
	"path/filepath"
	"testing"

	"copher/internal/app"
	"copher/internal/config"
	"copher/internal/session"
)

// The picker has to outlive the process: what it writes is what the next start
// reads, and what the next /new session is seeded with.
func TestRecordModelSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COPHER_DB", filepath.Join(dir, "copher.db"))

	cfg := config.Default()
	cfg.Workdir = dir
	cfg.Model = "fake/echo"
	for name, ag := range cfg.Agents {
		if ag.Model == "" {
			ag.Model = cfg.Model
		}
		cfg.Agents[name] = ag
	}
	a, err := app.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()

	first, err := a.Sessions.Create(ctx, session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}
	m := newFullModel(a, first.ID, dir, first.ID, "warn")
	if m.model != "fake/echo" {
		t.Fatalf("start model = %q, want the configured one", m.model)
	}

	m.recordModel("fake/another")
	if got := readLastModel(app.StateDir()); got != "fake/another" {
		t.Fatalf("state file holds %q, want the picked model", got)
	}
	if a.Cfg.Model != "fake/another" {
		t.Fatalf("cfg.Model = %q, want the picked model so /new inherits it", a.Cfg.Model)
	}

	// A restart reads the state file back into cfg.Model before it creates the
	// session the interface is built on, which is what tuiFull does.
	if lm := readLastModel(app.StateDir()); lm != "" {
		cfg.Model = lm
	}
	second, err := a.Sessions.Create(ctx, session.CreateInput{Agent: cfg.DefaultAgent, Model: cfg.Model})
	if err != nil {
		t.Fatal(err)
	}
	if got := newFullModel(a, second.ID, dir, "", "warn").model; got != "fake/another" {
		t.Fatalf("after a restart the model is %q, want the remembered pick", got)
	}
}
