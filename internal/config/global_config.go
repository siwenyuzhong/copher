package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"copher/internal/core"
)

// This file is the one way anything in this package rewrites the machine-owned global JSON
// config. Every writer here is the same three steps — read the file, fold one entry into
// what came back, write the whole thing out — and the middle step is exactly where two
// processes lose each other's work: the TUI's /connect and a browser's models page can both
// read a file that does not yet hold the other's provider, and whichever writes last leaves a
// file with one provider fewer. So the read and the write are one critical section, and the
// write is the atomic one.
//
// The hand-authored .jsonc files are never reached from here: they carry comments, and a
// rewrite through a map would flatten both.

// readGlobalJSON reads the machine-owned global config into a mutable map, keeping every key
// this writer does not understand. A file that is not there is an empty document, which is
// what a first write of either kind has always meant.
func readGlobalJSON(path string) (map[string]any, error) {
	data := map[string]any{}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return data, nil
	}
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return data, nil
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("existing config %s is not valid JSON: %w", path, err)
	}
	return data, nil
}

// writeGlobalJSON replaces the file atomically at 0600: it holds sealed provider keys and
// sealed remote passphrases, and a world-readable file of those is a leak whether or not
// anything can unlock them.
func writeGlobalJSON(path string, data map[string]any) error {
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	return core.AtomicWrite(path, append(out, '\n'), 0o600, 0o700)
}

// updateGlobalJSON holds the lock across the read and the write, so a second process either
// waits for this one or reports that waiting would take too long — it never folds two edits
// into one file by both starting from the same old contents.
//
// mutate returns keep=false to leave the file untouched, which is how a delete that found
// nothing there stays the no-op it has always been; that answer comes back out of here, since
// the two callers that delete report it as their own "was anything removed".
func updateGlobalJSON(path string, mutate func(data map[string]any) (keep bool, err error)) (bool, error) {
	// The directory comes first because the lock sits beside the file it protects, and a
	// lock that cannot be created reads as a stuck writer rather than as a config that has
	// not been written yet. The mode is the one this file has always had: it holds sealed
	// keys and sealed passphrases.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	written := false
	err := core.WithLock(path, func() error {
		data, err := readGlobalJSON(path)
		if err != nil {
			return err
		}
		keep, err := mutate(data)
		if err != nil || !keep {
			return err
		}
		if err := writeGlobalJSON(path, data); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

// SaveFeedbackConsent persists the user-facing consent switch together with the
// enabled gate in the global JSON config. One toggle in settings must be enough:
// leaving enabled as a separate compile-time default made the UI switch look
// broken on a fresh install (consent on, but the send button stayed disabled).
// The endpoint and redact policy stay out of this writer — they are operator
// policy, not something a settings toggle should silently overwrite. The in-memory
// config is updated too, so the current process sees the new value without restart.
func SaveFeedbackConsent(cfg *Config, consent bool) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("feedback: nil config")
	}
	path, err := GlobalProviderConfigPath()
	if err != nil {
		return "", err
	}
	_, err = updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		feedback, ok := data["feedback"].(map[string]any)
		if !ok {
			if _, present := data["feedback"]; present {
				return false, fmt.Errorf("feedback config must be an object")
			}
			feedback = map[string]any{}
		}
		feedback["consent"] = consent
		feedback["enabled"] = consent
		data["feedback"] = feedback
		return true, nil
	})
	if err != nil {
		return "", err
	}
	cfg.Feedback.Consent = consent
	cfg.Feedback.Enabled = consent
	return path, nil
}

// providersOf reads the top-level providers object out of a document, refusing a shape this
// writer cannot merge into: a providers key that is not an object came from somewhere that
// disagrees about the format, and replacing it wholesale would be a quiet way to lose
// whatever it holds. The remote side has said as much about its own key for the same reason.
func providersOf(data map[string]any, path string) (map[string]any, error) {
	raw, ok := data["providers"]
	if !ok || raw == nil {
		return map[string]any{}, nil
	}
	providers, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s 里 providers 不是一个对象，无法合并修改，请手动编辑该文件", path)
	}
	return providers, nil
}
