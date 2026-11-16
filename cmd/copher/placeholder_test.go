package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The composer's empty-state hint must appear exactly once, and only while the
// input is empty. It does — the duplicate the user saw was the frame torn by a
// log line written to stderr mid-render (see TestScreenSafeLogger). This pins
// the render down so that explanation stays true.
func TestPlaceholderShowsOnceAndOnlyWhenEmpty(t *testing.T) {
	m := overlayModel(t)
	for _, tc := range []struct {
		value string
		want  int
	}{{"", 1}, {"h", 0}, {"hello", 0}, {"two\nlines", 0}, {"/jobs list", 0}} {
		m.textarea.SetValue(tc.value)
		view := ansi.Strip(m.View())
		if n := strings.Count(view, "Ask anything"); n != tc.want {
			t.Errorf("value %q: placeholder appears %d times, want %d", tc.value, n, tc.want)
		}
	}
}

// The full-screen interface keeps its logs out of the terminal: every line,
// including package-level slog calls without an injected logger, goes to
// copher.log beside the database. A stderr write mid-frame is what smeared
// ghost composer rows and time=... lines across the screen.
func TestScreenSafeLoggerWritesToStateFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COPHER_DB", filepath.Join(dir, "copher.db"))
	prev := slog.Default()
	defer slog.SetDefault(prev)

	log, closeLog := screenSafeLogger("info")
	log.Warn("automatic title failed", "session", "ses_ghost")
	slog.Info("job: reclaimed a lease")
	closeLog()

	b, err := os.ReadFile(filepath.Join(dir, "copher.log"))
	if err != nil {
		t.Fatalf("the log file was not written: %v", err)
	}
	s := string(b)
	for _, want := range []string{"level=WARN", "automatic title failed", "level=INFO", "reclaimed a lease"} {
		if !strings.Contains(s, want) {
			t.Fatalf("%q missing from copher.log:\n%s", want, s)
		}
	}
}
