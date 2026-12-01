package session_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"copher/internal/config"
	"copher/internal/core"
	"copher/internal/session"
	"copher/internal/store"
)

// The TUI called SetMode from inside bubbletea's Update, which owns the event
// loop: whatever these numbers say is how long the whole interface is frozen on a
// mode switch. They are benchmarks rather than assertions because the honest claim
// is "this is the cost", not "this is free".

func newBenchEnv(b *testing.B) (*session.Manager, store.Store, string) {
	b.Helper()
	dir := b.TempDir()
	// Benchmarks have no t.Setenv, so the environment is set for real here; the
	// cleanup puts it back because these paths decide where config.Load looks.
	old := []string{os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME"), os.Getenv("XDG_DATA_HOME"), os.Getenv("COPHER_MODEL")}
	b.Cleanup(func() {
		for i, kv := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "COPHER_MODEL"} {
			if old[i] == "" {
				os.Unsetenv(kv)
				continue
			}
			os.Setenv(kv, old[i])
		}
	})
	os.Setenv("HOME", dir)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	os.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	os.Setenv("COPHER_MODEL", "")

	cfg, err := config.Load(dir)
	if err != nil {
		b.Fatal(err)
	}
	st, err := store.OpenSQLite(filepath.Join(dir, "test.db"))
	if err != nil {
		b.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := session.NewManager(st, cfg, log)
	b.Cleanup(func() { mgr.Close(); st.Close() })
	return mgr, st, dir
}

func benchActor(b *testing.B, mgr *session.Manager, mode string) *session.Actor {
	b.Helper()
	ctx := context.Background()
	meta, err := mgr.Create(ctx, session.CreateInput{Title: "bench", Mode: mode})
	if err != nil {
		b.Fatal(err)
	}
	a, err := mgr.Get(ctx, meta.ID)
	if err != nil {
		b.Fatal(err)
	}
	return a
}

func BenchmarkSetModeCycling(b *testing.B) {
	mgr, _, _ := newBenchEnv(b)
	ctx := context.Background()
	a := benchActor(b, mgr, core.ModeDefault)
	modes := []string{core.ModeDefault, core.ModeAccept, core.ModeBypass, core.ModeFull, core.ModePlan}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := a.SetMode(ctx, modes[i%len(modes)]); err != nil {
			b.Fatal(err)
		}
	}
}

// The no-op case: setting the mode the session already has. The early return lives
// behind the lock, so anything paid before it is paid again on every press.
func BenchmarkSetModeSame(b *testing.B) {
	mgr, _, _ := newBenchEnv(b)
	ctx := context.Background()
	a := benchActor(b, mgr, core.ModeAccept)
	if err := a.SetMode(ctx, core.ModeAccept); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := a.SetMode(ctx, core.ModeAccept); err != nil {
			b.Fatal(err)
		}
	}
}

// Get is the call every keypress makes before it touches the session.
func BenchmarkSessionGetHot(b *testing.B) {
	mgr, _, _ := newBenchEnv(b)
	ctx := context.Background()
	a := benchActor(b, mgr, core.ModeDefault)
	id := a.Meta().ID

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := mgr.Get(ctx, id); err != nil {
			b.Fatal(err)
		}
	}
}

// The durable event write a mode switch performs while holding the actor's publish
// lock, which the streaming path contends for during a turn.
func BenchmarkDurableSave(b *testing.B) {
	mgr, _, _ := newBenchEnv(b)
	a := benchActor(b, mgr, core.ModeDefault)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.Save(core.EvSessionUpdated, a.Meta())
	}
}
