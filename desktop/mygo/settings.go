package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Settings is the shell's own state, deliberately kept in a directory of its
// own so it can never collide with the Tauri shell's copher-desktop.json.
type Settings struct {
	// Workspace is the directory passed to `copher serve -dir`.
	Workspace string `json:"workspace,omitempty"`
	// Port is the loopback port the sidecar answered on last time. Reusing it
	// keeps the webview origin (and with it localStorage and the phone token)
	// stable across restarts.
	Port int `json:"port,omitempty"`
	// Token is the bearer token handed to the sidecar. Persisted so a phone
	// that stored it keeps working after the desktop app is relaunched.
	Token string `json:"token,omitempty"`
	// Theme is the web UI theme the user last chose. The webview's localStorage
	// is not readable from an about:blank loading page, so the shell keeps its
	// own copy to paint the first frame in the right colors.
	Theme string `json:"theme,omitempty"`
	// Tagline is a mirror of the web UI's brand tagline (copher_tagline). The
	// webview's localStorage is scoped to http://127.0.0.1:<port>, so when an
	// update or a competing sidecar forces a new port the browser gets a fresh
	// origin and loses its settings. The shell restores this mirror on load.
	Tagline string `json:"tagline,omitempty"`
	// ModelIcons is a mirror of the web UI's per-model icon overrides
	// (copher_model_icons). Same origin problem as Tagline: a fresh origin
	// after an update would otherwise drop every configured icon back to the
	// auto-detected default.
	ModelIcons map[string]string `json:"model_icons,omitempty"`
	// Wake is the wake-mode switch: the main window can be collapsed and a
	// global shortcut opens the small wake bar instead.
	Wake bool `json:"wake,omitempty"`
	// WakeHotkey is the global accelerator in the same syntax the Tauri shell
	// stores (CommandOrControl+Shift+W). Empty means the built-in default.
	WakeHotkey string `json:"wake_hotkey,omitempty"`
}

// DefaultWakeHotkey matches the Tauri shell and the settings page's initial
// value; a user who enables wake mode without editing the field gets this.
const DefaultWakeHotkey = "CommandOrControl+Shift+W"

// SettingsStore reads and writes Settings under an isolated directory.
type SettingsStore struct {
	dir  string
	file string
}

// NewSettingsStore builds a store rooted at dir.
func NewSettingsStore(dir string) SettingsStore {
	return SettingsStore{dir: dir, file: filepath.Join(dir, "copher-mygo.json")}
}

// Dir returns the directory this store keeps its files in.
func (s SettingsStore) Dir() string { return s.dir }

// Load reads the settings file. A missing or unreadable file is defaults, not
// an error: the app has to open even when its own preferences are broken.
func (s SettingsStore) Load() Settings {
	raw, err := os.ReadFile(s.file)
	if err != nil {
		return Settings{}
	}
	var out Settings
	if err := json.Unmarshal(raw, &out); err != nil {
		return Settings{}
	}
	return out
}

// Save writes the settings file atomically (write temp, then rename) so a
// crash mid-write cannot leave a half file that resets the token.
func (s SettingsStore) Save(v Settings) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

// resolveStateDir picks the directory the shell keeps its files in.
//
// COPHER_MYGO_STATE, when set, wins outright — that is the escape hatch for
// smoke tests that want an untouched home. Otherwise the per-user data dir
// provided by MyGo is used. Copher's own config/database are NOT redirected:
// the point of both desktop shells is to open the same sessions the CLI and
// TUI use.
func resolveStateDir() (string, error) {
	if raw := os.Getenv("COPHER_MYGO_STATE"); raw != "" {
		abs, err := filepath.Abs(raw)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	dir, err := mygoPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "copher-mygo"), nil
}
