package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A servers entry is either a single object or an ordered list of candidates, so
// a machine without the preferred server can still fall back to another one.
func TestLSPServerListSpelling(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `{
	  "lsp": {
	    "servers": {
	      "python": [
	        {"command": "pyright-langserver", "args": ["--stdio"], "extensions": [".py"]},
	        {"command": "jedi-language-server", "extensions": ["py"]}
	      ],
	      "mylang": {"command": "mylang-server", "extensions": [".my"]}
	    }
	  }
	}`
	if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(cfg.LSP.Servers["python"]); got != 2 {
		t.Fatalf("python candidates = %d, want 2", got)
	}
	if got := len(cfg.LSP.Servers["mylang"]); got != 1 {
		t.Fatalf("mylang candidates = %d, want 1", got)
	}
	if cfg.LSP.Servers["python"][0].Command != "pyright-langserver" {
		t.Fatalf("candidate order lost: %v", cfg.LSP.Servers["python"])
	}
}
