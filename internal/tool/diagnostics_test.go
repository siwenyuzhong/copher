package tool

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/lsp"
)

// diagConfig builds a config with the language-server layer switched the way the
// test needs it. The tests below never reach a real server: they check that the
// tool says the truth when there is nothing to ask.
func diagConfig(enabled bool) *config.Config {
	cfg := config.Default()
	cfg.LSP.Enabled = enabled
	return cfg
}

func diagCall(t *testing.T, env *Env, v any) (Result, error) {
	t.Helper()
	return (GetDiagnostics{}).Execute(context.Background(), env, multiInput(t, v))
}

func TestGetDiagnosticsNeedsAWiredManager(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &Env{Workdir: dir, Root: dir}
	if _, err := diagCall(t, env, map[string]any{"paths": []string{"a.go"}}); err == nil {
		t.Fatal("a session without a language-server manager must say so")
	}
	cfg := diagConfig(false)
	env.LSP = lsp.New(cfg)
	_, err := diagCall(t, env, map[string]any{"paths": []string{"a.go"}})
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("the refusal did not name the switch: %v", err)
	}
}

func TestGetDiagnosticsNamesWhatNoServerCovers(t *testing.T) {
	// The honest answer here matters more than a fast one: "no problems" for a
	// file type no server reads would send the model off believing the code is
	// clean.
	cfg := diagConfig(true)
	dir := t.TempDir()
	for _, name := range []string{"notes.txt", "readme.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := &Env{Workdir: dir, Root: dir, Config: cfg, LSP: lsp.New(cfg)}
	_, err := diagCall(t, env, map[string]any{"paths": []string{"notes.txt"}})
	if err == nil || !strings.Contains(err.Error(), "no language server covers") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "read the project's own build") && !strings.Contains(err.Error(), "build or test") {
		t.Fatalf("the refusal gave no fallback: %v", err)
	}
	// The same file type reached through a directory is not an error: the
	// directory simply holds nothing a server reads.
	_, err = diagCall(t, env, map[string]any{"paths": []string{"."}})
	if err == nil || !strings.Contains(err.Error(), "no files a language server reads") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetDiagnosticsBoundsTheBatch(t *testing.T) {
	cfg := diagConfig(true)
	dir := t.TempDir()
	env := &Env{Workdir: dir, Root: dir, Config: cfg, LSP: lsp.New(cfg)}
	paths := make([]string, 20)
	for i := range paths {
		paths[i] = "."
	}
	if _, err := diagCall(t, env, map[string]any{"paths": paths}); err == nil {
		t.Fatal("an oversized batch was accepted")
	}
	if action, resources, err := (GetDiagnostics{}).Authorize(multiInput(t, map[string]any{"paths": []string{"a.go"}})); err != nil || action != "read" || len(resources) != 1 {
		t.Fatalf("authorize = %q %v %v", action, resources, err)
	}
	if action, resources, err := (GetDiagnostics{}).Authorize(multiInput(t, map[string]any{})); err != nil || action != "read" || resources != nil {
		t.Fatalf("workspace-wide authorize = %q %v %v", action, resources, err)
	}
	if (GetDiagnostics{}).Mutating() {
		t.Fatal("reading a server's opinion changes nothing")
	}
}

// The eight-file budget is what keeps a directory-wide check from turning into a
// full type-check of the repository; the answer has to admit the cut.
func TestProblemsHonoursItsOwnLimits(t *testing.T) {
	cfg := diagConfig(true)
	m := lsp.New(cfg)
	if !m.Enabled() {
		t.Fatal("a config with lsp.enabled true must report itself enabled")
	}
	for ext, want := range map[string]bool{".go": true, "go": true, ".txt": false, "": false} {
		if got := m.Supports(ext); got != want {
			t.Fatalf("Supports(%q) = %v, want %v", ext, got, want)
		}
	}
	disabled := lsp.New(diagConfig(false))
	if disabled.Enabled() || disabled.Supports(".go") {
		t.Fatal("a disabled manager must claim nothing")
	}
	if text, checked := disabled.Problems(context.Background(), "/tmp", []string{"x.go"}, "Problems:"); text != "" || checked != 0 {
		t.Fatalf("a disabled manager answered %q for %d files", text, checked)
	}
}
