//go:build unix

package shell

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A piped child must not keep the controlling terminal: /dev/tty writes from
// ssh, sudo or a pinentry would land on the full-screen interface's alt screen
// and ghost the composer. Setsid is what makes those writes fail instead, and
// it also leads the new process group the kill helpers target.
func TestSetProcGroupDetachesTerminal(t *testing.T) {
	cmd := exec.Command("true")
	SetProcGroup(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid || cmd.SysProcAttr.Setpgid {
		t.Fatalf("SysProcAttr = %+v, want Setsid alone (a session leader cannot setpgid)", cmd.SysProcAttr)
	}
}

// The behavioral half: a child started through SetProcGroup leads its own
// session, which is exactly the condition under which /dev/tty cannot be
// opened. Deterministic whether or not the test process owns a tty.
func TestSetProcGroupChildLeadsOwnSession(t *testing.T) {
	if os.Getenv("GO_SETPGID_HELPER") == "1" {
		pid := os.Getpid()
		sid, err := syscall.Getsid(0)
		if err != nil {
			os.Exit(1)
		}
		os.Stdout.WriteString(strconv.Itoa(pid) + " " + strconv.Itoa(sid))
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestSetProcGroupChildLeadsOwnSession")
	cmd.Env = append(os.Environ(), "GO_SETPGID_HELPER=1")
	SetProcGroup(cmd)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 || f[0] != f[1] {
		t.Fatalf("child pid/sid = %q, want the child leading its own session", out)
	}
}
