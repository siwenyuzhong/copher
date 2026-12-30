package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// These four writers — /connect, the TUI's model page, the browser's models page, and the
// servers page — all fold one entry into the same user-level JSON file. Two of them
// starting from the same old copy is how a provider that was saved a second ago is not in
// the file any more, with nothing logged about it, which is the thing updateGlobalJSON's
// lock is for. The tests below are that scenario run on purpose.

func TestTwoProvidersSavedAtOnceBothSurvive(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := plantGlobalConfig(t, twoModelConfig())

	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pid := fmt.Sprintf("p%d", i)
			_, errs[i] = SaveProvider("", pid, "https://"+pid+".test/v1", "", "m1", "", nil, nil, nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d failed: %v", i, err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("the file the writers left is not json: %v", err)
	}
	providers, _ := data["providers"].(map[string]any)
	var got []string
	for pid := range providers {
		got = append(got, pid)
	}
	sort.Strings(got)
	var want []string
	for i := 0; i < writers; i++ {
		want = append(want, fmt.Sprintf("p%d", i))
	}
	want = append(want, "demo", "other")
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the file holds %v, want every provider both the fixture and the writers named: %v", got, want)
	}
	// The two keys outside providers are the rest of the reason a whole-file rewrite
	// needs a merge rather than a replacement.
	if model, _ := data["model"].(string); model != "demo/alpha" {
		t.Errorf("model came back as %q", model)
	}
	// A write that failed halfway used to leave its scratch file beside the config; the
	// random temporary name is removed by the writer either way.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if name := e.Name(); name != filepath.Base(path) {
			t.Errorf("a writer left %s behind", name)
		}
	}
}

// A provider and a host are two pages saving at the same moment, which is what a person who
// has just opened the app twice does.
func TestAHostAndAProviderSavedAtOnceBothSurvive(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := plantGlobalConfig(t, map[string]any{"providers": map[string]any{
		"demo": map[string]any{"type": "fake", "models": []any{map[string]any{"id": "alpha"}}},
	}})

	var wg sync.WaitGroup
	var providerErr, hostErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, providerErr = SaveProvider("", "late", "https://late.test/v1", "", "m1", "", nil, nil, nil)
	}()
	go func() {
		defer wg.Done()
		_, hostErr = SaveRemoteHost("", "prod-web", RemoteHost{Address: "prod.example"}, false)
	}()
	wg.Wait()
	if providerErr != nil || hostErr != nil {
		t.Fatalf("providerErr=%v hostErr=%v", providerErr, hostErr)
	}

	data := readConfigFile(t, path)
	if _, ok := data["providers"].(map[string]any)["late"]; !ok {
		t.Error("the provider the other writer saved first is gone")
	}
	hosts, _ := nested(data, "remote", "hosts")
	if _, ok := hosts["prod-web"]; !ok {
		t.Error("the host the other writer saved first is gone")
	}
	// The file holds sealed keys and sealed passphrases whether or not this fixture has
	// either, and a writer that widened it would be a leak on the next save.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the config is %v, want 0600", info.Mode().Perm())
	}
}

// A delete that found nothing is the one writer that must not touch the file at all: a
// byte-for-byte unchanged config is what makes "not in this file" a report rather than an
// edit.
func TestADeleteThatFoundNothingRewritesNothing(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := plantGlobalConfig(t, twoModelConfig())
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, removed, err := RemoveModel("demo", "not-there"); err != nil || removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	if _, removed, err := RemoveRemoteHost("ghost"); err != nil || removed {
		t.Fatalf("host removed=%v err=%v", removed, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("a writer that removed nothing rewrote the file")
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	} else if len(entries) != 1 {
		t.Errorf("the writers left %v beside the config", entries)
	}
}

// A providers key that is not an object is a file this writer cannot merge into. Saying so
// is the difference between a refusal and a config whose contents are replaced.
func TestAWritingToAMalformedProvidersKeyRefuses(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	plantGlobalConfig(t, map[string]any{"providers": []any{"not", "an", "object"}})

	if _, err := SaveProvider("", "demo", "https://demo.test/v1", "", "alpha", "", nil, nil, nil); err == nil {
		t.Fatal("a providers key that is not an object was replaced without a word")
	}
	if _, removed, err := RemoveModel("demo", "alpha"); err == nil {
		t.Fatalf("the delete reported removed=%v with no error", removed)
	}
}

// One settings toggle must open both gates: consent alone left the send button
// disabled on a fresh install, which reads as "the switch does not work".
func TestSaveFeedbackConsentOpensEnabledToo(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := plantGlobalConfig(t, map[string]any{})
	cfg := &Config{}

	if _, err := SaveFeedbackConsent(cfg, true); err != nil {
		t.Fatal(err)
	}
	if !cfg.Feedback.Consent || !cfg.Feedback.Enabled {
		t.Fatalf("in-memory gates after on: consent=%v enabled=%v", cfg.Feedback.Consent, cfg.Feedback.Enabled)
	}
	fb, _ := readConfigFile(t, path)["feedback"].(map[string]any)
	if fb["consent"] != true || fb["enabled"] != true {
		t.Fatalf("on-disk gates after on: %v", fb)
	}

	if _, err := SaveFeedbackConsent(cfg, false); err != nil {
		t.Fatal(err)
	}
	if cfg.Feedback.Consent || cfg.Feedback.Enabled {
		t.Fatalf("in-memory gates after off: consent=%v enabled=%v", cfg.Feedback.Consent, cfg.Feedback.Enabled)
	}
	fb, _ = readConfigFile(t, path)["feedback"].(map[string]any)
	if fb["consent"] != false || fb["enabled"] != false {
		t.Fatalf("on-disk gates after off: %v", fb)
	}
}

func readConfigFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func nested(data map[string]any, keys ...string) (map[string]any, error) {
	cur := data
	for _, k := range keys {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("no %q", k)
		}
		cur = next
	}
	return cur, nil
}
