package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The scheduler's catch-up defaults live in configuration because what a late tick
// owes is a property of the machine it runs on: a server that never sleeps and a
// laptop that closes over night want different answers from the same schedule.

func TestJobsCatchUpDefaultsAreApplied(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if cfg.Jobs.CatchUpDefault != "collapse" {
		t.Fatalf("an unnamed policy is the one every job written before this existed meant: %q", cfg.Jobs.CatchUpDefault)
	}
	if cfg.Jobs.MaxMissedDefault != 3 {
		t.Fatalf("MaxMissedDefault = %d", cfg.Jobs.MaxMissedDefault)
	}
	cfg = writeAndLoad(t, `{"jobs":{"catchUpDefault":"all","maxMissedDefault":10}}`)
	if cfg.Jobs.CatchUpDefault != "all" || cfg.Jobs.MaxMissedDefault != 10 {
		t.Fatalf("jobs = %+v", cfg.Jobs)
	}
	// A zero or negative budget would turn "replay at most N" into "replay nothing",
	// which is a different sentence, so the default comes back instead.
	cfg = writeAndLoad(t, `{"jobs":{"maxMissedDefault":0}}`)
	if cfg.Jobs.MaxMissedDefault != 3 {
		t.Fatalf("MaxMissedDefault = %d", cfg.Jobs.MaxMissedDefault)
	}
}

func TestJobsRejectsAPolicyItCannotRun(t *testing.T) {
	// A misspelled policy would look like a schedule that catches up while collapsing
	// every missed minute silently, so the name has to fail at load.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"jobs":{"catchUpDefault":"collpase"}}`
	if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "jobs.catchUpDefault") {
		t.Fatalf("err = %v", err)
	}
}
