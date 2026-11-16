package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"copher/internal/policy"
	"copher/internal/secret"
)

// The host inventory is what turns "the model picked an address" into "the model
// picked a machine this person named". These are the two directions that has to
// hold: a declared host is usable and understandable, and a bad declaration is a
// startup failure rather than a surprise at the first command.

func TestRemoteDefaultsAreDeclaredNotInvented(t *testing.T) {
	cfg := writeAndLoad(t, `{}`)
	if cfg.Remote.SSHBin != "ssh" {
		t.Fatalf("sshBin = %q, want the system ssh from PATH", cfg.Remote.SSHBin)
	}
	if cfg.Remote.ConnectTimeout != 10*time.Second {
		t.Fatalf("connectTimeout = %v, want a handshake bound", cfg.Remote.ConnectTimeout)
	}
	if cfg.Remote.ControlPersistMinutes != 60 {
		t.Fatalf("controlPersistMinutes = %d, want one connection kept", cfg.Remote.ControlPersistMinutes)
	}
	if cfg.Remote.TerminalCols != 120 || cfg.Remote.TerminalRows != 32 {
		t.Fatalf("terminal size = %dx%d, want the size the far side lays out for",
			cfg.Remote.TerminalCols, cfg.Remote.TerminalRows)
	}
	// Off by default: an undeclared target cannot be labelled, so nothing tells the
	// person what they are being asked to approve.
	if cfg.Remote.AllowUnlisted {
		t.Fatal("allowUnlisted defaults on, so any address the model writes is reachable")
	}
	if len(cfg.Remote.Hosts) != 0 {
		t.Fatalf("hosts = %+v, want none declared", cfg.Remote.Hosts)
	}
	// The three knobs that decide whether a remote write can be undone, and whether
	// the machine keeps its own record, are on by default: a person who never read the
	// documentation still gets the protection the feature claims.
	if cfg.Remote.SessionMode != "auto" {
		t.Fatalf("sessionMode = %q, want tmux used when the machine has it", cfg.Remote.SessionMode)
	}
	if !cfg.Remote.HostAuditLog {
		t.Fatal("hostAuditLog defaults off, so the operated machine holds no record of its own")
	}
	if !ValidRemotePath(cfg.Remote.AuditLogPath) {
		t.Fatalf("auditLogPath %q cannot be written on the far side", cfg.Remote.AuditLogPath)
	}
	if cfg.Remote.Snapshot != "auto" {
		t.Fatalf("snapshot = %q, want a write to be copied before it happens", cfg.Remote.Snapshot)
	}
	if cfg.Remote.SnapshotMaxBytes <= 0 {
		t.Fatal("snapshotMaxBytes = 0, so one command naming /etc is an unbounded copy")
	}
}

// A path that cannot survive being quoted in a remote script is a startup failure, not
// a script the far machine mis-parses at the first command — and the quote characters
// ssh would treat as the end of the string are exactly the ones a filename may hold.
func TestRemoteAuditLogPathIsCheckedAtLoad(t *testing.T) {
	for _, bad := range []string{"relative/audit.log", "it's here", "/tmp/a\\b", "/tmp/two words"} {
		cfg := Default()
		cfg.Remote.AuditLogPath = bad
		if ValidRemotePath(bad) {
			t.Errorf("ValidRemotePath(%q) accepted it", bad)
		}
		if err := cfg.finalize(t.TempDir()); err == nil {
			t.Errorf("a disabled host kept the unusable path %q", bad)
		}
	}
	for _, good := range []string{"/home/deploy/.copher/audit.log", "~/remote-audit.log", "/var/log/copher,audit.log"} {
		if !ValidRemotePath(good) {
			t.Errorf("ValidRemotePath(%q) refused a path the far side can write", good)
		}
	}
	for _, body := range []string{
		`{"remote": {"auditLogPath": "relative/audit.log"}}`,
		`{"remote": {"sessionMode": "tmuxx"}}`,
		`{"remote": {"snapshot": "sometimes"}}`,
		`{"remote": {"hosts": {"prod": {"sessionMode": "screen"}}}}`,
		`{"remote": {"hosts": {"prod": {"key": "/home/me/my key"}}}}`,
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil {
			t.Errorf("%s loaded cleanly, want a refusal at startup", body)
		}
	}
	// Turning the host log off means the path is never sent anywhere, so a machine that
	// would not accept it is not a reason to refuse the configuration.
	cfg, err := func() (*Config, error) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"remote": {"hostAuditLog": false, "auditLogPath": "relative/audit.log"}}`
		if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(dir)
	}()
	if err != nil {
		t.Fatalf("a path that is never used was refused: %v", err)
	}
	if cfg.Remote.HostAuditLog {
		t.Fatal("hostAuditLog was switched back on")
	}
}

// A passphrase is a secret like any other in this file: the listing may say one is
// configured without the config loader, the log line, or the transcript ever seeing it.
func TestRemotePassphraseStaysSealedUntilAsked(t *testing.T) {
	secrets := quietStore(t)
	phrase, err := secrets.Seal("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	dir := writeConfig(t, `{"remote":{"hosts":{"prod":{"key":"/home/me/.ssh/id_prod","passphrase":"`+phrase+`"}}}}`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.Remote.Hosts["prod"]
	if !secret.Sealed(h.Passphrase) {
		t.Fatalf("a loaded host holds %q, want the sealed form", h.Passphrase)
	}
	if problems := cfg.OpenSecrets(secrets); len(problems) != 0 {
		t.Fatal(problems)
	}
	if got := cfg.Remote.Hosts["prod"].Passphrase; got != "hunter2" {
		t.Fatalf("after OpenSecrets the passphrase is %q", got)
	}
	// The mode a listing shows names the arrangement, never the secret.
	if mode := cfg.Remote.Hosts["prod"].CredentialMode(); mode != "identity+passphrase" {
		t.Fatalf("CredentialMode = %q", mode)
	}
	if mode := (RemoteHost{}).CredentialMode(); mode != "agent-or-ssh-config" {
		t.Fatalf("an undeclared credential reads %q", mode)
	}
	// A value this machine cannot unlock is emptied and reported, never a passphrase
	// sent to ssh as ciphertext.
	dir = writeConfig(t, `{"remote":{"hosts":{"prod":{"passphrase":"secret:v1:bogus"}}}}`)
	cfg, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	problems := cfg.OpenSecrets(secrets)
	if len(problems) != 1 || !strings.Contains(problems[0], "prod") {
		t.Fatalf("the unreadable passphrase was not reported: %q", problems)
	}
	if got := cfg.Remote.Hosts["prod"].Passphrase; got != "" {
		t.Fatalf("the passphrase reached the config as %q", got)
	}
}

func TestRemoteHostsResolveByAlias(t *testing.T) {
	cfg := writeAndLoad(t, `{"remote": {"hosts": {
		"prod-web": {"address": "10.0.0.8", "user": "deploy", "port": 2222,
		           "env": "prod", "description": "the api box"},
		"web": {}}}}`)

	h, ok := cfg.Remote.Host("prod-web")
	if !ok {
		t.Fatal("a declared alias was not found")
	}
	if h.Address != "10.0.0.8" || h.User != "deploy" || h.Port != 2222 || h.Env != "prod" {
		t.Fatalf("host = %+v, want everything that was written", h)
	}
	// The label is what the confirmation dialog reads out; an alias alone is a name
	// the model chose.
	if h.Env != "prod" || h.Description == "" {
		t.Fatalf("host %+v gives the reader nothing to decide on", h)
	}

	// An alias with no address is left to ssh's own configuration, which is how a
	// person's existing ~/.ssh/config entries are used without restating them.
	if got, ok := cfg.Remote.Resolve("web"); !ok || got.Address != "" {
		t.Fatalf("alias-only host = %+v, %v", got, ok)
	}
	if _, ok := cfg.Remote.Resolve("not-declared"); ok {
		t.Fatal("an undeclared host resolved with allowUnlisted off")
	}
	if got := cfg.Remote.Aliases(); !reflect.DeepEqual(got, []string{"prod-web", "web"}) {
		t.Fatalf("Aliases = %q, want them named in order for a list", got)
	}
}

// A bare `ssh <address>` typed into a local shell names the machine by wherever it
// is, not by the alias the configuration gave it. ByAddress is the lookup that
// connects the two spellings, so the saved credentials of the declared host are
// what answer — and an address nobody declared stays nobody's host.
func TestByAddressNamesTheDeclaredMachineForABareSSHLine(t *testing.T) {
	r := Remote{Hosts: map[string]RemoteHost{
		"prod-web":  {Address: "10.0.0.8", User: "deploy"},
		"8-yuan":    {Address: "203.0.113.10", User: "root"},
		"ssh-alias": {}, // an ssh-config entry: the alias is the address
		"Box":       {Address: "BOX.internal"},
	}}
	for _, want := range []struct {
		dest  string
		alias string
	}{
		{"10.0.0.8", "prod-web"},
		{"203.0.113.10", "8-yuan"},
		{"prod-web", "prod-web"},
		{"ssh-alias", "ssh-alias"},
		{"box.internal", "Box"}, // host names are case-free
		{"BOX.INTERNAL", "Box"}, //
		{"10.0.0.8.", ""},       // a trailing dot is a different string, not a guess
		{"9.9.9.9", ""},         // nobody declared it
		{"", ""},                //
		{"deploy@10.0.0.8", ""}, // ssh lines arrive with the user already peeled
	} {
		if alias, ok := r.ByAddress(want.dest); ok != (want.alias != "") || alias != want.alias {
			t.Errorf("ByAddress(%q) = %q, %v; want %q", want.dest, alias, ok, want.alias)
		}
	}
	// An address written with its user in the file still answers to the bare host
	// the ssh line carries.
	r2 := Remote{Hosts: map[string]RemoteHost{"web": {Address: "root@203.0.113.11"}}}
	if alias, ok := r2.ByAddress("203.0.113.11"); !ok || alias != "web" {
		t.Fatalf("ByAddress through a user-bearing address = %q, %v", alias, ok)
	}
}

// Letting the ssh aliases through is a decision some teams will want. It does not
// relax what a host name is allowed to be, because a name that cannot be split back
// out of a permission rule or an audit row would make those record something other
// than the machine they were about.
func TestAllowUnlistedStillRefusesAnUnusableName(t *testing.T) {
	cfg := writeAndLoad(t, `{"remote": {"allowUnlisted": true}}`)
	if got, ok := cfg.Remote.Resolve("box.internal"); !ok || got.Address != "" {
		t.Fatalf("Resolve = %+v, %v; an undeclared name goes to ssh as written", got, ok)
	}
	for _, bad := range []string{"", "two words", "prod:8080", "../etc"} {
		if _, ok := cfg.Remote.Resolve(bad); ok {
			t.Errorf("Resolve(%q) was accepted", bad)
		}
	}
}

// The servers page writes the file and this process keeps running. Before this
// publish path, the page and the agent disagreed until a restart: the page read
// the disk afresh and said the host exists, and every tool that resolved an
// alias from the startup snapshot said it does not. A machine a person just
// configured has to be usable from the next message, which is what RemoteView
// is for — and a process nobody wrote to keeps seeing exactly what it loaded.
func TestPublishedRemoteReplacesTheBootList(t *testing.T) {
	cfg := writeAndLoad(t, `{"remote": {"hosts": {"boot": {"address": "10.0.0.1"}}}}`)

	// Nothing published yet: the view is the boot list, aliases and all.
	if got := cfg.RemoteView().Aliases(); len(got) != 1 || got[0] != "boot" {
		t.Fatalf("RemoteView before any publish = %q, want the boot list", got)
	}

	live := cfg.RemoteView()
	live.Hosts = map[string]RemoteHost{
		"eight-yuan": {Address: "203.0.113.7", User: "root"},
	}
	cfg.PublishRemote(live)

	if _, ok := cfg.RemoteView().Resolve("eight-yuan"); !ok {
		t.Fatal("a host published by the servers page is still invisible to the tools")
	}
	if _, ok := cfg.RemoteView().Resolve("boot"); ok {
		t.Fatal("the published view left the boot-only host resolvable — the swap was partial")
	}
	// The boot section is the file as it was read; publishing answers readers
	// through the view instead of rewriting anyone's snapshot under their feet.
	if _, ok := cfg.Remote.Resolve("eight-yuan"); ok {
		t.Fatal("PublishRemote mutated the config it loaded")
	}
}

func TestRemoteConfigurationIsCheckedAtLoad(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias with a space", `{"remote": {"hosts": {"prod web": {}}}}`},
		{"alias with a colon", `{"remote": {"hosts": {"prod:22": {}}}}`},
		{"alias that is a path", `{"remote": {"hosts": {"../etc": {}}}}`},
		{"port out of range", `{"remote": {"hosts": {"prod": {"port": 70000}}}}`},
		{"timeout that is not a duration", `{"remote": {"connectTimeout": "half an hour"}}`},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil {
			t.Errorf("%s loaded cleanly, want a refusal at startup", tc.name)
		}
	}
}

// The plan agent promises not to touch anything. Its tool list has no shell in it,
// but the remote commands are the shell tool with a host set — so the promise has to
// be kept by the rules, on all three remote actions and the live view too.
func TestPlanAgentDeniesEveryRemoteAction(t *testing.T) {
	plan, ok := Default().Agents["plan"]
	if !ok {
		t.Fatal("no plan agent to check")
	}
	e := policy.New(plan.Permissions, nil)
	for _, a := range []string{
		policy.ActionShellRemote, policy.ActionShellRemoteRead,
		policy.ActionShellRemoteOpaque, policy.ActionAttachRemote,
	} {
		if got := e.Check(a, []string{policy.RemoteResource("prod-web", "uptime")}); got != policy.Deny {
			t.Errorf("plan %s = %v, want deny", a, got)
		}
	}
	// The local shell is denied by the same set, so the remote half is not the only
	// thing the rules are holding.
	if got := e.Check("shell", []string{"ls"}); got != policy.Deny {
		t.Errorf("plan shell = %v, want deny", got)
	}
}

// Where the socket that keeps one connection open is parked is a path on this machine, so
// the only two shapes that answer the question are an absolute one and a `~/` one — and it
// goes to ssh as the text after `-o ControlPath=`, where a newline is not a path with a
// newline in it but a second, unreadable option.
func TestControlPathIsCheckedAtLoad(t *testing.T) {
	for _, bad := range []string{
		"relative/ctl-%C", "~sockets/ctl", "a/b", "/tmp/two\nlines", `/tmp/it's`, "/tmp/quo\"te", "",
	} {
		if ValidControlPath(bad) {
			t.Errorf("ValidControlPath(%q) accepted it", bad)
		}
	}
	for _, good := range []string{
		"/tmp/copher-ssh/%C", "~/sockets/ctl-%h", "~", "/var/run/copher/ctl",
		"/tmp/a-b_c.%C", "/tmp/copher-ssh/ctl",
	} {
		if !ValidControlPath(good) {
			t.Errorf("ValidControlPath(%q) refused a location ssh can use", good)
		}
	}

	for _, body := range []string{
		`{"remote": {"controlPath": "sockets/%C"}}`,
		`{"remote": {"hosts": {"prod": {"controlPath": "no/~here"}}}}`,
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".copher"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".copher", "config.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil {
			t.Errorf("%s loaded cleanly, want a refusal at startup", body)
		}
	}

	cfg := writeAndLoad(t, `{"remote": {"controlPath": "/tmp/copher-ssh/%C", "hosts": {"prod": {"controlPath": "~/sockets/%h"}}}}`)
	if cfg.Remote.ControlPath != "/tmp/copher-ssh/%C" {
		t.Errorf("remote.controlPath = %q", cfg.Remote.ControlPath)
	}
	if got := cfg.Remote.Hosts["prod"].ControlPath; got != "~/sockets/%h" {
		t.Errorf("the host's own controlPath was not kept: %q", got)
	}

	// The servers page applies the same rule before it writes, so a location that would
	// break at the next start is refused at the keystroke, in words the page can show.
	if err := ValidateRemoteHost("prod", RemoteHost{ControlPath: "sockets/%C"}); err == nil {
		t.Error("the page accepted a relative socket location")
	}
	if err := ValidateRemoteHost("prod", RemoteHost{ControlPath: "/tmp/copher-ssh/%C"}); err != nil {
		t.Errorf("the page refused a usable location: %v", err)
	}
}
