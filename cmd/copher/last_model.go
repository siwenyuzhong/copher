package main

import (
	"os"
	"path/filepath"
	"strings"

	"copher/internal/core"
)

// lastModelPath is the state file beside the database that remembers the model
// the user last picked. It is deliberately not the config file: rewriting a
// hand-authored JSONC config would drop its comments.
func lastModelPath(stateDir string) string {
	return filepath.Join(stateDir, "last_model")
}

// readLastModel returns the remembered model, or "" when there is nothing usable.
// A missing or corrupt file must not stop the TUI from starting.
func readLastModel(stateDir string) string {
	raw, err := os.ReadFile(lastModelPath(stateDir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// saveLastModel records the remembered model. It is best-effort UI state, so a
// failed write only costs the next restart its value.
func saveLastModel(stateDir, model string) {
	if stateDir == "" || model == "" {
		return
	}
	// Atomic rather than a fixed "last_model.tmp" rename: the temp name is random
	// and the file is synced before it is put in place, so a concurrent writer or a
	// crash cannot leave the next restart reading someone else's bytes.
	_ = core.AtomicWrite(lastModelPath(stateDir), []byte(model+"\n"), 0o600, 0o700)
}
