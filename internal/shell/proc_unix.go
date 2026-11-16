//go:build unix

package shell

import (
	"os/exec"
	"syscall"

	"copher/internal/sandbox"
)

// SetProcGroup puts the child in its own process group, so killing a command kills
// what the command started rather than leaving it behind.
//
// Setsid alone does both jobs: a new session is also a new process group, and it
// detaches the controlling terminal. A child that still owns one can print on it
// through /dev/tty (ssh, sudo, a pinentry, the keychain helper) even with piped
// stdio, and one stray line on the full-screen interface's alt screen scrolls the
// frame and ghosts the composer. Without a tty such writes fail instead of
// tearing. Setpgid must not be added on top: a session leader cannot change its
// process group, and the pair fails the fork with EPERM.
func SetProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// InterruptGroup sends SIGINT to the whole group: the polite stop, what pressing
// ctrl-C at a terminal would have done. The program decides whether it dies or
// merely stops what it was doing and reports — which is why this is what a
// steer uses, while KillGroup remains what a deadline uses.
func InterruptGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
}

// KillGroup kills the whole group. A shell that spawned a server must not keep the
// server running after the shell dies.
//
// When the process is a container client, the group here is only the client: the
// command it was carrying lives in another kernel's process table, and a signal to
// this side says nothing to that one. KillPeer is what makes the promise mean the same
// thing on both sides of the boundary.
func KillGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	sandbox.KillPeer(cmd)
	// A negative pid targets the process group.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}
