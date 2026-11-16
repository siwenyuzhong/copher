//go:build windows

package shell

import (
	"os/exec"

	"copher/internal/sandbox"
)

// InterruptGroup does nothing: Windows has no process groups, and a console
// Ctrl-C event cannot be aimed at a detached child's group the way a signal
// can. A steered command therefore finishes here — the hold behavior — rather
// than being killed, which is the safe half-truth: KillGroup on a steer would
// read as an interruption and be neither.
func InterruptGroup(cmd *exec.Cmd) {}

// SetProcGroup does nothing: Windows has no process groups to place a child
// into. A grandchild that outlives its parent is beyond KillGroup's reach here.
func SetProcGroup(cmd *exec.Cmd) {}

// KillGroup terminates the program itself. os.Process.Kill wraps
// TerminateProcess with the handle cmd.Wait owns, so the single call goes
// through it rather than duplicating the handle dance.
//
// The container's command is killed by name on the far side, which needs nothing from
// this platform: the kill is a `docker exec`, and the Linux process it signals is not
// one Windows has a handle to.
func KillGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	sandbox.KillPeer(cmd)
	_ = cmd.Process.Kill()
}
