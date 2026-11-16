package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeAndLoad puts one JSONC file where Load will find it. The user-level
// config is fenced off first: Load also reads $XDG_CONFIG_HOME/copher, and
// whatever sits there on this machine is somebody's real servers and provider
// keys — a test that asserts "nothing is declared by default" must not believe
// the laptop it runs on.
func writeAndLoad(t *testing.T, body string) *Config {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg-none"))
	if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestShellDefaults(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if got := cfg.Shell.RunWait(); got != 30*time.Second {
		t.Fatalf("RunWait = %v", got)
	}
	if cfg.Shell.Sandbox != "off" || cfg.Shell.MaxSessions != 8 || cfg.Shell.MaxTerminals != 4 {
		t.Fatalf("shell = %+v", cfg.Shell)
	}
	if cfg.Shell.SessionOutputBytes != 1<<20 {
		t.Fatalf("SessionOutputBytes = %d", cfg.Shell.SessionOutputBytes)
	}
	// An unset interpreter is the platform default, not a shell chosen by luck.
	if cfg.Shell.Interpreter != "" {
		t.Fatalf("Interpreter = %q", cfg.Shell.Interpreter)
	}
}

func TestShellSectionIsLayered(t *testing.T) {
	cfg := writeAndLoad(t, `{"shell":{"interpreter":"/bin/bash","sandbox":"strict",
		"sandboxAllowNetwork":true,"maxSessions":2,"maxTerminals":1,
		"sessionOutputBytes":512,"sessionWait":"45s"}}`)
	if cfg.Shell.Interpreter != "/bin/bash" || cfg.Shell.Sandbox != "strict" || !cfg.Shell.SandboxAllowNetwork {
		t.Fatalf("shell = %+v", cfg.Shell)
	}
	if cfg.Shell.MaxSessions != 2 || cfg.Shell.MaxTerminals != 1 || cfg.Shell.SessionOutputBytes != 512 {
		t.Fatalf("shell = %+v", cfg.Shell)
	}
	if got := cfg.Shell.RunWait(); got != 45*time.Second {
		t.Fatalf("RunWait = %v", got)
	}
}

func TestShellRejectsWhatItCannotDo(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, ".copher", "config.json")
	// A mode nobody implemented would look like confinement while running the command
	// free, so the name has to fail at load.
	if err := os.WriteFile(p, []byte(`{"shell":{"sandbox":"paranoid"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "shell.sandbox") {
		t.Fatalf("err = %v", err)
	}
	if err := os.WriteFile(p, []byte(`{"shell":{"sessionWait":"soon"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "shell.sessionWait") {
		t.Fatalf("err = %v", err)
	}
}

func TestShellLimitsFallBackRatherThanVanishing(t *testing.T) {
	// Zero would mean no shells at all, which reads as a broken tool rather than as
	// a configuration mistake.
	cfg := writeAndLoad(t, `{"shell":{"maxSessions":0,"maxTerminals":0,"sessionOutputBytes":0}}`)
	if cfg.Shell.MaxSessions != 8 || cfg.Shell.MaxTerminals != 4 || cfg.Shell.SessionOutputBytes != 1<<20 {
		t.Fatalf("shell = %+v", cfg.Shell)
	}
}
