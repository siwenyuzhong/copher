package config

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/secret"
)

// A configuration file is copied, pasted into an issue and left in backups, so a key
// written through the secret store is not the key: OpenSecrets is the one step that
// turns the file's sealed values back into what a provider needs, in memory only.

// quietStore roots a store in a directory of its own with the keychain left out: the
// tests are about which values get unlocked, not about where the key lives.
func quietStore(t *testing.T) *secret.Store {
	t.Helper()
	t.Setenv("COPHER_KEYCHAIN", "off")
	return secret.New(filepath.Join(t.TempDir(), "state"), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// writeConfig drops one project-level configuration file and returns the directory,
// which is what Load reads back. The name matters: a project's config is
// copher.json at its root or .copher/config.json, and Load looks at nothing else.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "copher.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSealedValuesStaySealedUntilAsked(t *testing.T) {
	secrets := quietStore(t)
	key, err := secrets.Seal("sk-secret")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeConfig(t, `{"providers":{"demo":{"type":"openai","apiKey":"`+key+`"}}}`)

	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Reading a configuration must not unlock anything by accident: a value is
	// decrypted when the program that can use it asks, and not on the way past a
	// listing or a log line.
	if got := cfg.Providers["demo"].APIKey; !secret.Sealed(got) {
		t.Fatalf("a loaded config should still hold the sealed form, got %q", got)
	}
	if problems := cfg.OpenSecrets(nil); len(problems) != 0 {
		t.Fatalf("a nil opener must report nothing, got %v", problems)
	}
	if got := cfg.Providers["demo"].APIKey; !secret.Sealed(got) {
		t.Fatalf("a nil opener must leave the config alone, got %q", got)
	}
	if problems := cfg.OpenSecrets(secrets); len(problems) != 0 {
		t.Fatalf("opening: %v", problems)
	}
	if got := cfg.Providers["demo"].APIKey; got != "sk-secret" {
		t.Fatalf("want the key back, got %q", got)
	}
	// Unlocking twice is what a reload does: the second pass sees plaintext and has
	// nothing to decrypt, so it must not fail or eat the value.
	if problems := cfg.OpenSecrets(secrets); len(problems) != 0 {
		t.Fatalf("a second pass reported %v", problems)
	}
	if cfg.Providers["demo"].APIKey != "sk-secret" {
		t.Fatalf("a second pass damaged the key: %q", cfg.Providers["demo"].APIKey)
	}
}

func TestEverySecretBearingFieldIsOpened(t *testing.T) {
	secrets := quietStore(t)
	must := func(v string) string {
		t.Helper()
		out, err := secrets.Seal(v)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	dir := writeConfig(t, `{
	  "providers":{"a":{"apiKey":"`+must("key-a")+`"},"b":{"apiKey":"plain-and-untouched","apiKeyEnv":"COPHER_NOPE"}},
	  "websearch":{"provider":"brave","apiKey":"`+must("brave-key")+`"},
	  "mcp":{"servers":{
	    "local":{"type":"local","command":"x","env":{"TOKEN":"`+must("env-secret")+`"}},
	    "remote":{"type":"remote","url":"http://h","headers":{"Authorization":"`+must("bearer")+`"},
	             "oauth":{"clientID":"cid","clientSecret":"`+must("client-secret")+`","authURL":"http://a","tokenURL":"http://t"}}}}
	}`)
	// An unset environment variable contributes nothing, and a sealed value must not be
	// mistaken for a reference to one: the APIKeyEnv lookup happens at load, before any
	// of this.
	t.Setenv("COPHER_NOPE", "")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.OpenSecrets(secrets); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Providers["a"].APIKey; got != "key-a" {
		t.Fatalf("provider key: %q", got)
	}
	if got := cfg.Providers["b"].APIKey; got != "plain-and-untouched" {
		t.Fatalf("a plain key must pass through: %q", got)
	}
	if got := cfg.WebSearch.APIKey; got != "brave-key" {
		t.Fatalf("websearch key: %q", got)
	}
	if got := cfg.MCP.Servers["local"].Env["TOKEN"]; got != "env-secret" {
		t.Fatalf("server env: %q", got)
	}
	if got := cfg.MCP.Servers["remote"].Headers["Authorization"]; got != "bearer" {
		t.Fatalf("server header: %q", got)
	}
	if got := cfg.MCP.Servers["remote"].OAuth.ClientSecret; got != "client-secret" {
		t.Fatalf("oauth client secret: %q", got)
	}
}

func TestAValueTheKeyCannotUnlockIsNamed(t *testing.T) {
	other := quietStore(t)
	key, err := other.Seal("from another machine")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeConfig(t, `{"providers":{"demo":{"apiKey":"`+key+`"}}}`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	problems := cfg.OpenSecrets(quietStore(t))
	if len(problems) != 1 {
		t.Fatalf("want one problem, got %v", problems)
	}
	// Which value failed is the whole message: a config with several providers must
	// not leave the user guessing which key to re-enter.
	if !strings.Contains(problems[0], "demo") {
		t.Fatalf("the failing provider is not named: %q", problems[0])
	}
	// The degraded config holds an empty key, never the sealed text. Passing
	// ciphertext through as if it were a key would reach the provider as a bearer
	// token and come back as a wrong-key error, which is a story about a key that was
	// never this machine's to lose.
	if got := cfg.Providers["demo"].APIKey; got != "" {
		t.Fatalf("an unreadable key must be emptied, got %q", got)
	}
	if !strings.Contains(problems[0], secret.ErrUnreadable.Error()) {
		t.Fatalf("the reason is missing: %q", problems[0])
	}
	// The note stays with the config, because the code that loaded it is often not the
	// code holding the logger.
	if len(cfg.SecretProblems) != 1 {
		t.Fatalf("the config kept %v", cfg.SecretProblems)
	}
}

// The point of degrading per value: a configuration that lost one key still runs with
// the others. A whole-file failure here is what used to leave a person with a config
// they could read but not start.
func TestOnlyTheUnreadableSecretsAreLost(t *testing.T) {
	secrets := quietStore(t)
	foreign, err := quietStore(t).Seal("from another machine")
	if err != nil {
		t.Fatal(err)
	}
	good, err := secrets.Seal("sk-keepme")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeConfig(t, `{"providers":{
	  "lost":{"type":"openai","apiKey":"`+foreign+`"},
	  "kept":{"type":"openai","apiKey":"`+good+`"}}}`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	problems := cfg.OpenSecrets(secrets)
	if len(problems) != 1 || !strings.Contains(problems[0], "lost") {
		t.Fatalf("want exactly the lost provider reported, got %q", problems)
	}
	if got := cfg.Providers["kept"].APIKey; got != "sk-keepme" {
		t.Fatalf("the readable key was damaged: %q", got)
	}
	if got := cfg.Providers["lost"].APIKey; got != "" {
		t.Fatalf("the unreadable key was not emptied: %q", got)
	}
}
