package config

import (
	"fmt"
	"os"
	"path/filepath"

	"copher/internal/core"
	"copher/internal/secret"
)

// The writers below own one file: the user-level JSON config that /connect and the
// desktop panel edit. The .jsonc variants are hand-authored and commented, and rewriting
// them here would flatten both, so a model that is not in this file reports itself as
// unremovable rather than being deleted from elsewhere.
//
// Both writers go through updateGlobalJSON, which is where the lock and the atomic
// replacement live: three surfaces edit this file — this package, the TUI, and the
// browser's models page — and two of them folding their own merge into the same old copy is
// how one provider disappears without an error anywhere.

// GlobalProviderConfigPath returns the user-level JSON config path that /connect writes.
func GlobalProviderConfigPath() (string, error) {
	dir, ok := core.UserConfigRoot()
	if !ok {
		return "", fmt.Errorf("cannot resolve config directory")
	}
	return filepath.Join(dir, "copher.json"), nil
}

// RemoveModel deletes one model from the global JSON config that /connect writes,
// taking the provider entry with it once its last model is gone. It reports false
// when the entry is not in that file: a model can equally come from a hand-authored
// .jsonc — whose comments this writer would destroy — from a project config, or from
// an API key in the environment.
func RemoveModel(pid, modelID string) (path string, removed bool, err error) {
	path, err = GlobalProviderConfigPath()
	if err != nil {
		return path, false, err
	}
	removed, err = updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		providers, err := providersOf(data, path)
		if err != nil {
			return false, err
		}
		entry, ok := providers[pid].(map[string]any)
		if !ok {
			return false, nil
		}
		models, _ := entry["models"].([]any)
		keep := make([]any, 0, len(models))
		for _, mv := range models {
			mm, ok := mv.(map[string]any)
			if !ok {
				keep = append(keep, mv)
				continue
			}
			if id, _ := mm["id"].(string); id == modelID {
				continue
			}
			keep = append(keep, mv)
		}
		if len(keep) == len(models) {
			return false, nil
		}
		if len(keep) == 0 {
			delete(providers, pid)
		} else {
			entry["models"] = keep
		}
		data["providers"] = providers
		return true, nil
	})
	if err != nil {
		return path, false, err
	}
	return path, removed, nil
}

// ShadowedByJSONC reports the first hand-authored config for dir that also declares
// this model, and whether any does. It exists because a delete from the file this
// program owns is not a delete when a commented file declares the same model: the next
// load merges it back. A broken or unreadable .jsonc is left alone rather than guessed
// about — its owner will hear about it from the load itself.
func ShadowedByJSONC(dir, pid, modelID string) (path string, found bool) {
	for _, p := range HandAuthoredConfigFiles(dir) {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		m, err := parseJSONC(raw)
		if err != nil {
			continue
		}
		if fileDeclaresModel(m, pid, modelID) {
			return p, true
		}
	}
	return "", false
}

// fileDeclaresModel looks for providers[pid].models carrying this id, in both the object
// form the writers produce and the bare string a person may type.
func fileDeclaresModel(m map[string]any, pid, modelID string) bool {
	providers, _ := m["providers"].(map[string]any)
	entry, _ := providers[pid].(map[string]any)
	list, _ := entry["models"].([]any)
	for _, mv := range list {
		switch v := mv.(type) {
		case map[string]any:
			if id, _ := v["id"].(string); id == modelID {
				return true
			}
		case string:
			if v == modelID {
				return true
			}
		}
	}
	return false
}

// GlobalProviderKind reports the "type" the global JSON config gives a provider,
// and whether that provider appears in that file at all. A caller that rewrites a
// whole provider entry needs to know it is not about to replace an entry written by
// hand for a different protocol.
func GlobalProviderKind(pid string) (kind string, configured bool, err error) {
	path, err := GlobalProviderConfigPath()
	if err != nil {
		return "", false, err
	}
	data, err := readGlobalJSON(path)
	if err != nil {
		return "", false, err
	}
	providers, err := providersOf(data, path)
	if err != nil {
		return "", false, err
	}
	entry, ok := providers[pid].(map[string]any)
	if !ok {
		return "", false, nil
	}
	kind, _ = entry["type"].(string)
	return kind, true, nil
}

// SaveProvider merges an OpenAI-compatible provider into the global config file,
// preserving everything already present. stateDir is passed in rather than
// resolved here because the secret store lives beside the database, and this
// package must not import the one that owns it.
func SaveProvider(stateDir, pid, baseURL, apiKey, modelID string) (string, error) {
	path, err := GlobalProviderConfigPath()
	if err != nil {
		return "", err
	}
	// The key is sealed before the lock is taken: reading a master key has no business
	// being the reason another process waits five seconds on a file it does not need.
	var sealed string
	if apiKey != "" {
		// The file is what a backup or a pasted config leaks, so the key goes in
		// sealed and the program unlocks it from the same state directory at load.
		s, err := secret.New(stateDir, nil).Seal(apiKey)
		if err != nil {
			return "", err
		}
		sealed = s
	}
	if _, err := updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		providers, err := providersOf(data, path)
		if err != nil {
			return false, err
		}
		entry := map[string]any{
			"type":    "openai-compatible",
			"baseURL": baseURL,
		}
		if sealed != "" {
			entry["apiKey"] = sealed
		}
		// Preserve previously configured models for this provider.
		var models []any
		if existing, ok := providers[pid].(map[string]any); ok {
			if ml, ok := existing["models"].([]any); ok {
				models = ml
			}
		}
		hasModel := false
		for _, mv := range models {
			if mm, ok := mv.(map[string]any); ok {
				if s, _ := mm["id"].(string); s == modelID {
					hasModel = true
				}
			}
		}
		if !hasModel {
			models = append(models, map[string]any{"id": modelID, "name": modelID})
		}
		entry["models"] = models

		providers[pid] = entry
		data["providers"] = providers
		return true, nil
	}); err != nil {
		return "", err
	}
	return path, nil
}
