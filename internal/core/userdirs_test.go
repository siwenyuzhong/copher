package core

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The point of configRootFor taking the platform as an argument is that the Windows rules
// can be read here, on a machine that is not Windows. So the cases below name the goos
// rather than the host, and the expectations are built with filepath.Join so the same
// assertion holds wherever it runs.

func TestXDGConfigHomeWinsOnEveryPlatform(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		home := filepath.Join("root", "home")
		appData := filepath.Join("root", "AppData", "Roaming")
		got, ok := configRootFor(goos, filepath.Join("elsewhere", "cfg"), home, nil, appData)
		if !ok {
			t.Fatalf("%s: no directory returned, but XDG_CONFIG_HOME was set", goos)
		}
		want := filepath.Join(filepath.Join("elsewhere", "cfg"), "copher")
		if got != want {
			t.Errorf("%s: XDG_CONFIG_HOME set, got %q want %q", goos, got, want)
		}
	}
}

func TestWindowsFallsBackToAppDataThenTheProfile(t *testing.T) {
	home := filepath.Join("C:", "Users", "weiyong")
	appData := filepath.Join(home, "AppData", "Roaming")

	got, ok := configRootFor("windows", "", home, nil, appData)
	if !ok || got != filepath.Join(appData, "copher") {
		t.Errorf("with APPDATA: got %q, ok=%v want %q", got, ok, filepath.Join(appData, "copher"))
	}

	// No roamable directory is not no home: the answer is a dot-directory in the profile,
	// not a .config inside it, which no Windows program would look in.
	got, ok = configRootFor("windows", "", home, nil, "")
	if !ok || got != filepath.Join(home, ".copher") {
		t.Errorf("without APPDATA: got %q, ok=%v want %q", got, ok, filepath.Join(home, ".copher"))
	}

	if got, ok := configRootFor("windows", "", "", errors.New("no home"), ""); ok {
		t.Errorf("with neither: got %q, want no directory", got)
	}
}

func TestOtherPlatformsKeepDotConfig(t *testing.T) {
	home := filepath.Join("home", "weiyong")
	for _, goos := range []string{"linux", "darwin"} {
		// A Windows directory handed in on a platform that ignores it must not leak in.
		got, ok := configRootFor(goos, "", home, nil, filepath.Join(home, "AppData"))
		if !ok || got != filepath.Join(home, ".config", "copher") {
			t.Errorf("%s: got %q, ok=%v want %q", goos, got, ok, filepath.Join(home, ".config", "copher"))
		}
		if got, ok := configRootFor(goos, "", "", errors.New("no home"), ""); ok {
			t.Errorf("%s: no home, still got %q", goos, got)
		}
	}
}

func TestUserConfigRootReadsTheEnvironmentOfThisMachine(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	got, ok := UserConfigRoot()
	if !ok || got != filepath.Join(dir, "copher") {
		t.Fatalf("got %q, ok=%v want %q", got, ok, filepath.Join(dir, "copher"))
	}

	// The helper is the one that decides, so clearing the variable has to land on the
	// fallback rather than on whatever the previous call cached.
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := os.UserHomeDir(); err != nil {
		t.Skip("no home on this machine to fall back to")
	}
	got, ok = UserConfigRoot()
	if !ok {
		t.Fatal("a home exists, so a directory must be returned")
	}
	if filepath.Base(got) != "copher" {
		t.Errorf("got %q, want a copher directory", got)
	}
}

func TestEnvAllowListAddsTheWindowsWordsOnlyOnWindows(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		got := envAllowFor(goos)
		if !reflect.DeepEqual(got, envAllowBase) {
			t.Errorf("%s: got %v, want the base list unchanged", goos, got)
		}
	}
	got := envAllowFor("windows")
	if len(got) != len(envAllowBase)+len(envAllowWindows) {
		t.Fatalf("got %d entries, want %d", len(got), len(envAllowBase)+len(envAllowWindows))
	}
	for _, k := range envAllowWindows {
		if !containsString(got, k) {
			t.Errorf("windows list is missing %s", k)
		}
	}
}

// TestEnvAllowListHandsOutACopy is the guarantee the three callers needed before they were
// joined: two of them sort what they are given, and a shared slice would have made that
// mutation visible to the third.
func TestEnvAllowListHandsOutACopy(t *testing.T) {
	first := EnvAllowList()
	if len(first) == 0 {
		t.Fatal("empty allowlist")
	}
	first[0] = "SOMETHING_ELSE"
	if second := EnvAllowList(); reflect.DeepEqual(first, second) {
		t.Fatal("a caller's edit was visible to the next one")
	}
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
