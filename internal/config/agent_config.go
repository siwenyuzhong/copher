package config

import (
	"fmt"
)

// SaveAgent folds a patch of one agent's parameters into the global JSON config
// that the desktop settings page writes. Only the keys present in patch are
// touched: a nil value removes that key so the built-in agent answers again, and
// everything the patch does not name — including keys this writer does not
// understand — is kept exactly as it was.
func SaveAgent(name string, patch map[string]any) (path string, err error) {
	path, err = GlobalProviderConfigPath()
	if err != nil {
		return path, err
	}
	_, err = updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		agents, err := agentsOf(data, path)
		if err != nil {
			return false, err
		}
		entry, _ := agents[name].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		for key, value := range patch {
			if value == nil {
				delete(entry, key)
				continue
			}
			entry[key] = value
		}

		if len(entry) == 0 {
			delete(agents, name)
		} else {
			agents[name] = entry
		}
		if len(agents) == 0 {
			delete(data, "agents")
		} else {
			data["agents"] = agents
		}
		return true, nil
	})
	if err != nil {
		return path, err
	}
	return path, nil
}

// agentsOf reads the top-level agents object out of a document, refusing a shape
// this writer cannot merge into for the same reason providersOf does: replacing a
// non-object wholesale would silently drop whatever it holds.
func agentsOf(data map[string]any, path string) (map[string]any, error) {
	raw, ok := data["agents"]
	if !ok || raw == nil {
		return map[string]any{}, nil
	}
	agents, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s 里 agents 不是一个对象，无法合并修改，请手动编辑该文件", path)
	}
	return agents, nil
}
