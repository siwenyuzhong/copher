package tool

import (
	"strings"
	"testing"
)

// The socket that keeps a connection open is a path on this machine, and where it goes is
// a fact about one machine more often than about all of them: a host behind a jump, or a
// home directory whose path is already too long for a socket. Both levels of the
// configuration have to reach ssh, and the host's own answer has to win.
func TestConfiguredSocketLocationReachesSsh(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_1"
	log := fakeHosts(t, env, "")
	env.Config.Remote.ControlPath = "/tmp/global-%C"
	h := env.Config.Remote.Hosts["prod-web"]
	h.ControlPath = "/tmp/host-%C"
	env.Config.Remote.Hosts["prod-web"] = h

	if _, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "prod-web"}); err != nil {
		t.Fatal(err)
	}
	joined := argvLog(t, log)
	if !strings.Contains(joined, "ControlPath=/tmp/host-%C") {
		t.Fatalf("the host's own socket location did not reach ssh:\n%s", joined)
	}
	// ssh's tokens are what make one configuration line cover every host, so they are
	// passed through rather than filled in here with something of our own.
	if !strings.Contains(joined, "%C") {
		t.Fatalf("the token was replaced instead of handed to ssh:\n%s", joined)
	}

	// Another machine, no override of its own: the global answer, not the first host's.
	if _, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "lab"}); err != nil {
		t.Fatal(err)
	}
	if joined = argvLog(t, log); !strings.Contains(joined, "ControlPath=/tmp/global-%C") {
		t.Fatalf("the global socket location did not reach ssh:\n%s", joined)
	}

	// Reuse is an optimisation, so a location nobody configured is still a connection:
	// the built-in socket is short enough to bind, which is the whole reason it exists.
	env.Config.Remote.ControlPath = ""
	h.ControlPath = ""
	env.Config.Remote.Hosts["prod-web"] = h
	if _, err := call(t, Shell{}, env, map[string]any{"command": "uptime", "host": "prod-web"}); err != nil {
		t.Fatal(err)
	}
	if joined = argvLog(t, log); !strings.Contains(joined, "ControlPath=/") {
		t.Fatalf("the built-in socket should still be offered:\n%s", joined)
	}
	if strings.Contains(joined, "master-%") {
		t.Fatalf("the built-in name used to be ssh's forty-character digest:\n%s", joined)
	}
}

// Exit 255 is ssh's catch-all for "there was no session". The commonest reason is an
// authentication the server ended, and the credential note explains that well — and
// badly explains everything else, because "your agent holds no identities" is a false
// cause for a socket that could not be bound or a host that answered nothing. An agent
// that believes it spends the next several calls on keys for a machine it never reached.
func TestCredentialNoteFollowsOnlyAnAuthenticationRefusal(t *testing.T) {
	env := shellEnv(t, t.TempDir())
	env.CallID = "call_1"
	socketNoise := `#!/bin/sh
printf '%s\n' "$@" > "$COPHER_TEST_ARGV"
echo '** WARNING: connection is not using a post-quantum key exchange algorithm.' >&2
echo 'unix_listener: path "/Users/me/Library/Caches/copher/ssh/master-abc.pB8JQ2cqTsFoCgnC" too long for Unix domain socket' >&2
exit 255
`
	fakeHosts(t, env, socketNoise)
	t.Setenv("SSH_AUTH_SOCK", "")

	res, err := call(t, Shell{}, env, map[string]any{"command": "df -h", "host": "prod-web"})
	if err == nil {
		t.Fatal("a connection that never happened was reported as a command that ran")
	}
	// ssh's own sentence is what the reader gets, and it is the true one.
	if !strings.Contains(res.Output, "too long for Unix domain socket") {
		t.Fatalf("ssh's own reason was lost: %q", res.Output)
	}
	for _, invented := range []string{"ssh agent", "passphrase", "identity", "key"} {
		if strings.Contains(err.Error(), invented) {
			t.Errorf("a socket failure was explained as a credential problem (%q): %v", invented, err)
		}
	}

	// The same exit from a server that ended an authentication is the case the note is
	// about, and it still gets it.
	fakeHosts(t, env, `#!/bin/sh
printf '%s\n' "$@" > "$COPHER_TEST_ARGV"
echo "deploy@10.0.0.8: Permission denied (publickey)." >&2
exit 255
`)
	_, err = call(t, Shell{}, env, map[string]any{"command": "df -h", "host": "prod-web"})
	if err == nil || !strings.Contains(err.Error(), "no ssh agent is running") {
		t.Fatalf("an authentication refusal lost its credential note: %v", err)
	}
}
