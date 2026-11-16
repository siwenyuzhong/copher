package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/config"
	"copher/internal/secret"
)

// A master key belongs to a machine, so the moment worth testing is the one where the
// configuration and the key have come apart: what a rotation writes, what it refuses to
// write, and what it keeps so a mistake is a restore rather than a loss.

// secretEnv roots a home, a state directory and a workspace in temporary directories,
// leaving the real configuration out of it, and hands back the paths the commands take.
type secretEnv struct {
	state   string
	db      string
	workdir string
	global  string
}

func newSecretEnv(t *testing.T) secretEnv {
	t.Helper()
	t.Setenv("COPHER_KEYCHAIN", "off")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	// The stores built here log through the package default when they fall back from a
	// keychain, which is a line about a test's temporary directory and nothing more.
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	env := secretEnv{state: t.TempDir(), workdir: t.TempDir()}
	env.db = filepath.Join(env.state, "copher.db")
	path, err := config.GlobalProviderConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	env.global = path
	return env
}

// sealWith roots a store at dir and seals a value with whatever key that directory
// holds, creating the key the way the program does on first use.
func sealWith(t *testing.T, dir, plain string) string {
	t.Helper()
	sealed, err := secret.New(dir, nil).Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// storeAt hands back a store that keeps using the key dir holds right now, in a
// directory of its own. A store rooted at dir would read whatever the run left there,
// which is the opposite of the question a rotation test asks.
func storeAt(t *testing.T, dir string) *secret.Store {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "master.key"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return secret.New(other, nil)
}

func readMasterKey(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func readSealed(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s unreadable after the run: %v\n%s", path, err, raw)
	}
	return doc
}

// apiKey digs out providers.demo.apiKey, which is where a rotation has to land.
func apiKey(t *testing.T, doc map[string]any) string {
	t.Helper()
	p, _ := doc["providers"].(map[string]any)
	d, _ := p["demo"].(map[string]any)
	s, _ := d["apiKey"].(string)
	return s
}

func writeGlobalConfig(t *testing.T, env secretEnv, apiKeyValue string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(env.global), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := json.MarshalIndent(map[string]any{
		"providers": map[string]any{"demo": map[string]any{
			"type": "openai", "apiKey": apiKeyValue,
			"models": []any{map[string]any{"id": "gpt-test", "name": "Test"}}}},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.global, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The rotation is the repair for a machine that lost its key: every value it can still
// read moves onto a new key, the old key and the old file stay beside what they used to
// describe, and the plaintext survives the trip exactly once.
func TestSecretsRekeyMovesReadableValues(t *testing.T) {
	env := newSecretEnv(t)
	oldKey, err := secret.New(env.state, nil).CurrentKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed := sealWith(t, env.state, "sk-keepme")
	writeGlobalConfig(t, env, sealed)

	var out bytes.Buffer
	if err := secretsRekey(&out, []string{"-dir", env.workdir, "-db", env.db}); err != nil {
		t.Fatalf("rekey: %v\n%s", err, out.String())
	}

	doc := readSealed(t, env.global)
	got := apiKey(t, doc)
	if got == sealed {
		t.Fatal("the config still holds the value sealed under the old key")
	}
	if !secret.Sealed(got) {
		t.Fatalf("a rotation must write a sealed value, got %q", got)
	}
	if plain, err := secret.New(env.state, nil).Open(got); err != nil || plain != "sk-keepme" {
		t.Fatalf("the new key does not open the new value: %q %v", plain, err)
	}
	// The old key must stop working: that is the point of a rotation, and a key that
	// still opens both copies is a key nobody replaced.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "master.key"),
		[]byte(base64.StdEncoding.EncodeToString(oldKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := secret.New(other, nil).Open(got); err == nil {
		t.Fatal("the previous key still opens what the rotation rewrote")
	}
	// Both backups: the key, because it is the only thing that can open a value the
	// rotation was told to leave alone, and the file, because a rewrite of a
	// configuration is not something to take on trust.
	preKey, err := os.ReadFile(filepath.Join(env.state, "master.key.pre-rekey"))
	if err != nil {
		t.Fatal(err)
	}
	if k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(preKey))); err != nil ||
		string(k) != string(oldKey) {
		t.Fatal("master.key.pre-rekey does not hold the previous key")
	}
	bak := readSealed(t, env.global+".bak")
	if apiKey(t, bak) != sealed {
		t.Fatal("the config backup does not hold what was there before")
	}
	// And a load of the whole thing, the way a server does it, ends with the plaintext
	// in hand and nothing to report.
	cfg, err := config.Load(env.workdir)
	if err != nil {
		t.Fatal(err)
	}
	if problems := cfg.OpenSecrets(secret.New(env.state, nil)); len(problems) != 0 {
		t.Fatalf("after a rotation the config still reports %v", problems)
	}
	if cfg.Providers["demo"].APIKey != "sk-keepme" {
		t.Fatalf("the rotated config loads as %q", cfg.Providers["demo"].APIKey)
	}
}

// Rekeying onto a key file is the other half of the repair: a person who still has the
// key from the machine that worked should not have to re-enter every provider.
func TestSecretsRekeyOntoAGivenKey(t *testing.T) {
	env := newSecretEnv(t)
	source := t.TempDir()
	// The config is exactly the shape of one copied over without its state directory:
	// every value sealed by a key that lives on another machine.
	sealed := sealWith(t, source, "sk-from-elsewhere")
	writeGlobalConfig(t, env, sealed)
	keyFile := filepath.Join(source, "master.key")

	var out bytes.Buffer
	if err := secretsRekey(&out, []string{"-dir", env.workdir, "-db", env.db, "-to", keyFile}); err != nil {
		t.Fatalf("rekey -to: %v\n%s", err, out.String())
	}
	got := apiKey(t, readSealed(t, env.global))
	if plain, err := secret.New(env.state, nil).Open(got); err != nil || plain != "sk-from-elsewhere" {
		t.Fatalf("adopting the key did not make the value readable: %q %v", plain, err)
	}
	if got != sealed {
		t.Fatalf("a value already sealed under the adopted key was rewritten to %q", got)
	}
	if _, err := os.Stat(env.global + ".bak"); !os.IsNotExist(err) {
		t.Fatal("adopting a key rewrote a file whose values already belonged to it")
	}
	if string(readMasterKey(t, env.state)) != string(readMasterKey(t, source)) {
		t.Fatal("the state directory does not hold the adopted key")
	}
}

// One unreadable value stops the whole run and nothing is written: a rotation that took
// the easy half would leave the rest sealed under a key that no longer exists here.
func TestSecretsRekeyRefusesAnUnreadableValue(t *testing.T) {
	env := newSecretEnv(t)
	other := sealWith(t, t.TempDir(), "sk-not-mine")
	good := sealWith(t, env.state, "sk-mine")
	writeGlobalConfig(t, env, other)
	// A second provider holding a value this machine can read, so the refusal is about
	// the unreadable one and not about the run having nothing to do.
	doc := readSealed(t, env.global)
	doc["providers"].(map[string]any)["second"] = map[string]any{"apiKey": good}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.global, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(env.global)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := secretsRekey(&out, []string{"-dir", env.workdir, "-db", env.db}); err == nil {
		t.Fatalf("rekey succeeded over an unreadable value:\n%s", out.String())
	}
	report := out.String()
	if !strings.Contains(report, "nothing written") || !strings.Contains(report, "providers.demo.apiKey") {
		t.Fatalf("the refusal does not name what is in the way:\n%s", report)
	}
	after, err := os.ReadFile(env.global)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the aborted run rewrote the configuration")
	}
	if _, err := os.Stat(env.global + ".bak"); !os.IsNotExist(err) {
		t.Fatal("the aborted run left a backup of a file it did not change")
	}
	if _, err := os.Stat(filepath.Join(env.state, "master.key.pre-rekey")); !os.IsNotExist(err) {
		t.Fatal("the aborted run replaced the key")
	}
}

// The .jsonc files are read by the program and written by nobody: a rotation that
// flattened someone's comments to move one key would be a worse repair than re-entering
// it.
func TestSecretsRekeyLeavesHandAuthoredFilesAlone(t *testing.T) {
	env := newSecretEnv(t)
	sealed := sealWith(t, env.state, "sk-in-jsonc")
	hand := filepath.Join(env.workdir, "copher.jsonc")
	body := "{\n  // a comment someone wrote on purpose\n  \"providers\": {\"demo\": {\"apiKey\": \"" +
		sealed + "\"}}\n}\n"
	if err := os.WriteFile(hand, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err := secretsRekey(&out, []string{"-dir", env.workdir, "-db", env.db})
	if err == nil {
		t.Fatalf("a rotation rewrote, or offered to rewrite, a hand-authored file:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "hand-authored") {
		t.Fatalf("the refusal does not say why the file is untouchable:\n%s", out.String())
	}
	raw, readErr := os.ReadFile(hand)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(raw) != body {
		t.Fatal("the .jsonc file was rewritten")
	}
}

// Status is the diagnosis a person reads before deciding anything, so it names the
// unreadable value, points at the file it lives in, and never prints a plaintext.
func TestSecretsStatusNamesWhatCannotBeOpened(t *testing.T) {
	env := newSecretEnv(t)
	writeGlobalConfig(t, env, sealWith(t, t.TempDir(), "sk-not-mine"))
	secretText := "sk-not-mine"

	var out bytes.Buffer
	if err := secretsStatus(&out, []string{"-dir", env.workdir, "-db", env.db}); err != nil {
		t.Fatalf("status: %v\n%s", err, out.String())
	}
	report := out.String()
	for _, want := range []string{"UNREADABLE", "providers.demo.apiKey", env.global, "not configured"} {
		if !strings.Contains(report, want) {
			t.Fatalf("status does not say %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, secretText) {
		t.Fatalf("status printed a plaintext:\n%s", report)
	}
	// A diagnostic that mints a key is a diagnostic that changed the thing it was asked
	// about: the state directory still has to hold nothing at all.
	if _, err := os.Stat(filepath.Join(env.state, "master.key")); !os.IsNotExist(err) {
		t.Fatal("status created a master key while looking for one")
	}
}

// The load-time degradation these commands exist for: the server comes up, the readable
// key is usable, and the one this machine lost is empty rather than ciphertext.
func TestServeStartsOverALostKey(t *testing.T) {
	env := newSecretEnv(t)
	writeGlobalConfig(t, env, sealWith(t, t.TempDir(), "sk-not-mine"))
	cfg, err := config.Load(env.workdir)
	if err != nil {
		t.Fatal(err)
	}
	problems := cfg.OpenSecrets(secret.New(env.state, nil))
	if len(problems) != 1 {
		t.Fatalf("want the one lost key reported, got %v", problems)
	}
	if cfg.Providers["demo"].APIKey != "" {
		t.Fatalf("an unreadable key reached the config as %q", cfg.Providers["demo"].APIKey)
	}
}
