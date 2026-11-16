package agent

import (
	"strings"
	"testing"

	"copher/internal/config"
)

// The sentence a person reads before they press yes is the whole of their decision:
// a remote command has to name the machine it is about, and everything the
// declaration says about it. The same text on another box is another decision.

func TestRemoteShellTitleNamesTheMachineItIsAbout(t *testing.T) {
	cfg := config.Default()
	cfg.Remote.Hosts = map[string]config.RemoteHost{
		"prod-web": {Address: "10.0.0.8", User: "deploy", Env: "prod", Description: "the api box"},
		"lab":      {},
	}

	got := permissionTitle(cfg, "shell", map[string]any{
		"command": "systemctl restart nginx", "host": "prod-web",
	})
	want := "Run command on prod-web · prod (10.0.0.8) — the api box: systemctl restart nginx"
	if got != want {
		t.Fatalf("title = %q, want %q", got, want)
	}

	// A declaration with nothing in it is still the alias the person wrote down, and
	// the command follows the machine rather than the other way about.
	if got := permissionTitle(cfg, "shell", map[string]any{"command": "uptime", "host": "lab"}); got != "Run command on lab: uptime" {
		t.Fatalf("title = %q", got)
	}

	// No host, no machine: the local sentence is untouched by the remote one.
	if got := permissionTitle(cfg, "shell", map[string]any{"command": "ls"}); got != "Run shell command: ls" {
		t.Fatalf("local title = %q", got)
	}
	// A blank is no host, so it must not read as a machine called nothing.
	if got := permissionTitle(cfg, "shell", map[string]any{"command": "ls", "host": "  "}); got != "Run shell command: ls" {
		t.Fatalf("blank-host title = %q", got)
	}
}

// An alias nobody declared is said so: the tool is going to refuse the command a
// moment later, and a dialog that pretends the name is a machine wastes the one
// decision a person gets.
func TestUndeclaredHostSaysItIsNotOne(t *testing.T) {
	cfg := config.Default()
	cfg.Remote.Hosts = map[string]config.RemoteHost{"prod-web": {Env: "prod"}}

	got := permissionTitle(cfg, "shell", map[string]any{"command": "uptime", "host": "somehost"})
	if !strings.Contains(got, "somehost (not declared)") {
		t.Fatalf("title = %q, want the machine marked as undeclared", got)
	}

	// Allowing ssh's own aliases is a person saying the trust lives in their ssh
	// configuration, so a name they did not list here is not suspicious — and must not
	// claim to be.
	cfg.Remote.AllowUnlisted = true
	got = permissionTitle(cfg, "shell", map[string]any{"command": "uptime", "host": "somehost"})
	if strings.Contains(got, "not declared") {
		t.Fatalf("an allowed alias was marked undeclared: %q", got)
	}
	if !strings.Contains(got, "somehost") {
		t.Fatalf("the machine vanished from the title: %q", got)
	}
}

// A terminal is opened somewhere, and what runs in it may be nothing at all — an
// interactive shell on a server is the least guessable thing in this file, so the
// machine has to carry the sentence.
func TestRemoteTerminalTitleNamesTheMachineToo(t *testing.T) {
	cfg := config.Default()
	cfg.Remote.Hosts = map[string]config.RemoteHost{
		"prod-web": {Address: "10.0.0.8", Env: "prod"},
	}

	got := permissionTitle(cfg, "terminal", map[string]any{"op": "spawn", "command": "htop", "host": "prod-web"})
	if want := "Open a terminal on prod-web · prod (10.0.0.8) running: htop"; got != want {
		t.Fatalf("title = %q, want %q", got, want)
	}
	if got := permissionTitle(cfg, "terminal", map[string]any{"op": "spawn", "host": "prod-web"}); got != "Open an interactive shell on prod-web · prod (10.0.0.8)" {
		t.Fatalf("bare spawn = %q", got)
	}
	if got := permissionTitle(cfg, "terminal", map[string]any{"op": "spawn", "command": "/bin/zsh"}); got != "Open terminal: /bin/zsh" {
		t.Fatalf("local spawn = %q", got)
	}
}
