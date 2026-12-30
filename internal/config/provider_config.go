package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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

// applyVision writes a model's visual capability. nil leaves the file alone — a
// client that never learned the field must not turn a model the table publishes as
// multimodal into a blind one — while an explicit false is written, because that is
// an operator who knows the model cannot see.
func applyVision(mm map[string]any, vision *bool) {
	if vision == nil {
		return
	}
	mm["vision"] = *vision
}

// applyProxy writes a provider's proxy. nil leaves the file alone — a client that
// never learned the field must not silently send a provider back through whatever
// HTTPS_PROXY the launch environment happens to carry — while an explicit empty
// string removes the key, which is how the panel says "back to the environment".
func applyProxy(entry map[string]any, proxy *string) {
	if proxy == nil {
		return
	}
	if v := strings.TrimSpace(*proxy); v != "" {
		entry["proxy"] = v
		return
	}
	delete(entry, "proxy")
}

// applyContext writes a model's context window. nil leaves the file alone — a
// client that never learned the field must not silently strip a window somebody
// wrote into the config by hand — while a non-nil one is written as given, and an
// explicit 0 removes the key so the catalog answers with its published table
// and default again.
func applyContext(mm map[string]any, context *int) {
	if context == nil {
		return
	}
	if *context <= 0 {
		delete(mm, "context")
		return
	}
	mm["context"] = *context
}

func proxyOf(entry map[string]any) *string {
	v, _ := entry["proxy"].(string)
	return &v
}

// StoredModel is what the edit form prefills from the global JSON config: the
// provider-level connection settings plus the per-model thinking choice and vision
// flag. APIKey comes back exactly as the file holds it — still sealed when it was
// written sealed — because only the caller holding the secret store can unlock it.
type StoredModel struct {
	BaseURL         string
	APIKey          string
	Proxy           string
	Reasoning       bool
	ReasoningEffort string
	Vision          bool
	// Context is the window the file itself wrote; nil means the file never
	// answered, which the form reads as "auto-detect" rather than zero.
	Context *int
}

// GlobalModelEntry reads one model's stored settings out of the global JSON
// config. found=false means the edit panel has nothing to prefill from this file.
func GlobalModelEntry(pid, modelID string) (m StoredModel, found bool, path string, err error) {
	path, err = GlobalProviderConfigPath()
	if err != nil {
		return m, false, path, err
	}
	data, err := readGlobalJSON(path)
	if err != nil {
		return m, false, path, err
	}
	providers, err := providersOf(data, path)
	if err != nil {
		return m, false, path, err
	}
	entry, ok := providers[pid].(map[string]any)
	if !ok {
		return m, false, path, nil
	}
	models, _ := entry["models"].([]any)
	var mm map[string]any
	for _, mv := range models {
		obj, ok := mv.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := obj["id"].(string); id == modelID {
			mm = obj
			found = true
			break
		}
	}
	if !found {
		return m, false, path, nil
	}
	m.BaseURL, _ = entry["baseURL"].(string)
	m.APIKey, _ = entry["apiKey"].(string)
	m.Proxy, _ = entry["proxy"].(string)
	m.Reasoning, _ = mm["reasoning"].(bool)
	m.ReasoningEffort, _ = mm["reasoningEffort"].(string)
	// What the effective answer would be, not just what the file wrote: a form that
	// prefills a published-multimodal model as blind and sends it back would record
	// that blindness in the file.
	written, hasWritten := mm["vision"].(bool)
	m.Vision = VisionFor(modelID, written, hasWritten)
	if v, ok := mm["context"].(float64); ok {
		n := int(v)
		m.Context = &n
	}
	return m, true, path, nil
}

// UpdateModel updates an existing model entry in the global JSON config. It can
// change the model's display name, its model id, the provider's baseURL and API
// key, its thinking effort and its vision flag. A non-empty newPid different from pid
// moves the model to that provider, carrying the connection settings over when the
// caller did not supply new ones. effort nil leaves the thinking settings untouched;
// *effort == "" clears the pinned level while keeping the reasoning flag. vision nil
// leaves the flag alone and a non-nil one is written as given. context nil leaves
// the file's window alone, a non-nil one writes it as given, and *context == 0
// removes the key so the catalog falls back to its published table and default again.
// proxy nil leaves the provider's proxy alone, an empty *proxy removes it (back to
// the environment), and a non-empty one is written as given.
// The model must already exist in the file this writer owns — a model from a .jsonc
// or a project config cannot be edited here because rewriting those would destroy
// comments the user wrote on purpose.
func UpdateModel(stateDir, pid, oldModelID, newPid, baseURL, apiKey, newModelID string, effort *string, vision *bool, context *int, proxy *string) (path string, updated bool, err error) {
	path, err = GlobalProviderConfigPath()
	if err != nil {
		return path, false, err
	}
	// Sealing the key before the lock is taken mirrors SaveProvider: reading the
	// master key should not be the reason another process waits on the lock.
	var sealed string
	if apiKey != "" {
		s, err := secret.New(stateDir, nil).Seal(apiKey)
		if err != nil {
			return path, false, err
		}
		sealed = s
	}
	updated, err = updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		providers, err := providersOf(data, path)
		if err != nil {
			return false, err
		}
		entry, ok := providers[pid].(map[string]any)
		if !ok {
			return false, nil
		}
		models, _ := entry["models"].([]any)
		found := false
		var moved map[string]any
		keep := make([]any, 0, len(models))
		for _, mv := range models {
			mm, ok := mv.(map[string]any)
			if !ok {
				keep = append(keep, mv)
				continue
			}
			if id, _ := mm["id"].(string); id != oldModelID {
				keep = append(keep, mv)
				continue
			}
			found = true
			// Update the model id, and the display name with it when the name was
			// just a copy of the id — a renamed model should not keep the old name.
			mm["id"] = newModelID
			if nm, _ := mm["name"].(string); nm == "" || nm == oldModelID {
				mm["name"] = newModelID
			}
			if effort != nil {
				if *effort == "" {
					delete(mm, "reasoningEffort")
				} else {
					applyReasoningEffort(mm, *effort)
				}
			}
			applyVision(mm, vision)
			applyContext(mm, context)
			if newPid != "" && newPid != pid {
				moved = mm
				continue
			}
			keep = append(keep, mm)
		}
		if !found {
			return false, nil
		}
		if moved != nil {
			// A move takes the connection settings along unless the caller supplied
			// new ones: the model keeps working under its new provider name.
			if baseURL == "" {
				baseURL, _ = entry["baseURL"].(string)
			}
			if sealed == "" {
				sealed, _ = entry["apiKey"].(string)
			}
			if len(keep) == 0 {
				delete(providers, pid)
			} else {
				entry["models"] = keep
			}
			target, _ := providers[newPid].(map[string]any)
			if target == nil {
				target = map[string]any{}
			}
			if kind, _ := target["type"].(string); kind != "" && kind != "openai-compatible" {
				return false, fmt.Errorf("provider %q 在全局配置里是 %s 类型，无法把模型移进去", newPid, kind)
			}
			target["type"] = "openai-compatible"
			if baseURL != "" {
				target["baseURL"] = baseURL
			}
			if sealed != "" {
				target["apiKey"] = sealed
			}
			if proxy == nil {
				// Same carry-over as the key and the URL: a move should not quietly
				// undo a proxy the model needed to reach its vendor.
				proxy = proxyOf(entry)
			}
			applyProxy(target, proxy)
			tmodels, _ := target["models"].([]any)
			replaced := false
			for i, mv := range tmodels {
				if mm, ok := mv.(map[string]any); ok {
					if id, _ := mm["id"].(string); id == newModelID {
						tmodels[i] = moved
						replaced = true
					}
				}
			}
			if !replaced {
				tmodels = append(tmodels, moved)
			}
			target["models"] = tmodels
			providers[newPid] = target
			data["providers"] = providers
			return true, nil
		}
		// Update provider-level fields when provided.
		if baseURL != "" {
			entry["baseURL"] = baseURL
		}
		if sealed != "" {
			entry["apiKey"] = sealed
		}
		applyProxy(entry, proxy)
		entry["models"] = keep
		data["providers"] = providers
		return true, nil
	})
	if err != nil {
		return path, false, err
	}
	return path, updated, nil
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

// GlobalProviderSettings reports the global entry's protocol and connection URL.
func GlobalProviderSettings(pid string) (kind, baseURL string, configured bool, err error) {
	path, err := GlobalProviderConfigPath()
	if err != nil {
		return "", "", false, err
	}
	data, err := readGlobalJSON(path)
	if err != nil {
		return "", "", false, err
	}
	providers, err := providersOf(data, path)
	if err != nil {
		return "", "", false, err
	}
	entry, ok := providers[pid].(map[string]any)
	if !ok {
		return "", "", false, nil
	}
	kind, _ = entry["type"].(string)
	baseURL, _ = entry["baseURL"].(string)
	return kind, baseURL, true, nil
}

func GlobalProviderKind(pid string) (kind string, configured bool, err error) {
	kind, _, configured, err = GlobalProviderSettings(pid)
	return kind, configured, err
}

// SaveProvider merges an OpenAI-compatible provider into the global config file,
// preserving everything already present. effort pins the model's thinking level
// ("" leaves it at the provider default); re-adding an existing model applies the
// new level to it. vision nil leaves the visual flag alone; a non-nil one is written
// as given. proxy nil leaves the provider's proxy alone and an empty one removes it.
// context nil leaves any existing window alone while a non-nil one is written as
// given.
// stateDir is passed in rather than resolved here because the secret store
// lives beside the database, and this package must not import the one that owns it.
func SaveProvider(stateDir, pid, baseURL, apiKey, modelID, effort string, vision *bool, context *int, proxy *string) (string, error) {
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
		entry := map[string]any{}
		if existing, ok := providers[pid].(map[string]any); ok {
			entry = existing
		}
		entry["type"] = "openai-compatible"
		if baseURL != "" {
			entry["baseURL"] = baseURL
		}
		if sealed != "" {
			entry["apiKey"] = sealed
		}
		applyProxy(entry, proxy)
		models, _ := entry["models"].([]any)
		hasModel := false
		for _, mv := range models {
			if mm, ok := mv.(map[string]any); ok {
				if s, _ := mm["id"].(string); s == modelID {
					hasModel = true
					// Re-adding a model is also how the panel changes its
					// thinking level, so the existing entry takes the new one.
					applyReasoningEffort(mm, effort)
					applyVision(mm, vision)
					applyContext(mm, context)
				}
			}
		}
		if !hasModel {
			obj := map[string]any{"id": modelID, "name": modelID}
			applyReasoningEffort(obj, effort)
			applyVision(obj, vision)
			applyContext(obj, context)
			models = append(models, obj)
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
