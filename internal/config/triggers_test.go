package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"copher/internal/secret"
)

// The event door is off by default, and when it is on the judge model is not
// optional: an unlisted source goes to the model, so without one "enabled" would
// mean "route strangers' webhooks into sessions unjudged".

func TestTriggersDefaultOff(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if cfg.Triggers.Enabled || cfg.Triggers.Model != "" || cfg.Triggers.Agent != "" {
		t.Fatalf("triggers = %+v", cfg.Triggers)
	}
}

func TestTriggersSectionIsLayered(t *testing.T) {
	cfg := writeAndLoad(t, `{"triggers":{"enabled":true,"model":"fake/echo","agent":"build",
		"policy":{"ci":"allow","noise":"ignore"}}}`)
	if !cfg.Triggers.Enabled || cfg.Triggers.Model != "fake/echo" || cfg.Triggers.Agent != "build" {
		t.Fatalf("triggers = %+v", cfg.Triggers)
	}
	if cfg.Triggers.Policy["ci"] != "allow" || cfg.Triggers.Policy["noise"] != "ignore" {
		t.Fatalf("policy = %+v", cfg.Triggers.Policy)
	}
}

func writeAndExpect(t *testing.T, body, want string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want one naming %q", err, want)
	}
}

func TestTriggersEnabledWithoutAModelIsRefused(t *testing.T) {
	writeAndExpect(t, `{"triggers":{"enabled":true}}`, "triggers.model")
}

func TestTriggersPolicyIsValidated(t *testing.T) {
	// A misspelled policy would look like a gate while silently being the
	// default, and a source that cannot be written here could be ingested but
	// never pinned — both fail at load, not at the first event.
	writeAndExpect(t, `{"triggers":{"enabled":true,"model":"fake/echo","policy":{"ci":"alow"}}}`,
		"triggers.policy.ci")
	writeAndExpect(t, `{"triggers":{"enabled":true,"model":"fake/echo","policy":{"bad source!":"allow"}}}`,
		"triggers.policy")
	// A policy on a disabled section is still a policy: the shape is checked so
	// switching it on later is one field, not a hunt for why the load fails.
	writeAndExpect(t, `{"triggers":{"policy":{"ci":"maybe"}}}`, "triggers.policy.ci")
}

// The gate in front of the door: who may post as a source, how often, and what the
// configuration insists on before the first event ever arrives.

func TestTriggersSecretsAreLayeredAndUnlockedOnlyAtOpen(t *testing.T) {
	secrets := quietStore(t)
	key, err := secrets.Seal("shared-with-ci")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeConfig(t, `{"triggers":{"enabled":true,"model":"fake/echo",
		"secrets":{"ci":"`+key+`","alert":"plain-shared"},"ratePerMinute":30}}`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Triggers.RatePerMinute != 30 {
		t.Fatalf("ratePerMinute = %d", cfg.Triggers.RatePerMinute)
	}
	if !secret.Sealed(cfg.Triggers.Secrets["ci"]) {
		t.Fatalf("a loaded webhook key reads %q, want the sealed form", cfg.Triggers.Secrets["ci"])
	}
	if problems := cfg.OpenSecrets(secrets); len(problems) != 0 {
		t.Fatal(problems)
	}
	if got := cfg.Triggers.Secrets["ci"]; got != "shared-with-ci" {
		t.Fatalf("after OpenSecrets the key is %q", got)
	}
	// A plaintext key is a value this build passes through, the same way it always
	// did for a provider key — the sealed form is an option, not a requirement.
	if got := cfg.Triggers.Secrets["alert"]; got != "plain-shared" {
		t.Fatalf("an unsealed key came back as %q", got)
	}
	// A key this machine cannot unlock is blanked and reported, never handed to the
	// HMAC as ciphertext — and the intake refuses that source rather than treating a
	// blank key as no key.
	dir = writeConfig(t, `{"triggers":{"enabled":true,"model":"fake/echo","secrets":{"ci":"secret:v1:bogus"}}}`)
	cfg, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	problems := cfg.OpenSecrets(secrets)
	if len(problems) != 1 || !strings.Contains(problems[0], "ci") {
		t.Fatalf("the unreadable webhook key was not reported: %q", problems)
	}
	if cfg.Triggers.Secrets["ci"] != "" {
		t.Fatalf("an unopenable key survived as %q", cfg.Triggers.Secrets["ci"])
	}
}

func TestTriggersSecretsAndRateAreValidated(t *testing.T) {
	// An empty listed key is a typo, and the alternative — reading it as "no key" —
	// is the one outcome nobody meant, because it stops requiring signatures.
	writeAndExpect(t, `{"triggers":{"secrets":{"ci":""}}}`, "triggers.secrets.ci")
	writeAndExpect(t, `{"triggers":{"secrets":{"bad source!":"k"}}}`, "triggers.secrets")
	writeAndExpect(t, `{"triggers":{"ratePerMinute":-1}}`, "triggers.ratePerMinute")
}

func TestAllowPolicyWithNoKeySaysSo(t *testing.T) {
	cfg := writeAndLoad(t, `{"triggers":{"enabled":true,"model":"fake/echo","policy":{"ci":"allow"}}}`)
	var warned bool
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "triggers.policy.ci") && strings.Contains(w, "allow") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("allow with no signing key passed without a word: %q", cfg.Warnings)
	}

	// The same source with a key is not worth a line, and neither is a source that
	// goes through the model: what is being said is that an event starts a session
	// with nothing but the token proving who sent it.
	cfg = writeAndLoad(t, `{"triggers":{"enabled":true,"model":"fake/echo",
		"policy":{"ci":"allow"},"secrets":{"ci":"a-key"}}}`)
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "triggers") {
			t.Fatalf("a keyed allow source warned anyway: %q", w)
		}
	}
	cfg = writeAndLoad(t, `{"triggers":{"enabled":true,"model":"fake/echo","policy":{"ci":"candidate"}}}`)
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "triggers") {
			t.Fatalf("a judged source warned anyway: %q", w)
		}
	}
}
