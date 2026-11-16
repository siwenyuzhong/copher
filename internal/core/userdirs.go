package core

// Two things a program this portable has to decide more than once: where the user's own
// configuration lives, and which of the environment a child process is allowed to see.
// Both were decided six and three times respectively, and the copies had already begun to
// disagree — one path site ignored XDG_CONFIG_HOME, and every Windows user got a directory
// no Windows program uses. These are the answers, gathered from the operating system by
// the exported functions and decided by the unexported ones beside them, which is what
// lets the Windows rules be read on a machine that is not Windows.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// UserConfigRoot returns the directory the user-level copher files live in: the one that
// holds copher.json, copher.jsonc, and the agents, commands and skills folders beside
// them. It reports false only when there is no home to put them in, which is a container
// with no user rather than a mistake.
//
// The database does not follow this helper. app.DBPath has always used os.UserConfigDir
// directly, and moving an existing database would orphan every session its owner has — so
// on Windows the configuration is in %APPDATA%\copher and the state stays where it was
// written. That split is deliberate, and it is the reason this function does not claim to
// return "where copher keeps things".
func UserConfigRoot() (string, bool) {
	xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	home, homeErr := os.UserHomeDir()
	appData := ""
	if runtime.GOOS == "windows" {
		// Read only where it would be used: os.UserConfigDir answers with something on
		// every platform, and on Linux and macOS that answer is not the one asked for.
		if dir, err := os.UserConfigDir(); err == nil {
			appData = dir
		}
	}
	return configRootFor(runtime.GOOS, xdg, home, homeErr, appData)
}

// configRootFor is the decision, with the platform and the directories handed in.
// XDG_CONFIG_HOME wins everywhere exactly as it did at each of the six sites before they
// were joined, because a person who set it said where their configuration is. What differs
// is the fallback: %APPDATA% on Windows, where ~/.config is a directory nothing else on
// that system uses, and ~/.config everywhere else.
func configRootFor(goos, xdg, home string, homeErr error, appData string) (string, bool) {
	if xdg != "" {
		return filepath.Join(xdg, "copher"), true
	}
	if goos == "windows" {
		if strings.TrimSpace(appData) != "" {
			return filepath.Join(appData, "copher"), true
		}
		if homeErr == nil && home != "" {
			// No roamable directory: a single dot-directory under the profile is what a
			// Windows user would recognize, not a .config inside it.
			return filepath.Join(home, ".copher"), true
		}
		return "", false
	}
	if homeErr != nil || home == "" {
		return "", false
	}
	return filepath.Join(home, ".config", "copher"), true
}

// envAllowBase is what a child process may inherit on any platform: the interpreter and
// the compiler need PATH, and everything else here is a locale, a terminal, or a
// directory. None of it is a credential, which is the property the three callers that each
// had their own copy of this list were relying on.
var envAllowBase = []string{
	"PATH", "HOME", "LANG", "LC_ALL", "LANGUAGE", "TERM", "TZ", "SHELL", "TMPDIR",
	"USER", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME",
}

// envAllowWindows names the same things in the words Windows uses. A hook that shells out
// there with only the list above gets no PATH, no temporary directory, and no cmd.exe to
// run through, which is why the three copies could not stay identical to each other.
var envAllowWindows = []string{
	"USERPROFILE", "SystemRoot", "COMSPEC", "PATHEXT", "TEMP", "TMP", "HOMEDRIVE", "HOMEPATH",
}

// EnvAllowList is the environment a spawned process is handed: hooks, the code-mode
// runner, and a plugin's peer process all start from this one list, so a variable that is
// safe to inherit somewhere is safe to inherit everywhere.
//
// The slice is a copy. A caller that sorts it, appends to it, or hands it to a child must
// not be able to change what the next one sees.
func EnvAllowList() []string {
	return envAllowFor(runtime.GOOS)
}

func envAllowFor(goos string) []string {
	out := append([]string(nil), envAllowBase...)
	if goos == "windows" {
		out = append(out, envAllowWindows...)
	}
	return out
}
