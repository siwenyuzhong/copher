package config

import (
	"fmt"
	"strings"

	"copher/internal/policy"
	"copher/internal/secret"
)

// The servers page writes the same file /connect writes for providers: the user-level
// JSON the program owns, through the one locked writer in global_config.go. Hand-authored
// .jsonc files keep their comments because nothing here rewrites them; a host that only
// lives in one of those is reported as needing a hand, exactly like a model that does.

// ValidateRemoteHost is the load rule applied before a write, so the page refuses
// an alias that would make a permission rule or an audit row name something other
// than the machine it was about, and does it at the keystroke rather than at the
// first command. The rules mirror the ones finalize enforces on every start.
func ValidateRemoteHost(alias string, h RemoteHost) error {
	if !policy.ValidHost(alias) {
		return fmt.Errorf("别名 %q 不能用作主机名：不能为空、不能含空白或冒号、不能用 ..", alias)
	}
	if h.Address != "" && strings.ContainsAny(h.Address, " \t\n\r\"'\\") {
		return fmt.Errorf("主机 %q 的 address 含空白或引号，无法作为主机名传给 ssh", alias)
	}
	if h.User != "" && strings.ContainsAny(h.User, " \t\n\r\"'@") {
		return fmt.Errorf("主机 %q 的 user 含空白、引号或 @", alias)
	}
	if h.Port < 0 || h.Port > 65535 {
		return fmt.Errorf("主机 %q 的端口 %d 超出范围", alias, h.Port)
	}
	switch h.SessionMode {
	case "", "auto", "tmux", "raw":
	default:
		return fmt.Errorf("主机 %q 的 sessionMode %q 未知（auto、tmux、raw）", alias, h.SessionMode)
	}
	if h.Key != "" && strings.ContainsAny(h.Key, " \t\n\r\"'\\") {
		return fmt.Errorf("主机 %q 的 key %q 无法作为路径传给 ssh", alias, h.Key)
	}
	if h.ControlPath != "" && !ValidControlPath(h.ControlPath) {
		return fmt.Errorf("主机 %q 的 controlPath %q 必须是绝对路径（可以以 ~/ 开头），且不能含引号或换行", alias, h.ControlPath)
	}
	return nil
}

// hostsOf reads the remote.hosts object out of the global config, refusing a
// shape this writer cannot merge into — a hosts key that is not an object came
// from somewhere that disagrees about the format, and overwriting it wholesale
// would be a quiet way to lose what it holds.
func hostsOf(data map[string]any, path string) (map[string]any, error) {
	remote, _ := data["remote"].(map[string]any)
	if remote == nil {
		return map[string]any{}, nil
	}
	raw, ok := remote["hosts"]
	if !ok || raw == nil {
		return map[string]any{}, nil
	}
	hosts, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s 里 remote.hosts 不是一个对象，无法合并修改，请手动编辑该文件", path)
	}
	return hosts, nil
}

// SaveRemoteHost merges one declared machine into the global JSON config,
// preserving everything else in the file. h.Passphrase is plain text and goes to
// disk sealed; empty means "whatever is already stored stays stored" — a screen
// that can never read the phrase back must not need one to re-save a host.
// clearPassphrase is the only way an existing phrase is removed.
func SaveRemoteHost(stateDir, alias string, h RemoteHost, clearPassphrase bool) (string, error) {
	path, err := GlobalProviderConfigPath()
	if err != nil {
		return path, err
	}
	if err := ValidateRemoteHost(alias, h); err != nil {
		return path, err
	}
	// Sealed before the lock is taken, for the reason given at SaveProvider: whatever
	// a master key costs to read is not a good reason to hold a config file shut.
	var sealed string
	if h.Passphrase != "" {
		s, err := secret.New(stateDir, nil).Seal(h.Passphrase)
		if err != nil {
			return path, err
		}
		sealed = s
	}
	if _, err := updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		hosts, err := hostsOf(data, path)
		if err != nil {
			return false, err
		}
		entry, _ := hosts[alias].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		set := func(key, val string) {
			if val == "" {
				delete(entry, key)
				return
			}
			entry[key] = val
		}
		set("address", strings.TrimSpace(h.Address))
		set("user", strings.TrimSpace(h.User))
		if h.Port == 0 {
			delete(entry, "port")
		} else {
			entry["port"] = h.Port
		}
		set("env", strings.TrimSpace(h.Env))
		set("description", strings.TrimSpace(h.Description))
		set("key", strings.TrimSpace(h.Key))
		set("sessionMode", strings.TrimSpace(h.SessionMode))
		switch {
		case sealed != "":
			entry["passphrase"] = sealed
		case clearPassphrase:
			delete(entry, "passphrase")
		}
		hosts[alias] = entry

		remote, _ := data["remote"].(map[string]any)
		if remote == nil {
			remote = map[string]any{}
		}
		remote["hosts"] = hosts
		data["remote"] = remote
		return true, nil
	}); err != nil {
		return path, err
	}
	return path, nil
}

// RemoveRemoteHost deletes one alias from the global JSON config. It reports
// false when the entry is not in that file: a host can equally come from a
// hand-authored .jsonc or a project config, whose comments this writer would
// destroy — the caller says which file to open instead.
func RemoveRemoteHost(alias string) (path string, removed bool, err error) {
	path, err = GlobalProviderConfigPath()
	if err != nil {
		return path, false, err
	}
	removed, err = updateGlobalJSON(path, func(data map[string]any) (bool, error) {
		hosts, err := hostsOf(data, path)
		if err != nil {
			return false, err
		}
		if _, ok := hosts[alias]; !ok {
			return false, nil
		}
		delete(hosts, alias)
		if len(hosts) == 0 {
			if remote, ok := data["remote"].(map[string]any); ok {
				delete(remote, "hosts")
				if len(remote) == 0 {
					delete(data, "remote")
				}
			}
		}
		return true, nil
	})
	if err != nil {
		return path, false, err
	}
	return path, removed, nil
}
