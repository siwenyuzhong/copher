package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"copher/internal/testenv"
)

// The probe is the part of the credential story that cannot be read off a configuration:
// whether this machine has an agent to answer with, and whether it would reply. A person
// told "Permission denied (publickey)" without it cannot tell a stale socket from an empty
// purse from no socket at all, and the three are fixed differently.

// fakeSSHAdd stands in for ssh-add in the directory the fake ssh would live in.
func fakeSSHAdd(t *testing.T, body string) string {
	t.Helper()
	testenv.NotOn(t, "windows", "a fake ssh-add written as a shell script")
	dir := t.TempDir()
	for _, name := range []string{"ssh", "ssh-add"} {
		exe := filepath.Join(dir, name)
		if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "ssh")
}

func TestProbeAgentWithoutAnAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	a := ProbeAgent(context.Background(), "", time.Second)
	if a.Socket != "" || a.Reachable() {
		t.Fatalf("a machine with no agent reads as one: %+v", a)
	}
	if a.Keys >= 0 {
		t.Fatalf("nothing was asked, so nothing may be counted: %+v", a)
	}
}

func TestProbeAgentCountsIdentities(t *testing.T) {
	sshBin := fakeSSHAdd(t, `#!/bin/sh
printf 'SHA256:aaa deploy@box\nSHA256:bbb web@box\n'
`)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/looks-like-a-socket")
	a := ProbeAgent(context.Background(), sshBin, 5*time.Second)
	if a.Keys != 2 || !a.Reachable() {
		t.Fatalf("agent = %+v, want two identities and reachable", a)
	}
}

// An agent that holds nothing answers with a nonzero status, the same one a broken socket
// answers with. The words are the only thing between them, and an empty purse is a fact
// worth telling rather than a failure to ask.
func TestProbeAgentTellsAnEmptyPurseFromADeadSocket(t *testing.T) {
	empty := fakeSSHAdd(t, `#!/bin/sh
echo "The agent has no identities." >&2
exit 1
`)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/looks-like-a-socket")
	if a := ProbeAgent(context.Background(), empty, 5*time.Second); a.Keys != 0 || !a.Reachable() {
		t.Fatalf("an agent with no keys = %+v, want zero and reachable", a)
	}

	dead := fakeSSHAdd(t, `#!/bin/sh
echo "Could not open a connection to your authentication agent." >&2
exit 2
`)
	if a := ProbeAgent(context.Background(), dead, 5*time.Second); a.Reachable() {
		t.Fatalf("a socket that would not answer reads as %d keys", a.Keys)
	} else if !strings.Contains(a.Note, "authentication agent") {
		t.Fatalf("what the agent said was thrown away: %+v", a)
	}
}

// ssh-add on a socket with nothing behind it waits. A turn that stopped to find out is a
// worse answer than one that says nobody replied.
func TestProbeAgentGivesUpOnASocketThatWillNotAnswer(t *testing.T) {
	hang := fakeSSHAdd(t, `#!/bin/sh
sleep 30
`)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/looks-like-a-socket")
	start := time.Now()
	a := ProbeAgent(context.Background(), hang, 300*time.Millisecond)
	if a.Reachable() {
		t.Fatalf("a socket that hung was reported as holding keys: %+v", a)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the probe outlived its deadline: %s", elapsed)
	}
	if !strings.Contains(a.Note, "did not answer") {
		t.Fatalf("the timeout is not said out loud: %+v", a)
	}
}

// The ssh-add beside the ssh in use, because a person who pointed the configuration at a
// Homebrew ssh meant that one, and its agent is a different program's answer.
func TestSSHAddForSitsBesideTheSSHInUse(t *testing.T) {
	if got := sshAddFor(""); got != "ssh-add" {
		t.Fatalf("sshAddFor(\"\") = %q, want the one from PATH", got)
	}
	if got := sshAddFor("ssh"); got != "ssh-add" {
		t.Fatalf("sshAddFor(ssh) = %q, want the one from PATH", got)
	}
	if got := sshAddFor("/opt/homebrew/bin/ssh"); got != "/opt/homebrew/bin/ssh-add" {
		t.Fatalf("sshAddFor = %q, want its neighbour", got)
	}
}
